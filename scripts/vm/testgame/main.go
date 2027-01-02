// Command testgame is the small long-running game server used by the VM
// release tests. It runs inside a scratch or template runtime container with
// the release server directory mounted at /release or /game and the game's
// /run folder mounted at the same path. It writes the status file atomically,
// honours drain and stop files, serves its status over a WebSocket when asked,
// can connect to Peekaboo, and can be put into broken or racing modes through
// a test-mode file.
package main

import (
	"context"
	crand "crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/ammunoz/peekaboo/internal/agentws"
	"github.com/ammunoz/peekaboo/internal/model"
)

const (
	defaultPort        = 9080
	defaultStatusPath  = "/run/minimal-game/status.json"
	defaultDrainPath   = "/run/minimal-game/drain"
	defaultStopPath    = "/run/minimal-game/stop"
	defaultBuildPath   = "/release/build-id"
	version            = "1.0.0"
	defaultMatchSecond = 30
	drainMaxAge        = 60 * time.Second
)

type statusFile struct {
	Schema           int     `json:"schema"`
	ActiveMatches    int     `json:"active_matches"`
	Draining         bool    `json:"draining"`
	Version          string  `json:"version"`
	BuildID          string  `json:"build_id"`
	Phase            string  `json:"phase"`
	MatchSeconds     float64 `json:"match_seconds"`
	MatchID          string  `json:"match_id"`
	MatchStartedAtMS int64   `json:"match_started_at_ms"`
	MatchElapsedMS   int64   `json:"match_elapsed_ms"`
	MatchRemainingMS int64   `json:"match_remaining_ms"`
	UpdatedAtMS      int64   `json:"updated_at_ms"`
	ConnectionsTotal int64   `json:"connections_total"`
}

type config struct {
	serve        bool
	port         int
	statusPath   string
	drainPath    string
	stopPath     string
	modePath     string
	matchSeconds float64
	buildID      string
}

// wsHub broadcasts the latest status JSON to WebSocket peers.
type wsHub struct {
	mu      sync.Mutex
	latest  []byte
	clients map[*wsClient]struct{}
	conns   atomic.Int64
}

type wsClient struct {
	ch   chan []byte
	done context.CancelFunc
}

func newWSHub() *wsHub {
	return &wsHub{clients: make(map[*wsClient]struct{})}
}

func (h *wsHub) broadcast(data []byte) {
	cp := append([]byte(nil), data...)
	h.mu.Lock()
	h.latest = cp
	for c := range h.clients {
		select {
		case c.ch <- cp:
		default:
			// Keep only the newest snapshot for a slow peer.
			select {
			case <-c.ch:
			default:
			}
			select {
			case c.ch <- cp:
			default:
			}
		}
	}
	h.mu.Unlock()
}

func (h *wsHub) remove(c *wsClient) {
	h.mu.Lock()
	delete(h.clients, c)
	h.mu.Unlock()
}

func (h *wsHub) serveHTTP(w http.ResponseWriter, r *http.Request) {
	h.conns.Add(1)
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	conn.SetReadLimit(1024)
	ctx, cancel := context.WithCancel(context.Background())
	client := &wsClient{ch: make(chan []byte, 1), done: cancel}
	h.mu.Lock()
	h.clients[client] = struct{}{}
	latest := append([]byte(nil), h.latest...)
	h.mu.Unlock()
	defer func() {
		cancel()
		h.remove(client)
		_ = conn.Close(websocket.StatusNormalClosure, "")
	}()
	if len(latest) > 0 {
		select {
		case client.ch <- latest:
		default:
		}
	}
	go func() {
		for {
			select {
			case <-ctx.Done():
				_ = conn.Close(websocket.StatusNormalClosure, "shutdown")
				return
			case data := <-client.ch:
				wctx, wcancel := context.WithTimeout(context.Background(), 5*time.Second)
				err := conn.Write(wctx, websocket.MessageText, data)
				wcancel()
				if err != nil {
					cancel()
					return
				}
			}
		}
	}()
	for {
		if _, _, err := conn.Read(ctx); err != nil {
			return
		}
	}
}

func startStatusServer(port int, hub *wsHub) (*http.Server, error) {
	ln, err := net.Listen("tcp", fmt.Sprintf(":%d", port))
	if err != nil {
		return nil, err
	}
	srv := &http.Server{
		Handler:           http.HandlerFunc(hub.serveHTTP),
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		_ = srv.Serve(ln)
	}()
	return srv, nil
}

type agentOptions struct {
	url      string
	gameID   string
	serverID string
	keyFile  string
	buildID  string
}

type agentClient struct {
	cancel context.CancelFunc
	done   chan struct{}
}

func (a *agentClient) Close() {
	if a == nil {
		return
	}
	a.cancel()
	select {
	case <-a.done:
	case <-time.After(2 * time.Second):
	}
}

func startAgent(opts agentOptions) *agentClient {
	if opts.url == "" || opts.gameID == "" || opts.serverID == "" || opts.keyFile == "" {
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	a := &agentClient{cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(a.done)
		backoff := time.Second
		lastLogged := time.Time{}
		for {
			if ctx.Err() != nil {
				return
			}
			started := time.Now()
			err := connectAgent(ctx, opts)
			if ctx.Err() != nil {
				return
			}
			if time.Since(started) > 5*time.Second {
				backoff = time.Second
			}
			if err != nil && (lastLogged.IsZero() || time.Since(lastLogged) >= 10*time.Second) {
				fmt.Fprintf(os.Stderr, "testgame: peekaboo connection: %v\n", err)
				lastLogged = time.Now()
			}
			timer := time.NewTimer(backoff)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			backoff *= 2
			if backoff > 5*time.Second {
				backoff = 5 * time.Second
			}
		}
	}()
	return a
}

var envelopeSeq atomic.Uint64

func connectAgent(runCtx context.Context, opts agentOptions) error {
	ctx := runCtx
	keyData, err := os.ReadFile(opts.keyFile)
	if err != nil {
		return fmt.Errorf("read key file: %w", err)
	}
	keyID, secret, err := model.DecodeAuthKey(keyData)
	if err != nil {
		return err
	}
	dialCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	ws, _, err := websocket.Dial(dialCtx, opts.url, &websocket.DialOptions{
		Subprotocols: []string{agentws.ProtocolName},
	})
	cancel()
	if err != nil {
		return err
	}
	defer ws.CloseNow()
	if ws.Subprotocol() != agentws.ProtocolName {
		return errors.New("server did not select peekaboo.v1")
	}
	ws.SetReadLimit(agentws.FrameMaxBytes)

	send := func(typ string, body any) error {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		env := agentws.Envelope{
			V:        1,
			Type:     typ,
			GameID:   opts.gameID,
			ServerID: opts.serverID,
			ID:       fmt.Sprintf("tg_%d", envelopeSeq.Add(1)),
			TS:       time.Now().UnixMilli(),
			Body:     raw,
		}
		data, err := json.Marshal(env)
		if err != nil {
			return err
		}
		wctx, wcancel := context.WithTimeout(ctx, 5*time.Second)
		defer wcancel()
		return ws.Write(wctx, websocket.MessageText, data)
	}
	readEnvelope := func() (*agentws.Envelope, error) {
		rctx, rcancel := context.WithTimeout(ctx, 5*time.Second)
		defer rcancel()
		typ, data, err := ws.Read(rctx)
		if err != nil {
			return nil, err
		}
		if typ != websocket.MessageText {
			return nil, errors.New("non-text frame from service")
		}
		var env agentws.Envelope
		if err := json.Unmarshal(data, &env); err != nil {
			return nil, fmt.Errorf("invalid envelope: %w", err)
		}
		if env.Type == "error" {
			var eb agentws.ErrorBody
			_ = json.Unmarshal(env.Body, &eb)
			return nil, fmt.Errorf("service error %s: %s", eb.Code, eb.Message)
		}
		return &env, nil
	}

	nonceBytes := make([]byte, 32)
	if _, err := crand.Read(nonceBytes); err != nil {
		return fmt.Errorf("client nonce: %w", err)
	}
	clientNonce := base64.RawURLEncoding.EncodeToString(nonceBytes)
	if err := send("auth_init", agentws.AuthInitBody{
		KeyID:       keyID,
		ClientNonce: clientNonce,
		Protocol:    agentws.ProtocolRange{Min: 1, Max: 1},
	}); err != nil {
		return err
	}
	env, err := readEnvelope()
	if err != nil {
		return err
	}
	if env.Type != "challenge" {
		return fmt.Errorf("expected challenge, got %s", env.Type)
	}
	var challenge agentws.ChallengeBody
	if err := json.Unmarshal(env.Body, &challenge); err != nil {
		return fmt.Errorf("challenge body: %w", err)
	}
	transcript := model.Transcript(opts.gameID, opts.serverID, keyID, clientNonce, challenge.ServerNonce)
	if err := send("auth", agentws.AuthBody{Proof: model.Proof(secret, "C", transcript)}); err != nil {
		return err
	}
	env, err = readEnvelope()
	if err != nil {
		return err
	}
	if env.Type != "welcome" {
		return fmt.Errorf("expected welcome, got %s", env.Type)
	}
	var welcome agentws.WelcomeBody
	if err := json.Unmarshal(env.Body, &welcome); err != nil {
		return fmt.Errorf("welcome body: %w", err)
	}
	if welcome.ServerProof != model.Proof(secret, "S", transcript) {
		return errors.New("service proof mismatch")
	}

	startedAt := time.Now().Add(-time.Second).UnixMilli()
	if err := send("hello", agentws.HelloBody{
		Build:        agentws.BuildBody{AppVersion: version, BuildID: opts.buildID, Engine: "go-testgame"},
		Addon:        agentws.AddonBody{Version: version},
		Instance:     agentws.InstanceBody{ID: fmt.Sprintf("tg_%d_%d", os.Getpid(), time.Now().UnixNano()), PID: os.Getpid(), StartedAtMS: startedAt},
		Capabilities: map[string]int{"core": 1},
	}); err != nil {
		return err
	}
	env, err = readEnvelope()
	if err != nil {
		return err
	}
	if env.Type != "hello_ok" {
		return fmt.Errorf("expected hello_ok, got %s", env.Type)
	}
	manifest := map[string]any{
		"manifest_version": 1,
		"game_id":          opts.gameID,
		"display_name":     "VM Test Game",
	}
	if err := send("declarations", manifest); err != nil {
		return err
	}
	env, err = readEnvelope()
	if err != nil {
		return err
	}
	if env.Type != "declarations_ok" {
		return fmt.Errorf("expected declarations_ok, got %s", env.Type)
	}

	// Use a connection context that outlives cancellation of runCtx so the
	// WebSocket library does not close the connection when agent.Close cancels
	// the run context, before the read loop and goodbye can finish.
	connCtx, cancelConn := context.WithCancel(context.Background())
	defer cancelConn()
	ctx = connCtx

	heartbeatMS := welcome.HeartbeatMS
	if heartbeatMS <= 0 {
		heartbeatMS = 1000
	}
	ticker := time.NewTicker(time.Duration(heartbeatMS) * time.Millisecond)
	defer ticker.Stop()
	readErr := make(chan error, 1)
	go func() {
		for {
			rctx, rcancel := context.WithTimeout(ctx, time.Duration(heartbeatMS)*3*time.Millisecond+5*time.Second)
			typ, _, err := ws.Read(rctx)
			rcancel()
			if err != nil {
				readErr <- err
				return
			}
			if typ != websocket.MessageText {
				readErr <- errors.New("non-text frame from service")
				return
			}
		}
	}()
	goodbye := func() {
		raw, _ := json.Marshal(agentws.GoodbyeBody{Reason: "shutdown"})
		env := agentws.Envelope{
			V:        1,
			Type:     "goodbye",
			GameID:   opts.gameID,
			ServerID: opts.serverID,
			ID:       fmt.Sprintf("tg_%d", envelopeSeq.Add(1)),
			TS:       time.Now().UnixMilli(),
			Body:     raw,
		}
		data, _ := json.Marshal(env)
		wctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		defer cancel()
		_ = ws.Write(wctx, websocket.MessageText, data)
		// The goodbye envelope already tells Peekaboo the run stopped cleanly;
		// skip the close handshake, which would block behind an active Read.
		_ = ws.CloseNow()
	}
	seq := int64(0)
	for {
		select {
		case <-runCtx.Done():
			goodbye()
			return runCtx.Err()
		case err := <-readErr:
			return err
		case <-ticker.C:
			seq++
			if err := send("heartbeat", agentws.HeartbeatBody{Seq: seq, MonoMS: time.Now().UnixMilli() - startedAt}); err != nil {
				return err
			}
		}
	}
}

func main() {
	fs := flag.NewFlagSet("testgame", flag.ContinueOnError)
	serve := fs.Bool("serve", false, "listen for status WebSocket clients")
	port := fs.Int("port", defaultPort, "WebSocket/HTTP listen port")
	statusPathFlag := fs.String("status-file", defaultStatusPath, "status file path")
	drainPathFlag := fs.String("drain-file", defaultDrainPath, "drain file path")
	stopPathFlag := fs.String("stop-file", defaultStopPath, "stop file path")
	matchSecondsFlag := fs.Float64("match-seconds", 0, "match length in seconds (env MATCH_SECONDS when unset)")
	buildIDFlag := fs.String("build-id", "", "reported build id (release build-id file when unset)")
	args := os.Args[1:]
	// The template passes "--" before the game binary's own arguments.
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	if err := fs.Parse(args); err != nil {
		os.Exit(2)
	}

	cfg := config{
		serve:      *serve,
		port:       *port,
		statusPath: *statusPathFlag,
		drainPath:  *drainPathFlag,
		stopPath:   *stopPathFlag,
		modePath:   filepath.Join(filepath.Dir(*statusPathFlag), "test-mode"),
	}
	cfg.matchSeconds = readMatchSeconds()
	if *matchSecondsFlag >= 1 && *matchSecondsFlag <= 86400 {
		cfg.matchSeconds = *matchSecondsFlag
	}
	if *buildIDFlag != "" {
		cfg.buildID = sanitizeBuildID(*buildIDFlag)
	} else {
		cfg.buildID = readBuildID()
	}

	var hub *wsHub
	if cfg.serve {
		hub = newWSHub()
		srv, err := startStatusServer(cfg.port, hub)
		if err != nil {
			fmt.Fprintf(os.Stderr, "testgame: listen on port %d: %v\n", cfg.port, err)
			os.Exit(1)
		}
		defer func() { _ = srv.Close() }()
	}
	agent := startAgent(agentOptions{
		url:      os.Getenv("PEEKABOO_URL"),
		gameID:   os.Getenv("PEEKABOO_GAME_ID"),
		serverID: os.Getenv("PEEKABOO_SERVER_ID"),
		keyFile:  os.Getenv("PEEKABOO_AUTH_KEY_FILE"),
		buildID:  cfg.buildID,
	})
	defer agent.Close()

	buildID := cfg.buildID
	matchSeconds := cfg.matchSeconds
	matchStart := time.Time{}
	matchID := ""
	matchIndex := 0
	active := false
	startedForDrain := false
	lastWrite := time.Time{}
	lastMode := ""
	lastState := ""

	writeNormal := func(mode string, draining bool, force bool) {
		now := time.Now()
		state := fmt.Sprintf("%s/%v/%v/%s", mode, draining, active, matchID)
		if !force && state == lastState && now.Sub(lastWrite) < 500*time.Millisecond {
			return
		}
		lastState = state
		lastWrite = now
		st := statusFile{
			Schema:        1,
			Draining:      draining,
			Version:       version,
			BuildID:       buildID,
			MatchSeconds:  matchSeconds,
			UpdatedAtMS:   now.UnixMilli(),
			ActiveMatches: 0,
			Phase:         "waiting",
		}
		if hub != nil {
			st.ConnectionsTotal = hub.conns.Load()
		}
		if active {
			st.ActiveMatches = 1
			st.Phase = "in_match"
			st.MatchID = matchID
			st.MatchStartedAtMS = matchStart.UnixMilli()
			elapsed := now.Sub(matchStart)
			if elapsed < 0 {
				elapsed = 0
			}
			st.MatchElapsedMS = elapsed.Milliseconds()
			remaining := time.Duration(matchSeconds*float64(time.Second)) - elapsed
			if remaining < 0 {
				remaining = 0
			}
			st.MatchRemainingMS = remaining.Milliseconds()
		} else if draining {
			st.Phase = "draining"
		}
		data, err := json.Marshal(st)
		if err != nil {
			return
		}
		data = append(data, '\n')
		if hub != nil {
			hub.broadcast(data)
		}
		writeAtomic(cfg.statusPath, data)
	}

	startMatch := func() {
		matchIndex++
		active = true
		matchID = fmt.Sprintf("m_%d", matchIndex)
		matchStart = time.Now()
		startedForDrain = false
	}

	startMatch()
	writeNormal("match", false, true)

	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		<-ticker.C
		if stopRequested(cfg.stopPath) {
			if mode := readMode(cfg.modePath); mode != "missing" && mode != "invalid" && mode != "stale" {
				writeNormal(mode, false, true)
			}
			fmt.Println("testgame: stop file found; exiting")
			return
		}
		mode := readMode(cfg.modePath)
		if mode != lastMode {
			lastMode = mode
			startedForDrain = false
		}
		switch mode {
		case "missing":
			_ = os.Remove(cfg.statusPath)
			continue
		case "stale":
			continue
		case "invalid":
			if lastWrite.IsZero() || time.Since(lastWrite) >= 500*time.Millisecond {
				lastWrite = time.Now()
				writeAtomic(cfg.statusPath, []byte("not-json\n"))
			}
			continue
		}

		drainFresh := drainActive(cfg.drainPath)
		draining := false
		matchDuration := time.Duration(matchSeconds * float64(time.Second))
		switch mode {
		case "idle":
			active = false
			matchID = ""
			draining = drainFresh
		case "silent-drain":
			active = false
			matchID = ""
			draining = false
		case "mid-drain":
			draining = false
			if drainFresh && !active && !startedForDrain {
				startMatch()
				startedForDrain = true
			}
			if active && time.Since(matchStart) >= matchDuration {
				active = false
				matchID = ""
			}
		default:
			if drainFresh {
				// A waiting release asks the game to drain: finish the current
				// match in full, start no new one, and report ready once idle.
				draining = true
				if active && time.Since(matchStart) >= matchDuration {
					active = false
					matchID = ""
				}
			} else {
				draining = false
				if !active || time.Since(matchStart) >= matchDuration {
					startMatch()
				}
			}
		}
		writeNormal(mode, draining, false)
	}
}

func sanitizeBuildID(value string) string {
	id := strings.TrimSpace(value)
	if id == "" || len(id) > 128 {
		return "unknown"
	}
	for _, r := range id {
		if r < 32 || r == 127 {
			return "unknown"
		}
	}
	return id
}

func readBuildID() string {
	data, err := os.ReadFile(defaultBuildPath)
	if err != nil {
		return "unknown"
	}
	return sanitizeBuildID(string(data))
}

func readMatchSeconds() float64 {
	raw := strings.TrimSpace(os.Getenv("MATCH_SECONDS"))
	if raw == "" {
		return defaultMatchSecond
	}
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil || v < 1 || v > 86400 {
		return defaultMatchSecond
	}
	return v
}

func readMode(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return "match"
	}
	mode := strings.TrimSpace(string(data))
	if mode == "" {
		return "match"
	}
	return mode
}

func stopRequested(path string) bool {
	_, err := os.Stat(path)
	if err == nil {
		return true
	}
	if !errors.Is(err, os.ErrNotExist) {
		fmt.Fprintf(os.Stderr, "testgame: stop file: %v\n", err)
	}
	return false
}

func drainActive(path string) bool {
	info, err := os.Stat(path)
	if err != nil {
		return false
	}
	return time.Since(info.ModTime()) <= drainMaxAge
}

func writeAtomic(path string, data []byte) {
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "testgame: write %s: %v\n", tmp, err)
		return
	}
	if err := os.Rename(tmp, path); err != nil {
		fmt.Fprintf(os.Stderr, "testgame: rename %s: %v\n", path, err)
	}
}
