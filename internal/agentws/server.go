package agentws

import (
	"context"
	crand "crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/ammunoz/peekaboo/internal/hub"
	"github.com/ammunoz/peekaboo/internal/manifest"
	"github.com/ammunoz/peekaboo/internal/model"
	"github.com/ammunoz/peekaboo/internal/store"
)

// Config configures the agent WebSocket server.
type Config struct {
	Store *store.Store
	Hub   *hub.Hub
	// Now is the protocol timestamp clock. If Hub is nil and Now is set, the
	// created hub uses the same clock.
	Now func() time.Time
	// AuthTimeout bounds the whole auth_init/challenge/auth exchange.
	AuthTimeout time.Duration
	// RatePerSecond and RateBurst configure the per-connection message rate.
	RatePerSecond float64
	RateBurst     int
	// Rand supplies server nonces (defaults to crypto/rand.Reader). Tests can
	// inject the golden server_nonce bytes to replay the auth vector.
	Rand io.Reader
	// Project, when set, is called after a batch's events are stored so module
	// projections (players, matches, rounds, scores, participation) run in the
	// same flow. Errors fail the batch (no ack is stored) so a retry re-runs it.
	Project func(ctx context.Context, gameID, serverID string, events []store.Event) error
	// OnCommandResult is called for each command_result envelope received from
	// an authenticated connection. Unknown command ids are ignored by the
	// command service, not here.
	OnCommandResult func(gameID, serverID string, body CommandResultBody)
	// OnHello is called after hello records a server instance id.
	OnHello func(gameID, serverID, instanceID string)
}

// Server is the game-agent WebSocket service.
type Server struct {
	cfg      Config
	store    *store.Store
	hub      *hub.Hub
	rand     io.Reader
	project  func(ctx context.Context, gameID, serverID string, events []store.Event) error
	onResult func(gameID, serverID string, body CommandResultBody)
	onHello  func(gameID, serverID, instanceID string)

	mu     sync.Mutex
	active map[hub.Key]*connection
	idSeq  atomic.Uint64
}

// New creates a Server, filling defaults.
func New(cfg Config) *Server {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.AuthTimeout <= 0 {
		cfg.AuthTimeout = 5 * time.Second
	}
	if cfg.RatePerSecond <= 0 {
		cfg.RatePerSecond = 200
	}
	if cfg.RateBurst <= 0 {
		cfg.RateBurst = 400
	}
	if cfg.Rand == nil {
		cfg.Rand = crand.Reader
	}
	if cfg.Hub == nil {
		opts := []hub.Option{hub.WithStore(cfg.Store), hub.WithClock(cfg.Now)}
		cfg.Hub = hub.New(opts...)
	}
	return &Server{
		cfg:      cfg,
		store:    cfg.Store,
		hub:      cfg.Hub,
		rand:     cfg.Rand,
		project:  cfg.Project,
		onResult: cfg.OnCommandResult,
		onHello:  cfg.OnHello,
		active:   make(map[hub.Key]*connection),
	}
}

// Hub returns the live-state hub used by this server.
func (s *Server) Hub() *hub.Hub { return s.hub }

// SendCommand writes a command envelope to the active authenticated
// connection for (gameID, serverID). It fails when no declared connection
// that negotiated the commands capability is active.
func (s *Server) SendCommand(gameID, serverID string, body CommandBody) error {
	key := hub.Key{GameID: gameID, ServerID: serverID}
	s.mu.Lock()
	c := s.active[key]
	s.mu.Unlock()
	if c == nil || c.closed.Load() || !c.authenticated.Load() {
		return errors.New("agentws: server not connected")
	}
	if !c.declared || c.manifest == nil {
		return errors.New("agentws: server has not declared its manifest")
	}
	if c.negotiated["commands"] == 0 {
		return errors.New("agentws: server did not negotiate commands")
	}
	if body.Target == nil {
		body.Target = map[string]any{}
	}
	if body.Args == nil {
		body.Args = map[string]any{}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return c.writeEnvelope(ctx, "command", body)
}

// Handler returns the HTTP handler for the agent listener.
func (s *Server) Handler() http.Handler { return http.HandlerFunc(s.ServeHTTP) }

// ServeHTTP accepts GET /v1/server with subprotocol peekaboo.v1.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/v1/server" {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		Subprotocols: []string{ProtocolName},
	})
	if err != nil {
		return
	}
	ws.SetReadLimit(FrameMaxBytes)
	ctx, cancel := context.WithCancel(context.Background())
	c := &connection{
		srv:    s,
		ws:     ws,
		ctx:    ctx,
		cancel: cancel,
		limiter: rateLimiter{
			tokens: float64(s.cfg.RateBurst),
			burst:  float64(s.cfg.RateBurst),
			rate:   s.cfg.RatePerSecond,
			last:   time.Now(),
		},
	}
	defer cancel()
	if ws.Subprotocol() != ProtocolName {
		_ = c.sendErrorAndClose(CloseBadHandshake, "bad_handshake", "subprotocol peekaboo.v1 required", true, "")
		return
	}
	c.serve()
}

func (s *Server) nextID() string {
	return fmt.Sprintf("m_%d", s.idSeq.Add(1))
}

func (s *Server) nowMS() int64 { return s.cfg.Now().UnixMilli() }

// connection is one accepted WebSocket session.
type connection struct {
	srv    *Server
	ws     *websocket.Conn
	ctx    context.Context
	cancel context.CancelFunc

	writeMu sync.Mutex
	closed  atomic.Bool

	superseded    atomic.Bool
	authenticated atomic.Bool
	authFinished  atomic.Bool

	gameID     string
	serverID   string
	serverKind string

	hello        *HelloBody
	build        BuildBody
	instance     InstanceBody
	negotiated   map[string]int
	declared     bool
	manifest     *manifest.Manifest
	manifestHash string
	runID        string
	goodbye      bool

	limiter rateLimiter
}

type rateLimiter struct {
	tokens float64
	burst  float64
	rate   float64
	last   time.Time
}

func (r *rateLimiter) allow(now time.Time) bool {
	elapsed := now.Sub(r.last).Seconds()
	if elapsed > 0 {
		r.tokens += elapsed * r.rate
		if r.tokens > r.burst {
			r.tokens = r.burst
		}
		r.last = now
	}
	if r.tokens < 1 {
		return false
	}
	r.tokens--
	return true
}

var (
	errBinaryFrame = errors.New("agentws: binary frame")
	errBadJSON     = errors.New("agentws: invalid JSON")
	errGoodbye     = errors.New("agentws: goodbye")
)

func (c *connection) writeEnvelope(ctx context.Context, typ string, body any) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	env := Envelope{
		V:        1,
		Type:     typ,
		GameID:   c.gameID,
		ServerID: c.serverID,
		ID:       c.srv.nextID(),
		TS:       c.srv.nowMS(),
		Body:     raw,
	}
	data, err := json.Marshal(env)
	if err != nil {
		return err
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if c.closed.Load() {
		return errors.New("agentws: connection closed")
	}
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
	}
	return c.ws.Write(ctx, websocket.MessageText, data)
}

func (c *connection) sendError(code, message string, fatal bool, ref string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return c.writeEnvelope(ctx, "error", ErrorBody{Code: code, Message: message, Fatal: fatal, Ref: ref})
}

func (c *connection) closeWS(code websocket.StatusCode, reason string) {
	if !c.closed.CompareAndSwap(false, true) {
		return
	}
	_ = c.ws.Close(code, reason)
}

func (c *connection) sendErrorAndClose(code int, errCode, message string, fatal bool, ref string) error {
	err := c.sendError(errCode, message, fatal, ref)
	// Ensure the error frame is flushed before the close handshake.
	c.closeWS(websocket.StatusCode(code), errCode)
	return err
}

func (c *connection) readEnvelope(ctx context.Context) (*Envelope, error) {
	typ, data, err := c.ws.Read(ctx)
	if err != nil {
		return nil, err
	}
	if typ != websocket.MessageText {
		return nil, errBinaryFrame
	}
	var env Envelope
	if err := json.Unmarshal(data, &env); err != nil {
		return nil, errBadJSON
	}
	return &env, nil
}

func (c *connection) randBytes(n int) ([]byte, error) {
	buf := make([]byte, n)
	if _, err := io.ReadFull(c.srv.rand, buf); err != nil {
		return nil, err
	}
	return buf, nil
}

func validNonce(s string) bool {
	b, err := base64.RawURLEncoding.DecodeString(s)
	return err == nil && len(b) == 32
}

func (c *connection) lookupServer(keyID string) (*store.Server, error) {
	if c.srv.store == nil {
		return nil, errors.New("agentws: no store")
	}
	ctx, cancel := context.WithTimeout(c.ctx, 5*time.Second)
	defer cancel()
	return c.srv.store.GetServerForKey(ctx, c.gameID, c.serverID, keyID)
}

func (c *connection) finishAuth() bool {
	return c.authFinished.CompareAndSwap(false, true)
}

func (c *connection) failAuth(code int, errCode, message, ref string) bool {
	if !c.finishAuth() {
		return false
	}
	_ = c.sendErrorAndClose(code, errCode, message, true, ref)
	return false
}

func (c *connection) serve() {
	defer c.cleanup()

	if !c.authenticate() {
		return
	}
	c.mainLoop()
}

func (c *connection) authenticate() bool {
	// A read deadline context would make the websocket library close the
	// connection before we can send the auth_timeout error, so the timeout is
	// enforced by a timer that writes the error and closes with 4408.
	timer := time.AfterFunc(c.srv.cfg.AuthTimeout, func() {
		if c.authFinished.CompareAndSwap(false, true) {
			_ = c.sendErrorAndClose(CloseAuthTimeout, "auth_timeout", "authentication timed out", true, "")
		}
	})
	defer timer.Stop()

	env, err := c.readEnvelope(c.ctx)
	if err != nil {
		if !c.finishAuth() {
			return false
		}
		if errors.Is(err, errBinaryFrame) || errors.Is(err, errBadJSON) {
			_ = c.sendErrorAndClose(CloseBadHandshake, "bad_handshake", "expected JSON text frame", true, "")
		}
		return false
	}
	if env.V != 1 || env.Type != "auth_init" {
		return c.failAuth(CloseBadHandshake, "bad_handshake", "expected auth_init", "")
	}
	if err := validateIDs(env.GameID, env.ServerID); err != nil {
		return c.failAuth(CloseBadHandshake, "bad_handshake", err.Error(), "")
	}
	c.gameID, c.serverID = env.GameID, env.ServerID

	var init AuthInitBody
	if err := json.Unmarshal(env.Body, &init); err != nil {
		return c.failAuth(CloseBadHandshake, "bad_handshake", "invalid auth_init body", "")
	}
	if init.KeyID == "" || !validNonce(init.ClientNonce) {
		return c.failAuth(CloseBadHandshake, "bad_handshake", "key_id and a 32-byte base64url client_nonce are required", "")
	}
	if !(init.Protocol.Min <= 1 && init.Protocol.Max >= 1) {
		return c.failAuth(CloseBadHandshake, "unsupported_protocol", "protocol peekaboo.v1 is required", "")
	}

	// Key lookup: a missing server/key is not reported here so that an unknown
	// key and a bad proof produce the same authentication failure.
	var secret []byte
	haveKey := false
	srv, lookupErr := c.lookupServer(init.KeyID)
	if lookupErr == nil && srv != nil {
		if decoded, err := base64.RawURLEncoding.DecodeString(srv.KeySecret); err == nil && len(decoded) == 32 {
			secret = decoded
			haveKey = true
			c.serverKind = srv.Kind
		}
	}

	nonceBytes, err := c.randBytes(32)
	if err != nil {
		return c.failAuth(CloseProtocolError, "internal_error", "cannot generate nonce", "")
	}
	serverNonce := base64.RawURLEncoding.EncodeToString(nonceBytes)

	transcript := model.Transcript(c.gameID, c.serverID, init.KeyID, init.ClientNonce, serverNonce)
	// Always compute a proof so the unknown-key path takes the same time as
	// a known key with a wrong proof (no key-existence timing oracle).
	proofSecret := secret
	if !haveKey {
		proofSecret = make([]byte, 32)
	}
	expectedClientProof := model.Proof(proofSecret, "C", transcript)

	if err := c.writeEnvelope(c.ctx, "challenge", ChallengeBody{
		ServerNonce: serverNonce,
		KeyID:       init.KeyID,
		Protocol:    ProtocolRange{Min: 1, Max: 1},
	}); err != nil {
		c.finishAuth()
		return false
	}

	env2, err := c.readEnvelope(c.ctx)
	if err != nil {
		if !c.finishAuth() {
			return false
		}
		if errors.Is(err, errBinaryFrame) || errors.Is(err, errBadJSON) {
			_ = c.sendErrorAndClose(CloseBadHandshake, "bad_handshake", "expected JSON text frame", true, "")
		}
		return false
	}
	if env2.V != 1 || env2.Type != "auth" {
		return c.failAuth(CloseBadHandshake, "bad_handshake", "expected auth", "")
	}
	if env2.GameID != c.gameID || env2.ServerID != c.serverID {
		return c.failAuth(CloseBadHandshake, "id_mismatch", "envelope game_id/server_id does not match the connection", "")
	}
	var ab AuthBody
	_ = json.Unmarshal(env2.Body, &ab)
	match := false
	if haveKey && len(ab.Proof) == len(expectedClientProof) {
		match = subtle.ConstantTimeCompare([]byte(ab.Proof), []byte(expectedClientProof)) == 1
	}
	if !match {
		return c.failAuth(CloseAuthFailed, "authentication_failed", "authentication failed", "")
	}

	if !c.finishAuth() {
		return false
	}

	serviceProof := model.Proof(secret, "S", transcript)

	c.authenticated.Store(true)
	c.register()

	if err := c.writeEnvelope(c.ctx, "welcome", WelcomeBody{
		Protocol:     ProtocolRange{Min: 1, Max: 1},
		ServerProof:  serviceProof,
		HeartbeatMS:  HeartbeatMS,
		ServerTimeMS: c.srv.nowMS(),
		Limits: WelcomeLimits{
			FrameMax:    FrameMaxBytes,
			BatchTarget: BatchTarget,
			BatchMax:    BatchMaxBytes,
			MaxEvents:   MaxEvents,
			MaxErrors:   MaxErrors,
			MaxRooms:    MaxRooms,
			MaxGauges:   MaxGauges,
			InFlight:    DefaultInFlight,
			AckTimeout:  AckTimeoutMS,
		},
	}); err != nil {
		return false
	}

	if c.srv.store != nil {
		ctx, cancel := context.WithTimeout(c.ctx, 5*time.Second)
		_ = c.srv.store.TouchServer(ctx, c.gameID, c.serverID, c.srv.nowMS())
		cancel()
	}
	return true
}

// register makes this connection active for its (game_id, server_id) and
// supersedes any previous connection.
func (c *connection) register() {
	key := hub.Key{GameID: c.gameID, ServerID: c.serverID}
	c.srv.mu.Lock()
	old := c.srv.active[key]
	if old != nil && old != c {
		old.superseded.Store(true)
	}
	c.srv.active[key] = c
	c.srv.mu.Unlock()

	if old != nil && old != c {
		go func() {
			_ = old.ws.Close(websocket.StatusCode(CloseSuperseded), "superseded")
			old.cancel()
		}()
	}
	kind := c.serverKind
	if kind == "" {
		kind = "dedicated"
	}
	c.srv.hub.Connect(c.gameID, c.serverID, c.runID, kind)
}

func (c *connection) cleanup() {
	if c.gameID != "" && c.serverID != "" {
		key := hub.Key{GameID: c.gameID, ServerID: c.serverID}
		c.srv.mu.Lock()
		if c.srv.active[key] == c {
			delete(c.srv.active, key)
		}
		c.srv.mu.Unlock()
	}
	if c.authenticated.Load() && !c.goodbye && !c.superseded.Load() {
		_ = c.srv.hub.Disconnect(c.gameID, c.serverID, false, "connection lost")
	}
}

func (c *connection) mainLoop() {
	for {
		env, err := c.readEnvelope(c.ctx)
		if err != nil {
			if c.ctx.Err() != nil {
				return
			}
			switch {
			case errors.Is(err, errBinaryFrame):
				_ = c.sendErrorAndClose(CloseProtocolError, "protocol_error", "binary frames are not accepted", true, "")
			case errors.Is(err, errBadJSON):
				_ = c.sendErrorAndClose(CloseProtocolError, "protocol_error", "invalid JSON", true, "")
			}
			// Oversize frames are closed by the websocket library with 1009.
			return
		}
		if env.V != 1 || env.Type == "" {
			_ = c.sendErrorAndClose(CloseProtocolError, "bad_envelope", "envelope v must be 1 and type is required", true, "")
			return
		}
		if !c.limiter.allow(time.Now()) {
			_ = c.sendError("rate_limited", "too many messages", false, "")
			continue
		}
		if env.GameID != c.gameID || env.ServerID != c.serverID {
			_ = c.sendErrorAndClose(CloseBadHandshake, "id_mismatch", "envelope game_id/server_id does not match the connection", true, "")
			return
		}
		if env.Type == "goodbye" {
			c.handleGoodbye(env)
			return
		}
		switch env.Type {
		case "hello":
			if err := c.handleHello(env); err != nil {
				return
			}
		case "declarations":
			c.handleDeclarations(env)
		case "heartbeat":
			c.handleHeartbeat(env)
		case "batch":
			c.handleBatch(env)
		case "handlers":
			c.handleHandlers(env)
		case "command_result":
			c.handleCommandResult(env)
		case "auth_init", "auth", "challenge", "welcome", "hello_ok", "declarations_ok", "heartbeat_ok", "batch_ack":
			// Server-bound message types are ignored like unknown non-fatal types.
		default:
			// Unknown non-fatal types are ignored.
		}
	}
}

func (c *connection) handleHello(env *Envelope) error {
	var body HelloBody
	if err := json.Unmarshal(env.Body, &body); err != nil {
		_ = c.sendErrorAndClose(CloseProtocolError, "invalid_hello", "invalid hello body", true, "")
		return errors.New("invalid hello")
	}
	if body.Instance.ID == "" {
		_ = c.sendErrorAndClose(CloseProtocolError, "invalid_hello", "instance.id is required", true, "")
		return errors.New("missing instance id")
	}
	if !validAddonCommit(body.Addon.Commit) {
		_ = c.sendErrorAndClose(CloseProtocolError, "invalid_hello", "addon.commit must be dev or up to 64 hex characters", true, "")
		return errors.New("invalid addon commit")
	}
	neg := negotiate(body.Capabilities)
	c.hello = &body
	c.build = body.Build
	c.instance = body.Instance
	c.runID = body.Instance.ID
	c.negotiated = neg

	c.srv.hub.SetBuild(c.gameID, c.serverID, hub.BuildInfo{
		AppVersion: body.Build.AppVersion,
		BuildID:    body.Build.BuildID,
		Engine:     body.Build.Engine,
	}, body.Addon.Version, body.Addon.Commit)
	c.srv.hub.SetInstance(c.gameID, c.serverID, body.Instance.ID, body.Instance.PID, body.Instance.StartedAtMS)
	if c.srv.onHello != nil {
		c.srv.onHello(c.gameID, c.serverID, body.Instance.ID)
	}
	c.srv.hub.SetCapabilities(c.gameID, c.serverID, neg)
	c.srv.hub.SetHandlers(c.gameID, c.serverID, body.Handlers)

	if c.srv.store != nil {
		ctx, cancel := context.WithTimeout(c.ctx, 5*time.Second)
		kind := c.serverKind
		if kind != "client" {
			kind = "server"
		} else {
			kind = "client"
		}
		var pid *int
		if body.Instance.PID > 0 {
			p := body.Instance.PID
			pid = &p
		}
		started := body.Instance.StartedAtMS
		if started == 0 {
			started = c.srv.nowMS()
		}
		err := c.srv.store.UpsertRun(ctx, store.Run{
			GameID:     c.gameID,
			ServerID:   c.serverID,
			RunID:      body.Instance.ID,
			Kind:       kind,
			AppVersion: body.Build.AppVersion,
			BuildID:    body.Build.BuildID,
			Platform:   body.Build.Engine,
			PID:        pid,
			StartedAt:  started,
		})
		cancel()
		if err != nil {
			_ = c.sendError("store_error", err.Error(), false, "")
		}
	}

	if err := c.writeEnvelope(c.ctx, "hello_ok", HelloOKBody{
		Capabilities:         neg,
		DeclarationsRequired: true,
	}); err != nil {
		return err
	}
	return nil
}

func (c *connection) handleHandlers(env *Envelope) {
	if c.hello == nil {
		return
	}
	var body HandlersBody
	if err := json.Unmarshal(env.Body, &body); err != nil {
		_ = c.sendError("invalid_handlers", "invalid handlers body", false, "")
		return
	}
	c.srv.hub.SetHandlers(c.gameID, c.serverID, body.Names)
}

func (c *connection) handleCommandResult(env *Envelope) {
	if c.hello == nil {
		return
	}
	var body CommandResultBody
	if err := json.Unmarshal(env.Body, &body); err != nil {
		_ = c.sendError("invalid_command_result", "invalid command_result body", false, "")
		return
	}
	if body.CommandID == "" {
		return
	}
	if c.srv.onResult != nil {
		c.srv.onResult(c.gameID, c.serverID, body)
	}
}

func (c *connection) handleHeartbeat(env *Envelope) {
	var body HeartbeatBody
	_ = json.Unmarshal(env.Body, &body)
	now := c.srv.nowMS()
	c.srv.hub.Heartbeat(c.gameID, c.serverID, body.Seq)
	if c.srv.store != nil {
		ctx, cancel := context.WithTimeout(c.ctx, 5*time.Second)
		_ = c.srv.store.TouchServer(ctx, c.gameID, c.serverID, now)
		cancel()
	}
	_ = c.writeEnvelope(c.ctx, "heartbeat_ok", HeartbeatOKBody{
		EchoSeq:      body.Seq,
		ServerTimeMS: now,
	})
}

func (c *connection) handleGoodbye(env *Envelope) {
	var body GoodbyeBody
	_ = json.Unmarshal(env.Body, &body)
	c.goodbye = true
	_ = c.srv.hub.Disconnect(c.gameID, c.serverID, true, body.Reason)
	c.closeWS(websocket.StatusNormalClosure, "goodbye")
}
