package agentws_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/ammunoz/peekaboo/internal/agentws"
	"github.com/ammunoz/peekaboo/internal/hub"
	"github.com/ammunoz/peekaboo/internal/manifest"
	"github.com/ammunoz/peekaboo/internal/model"
	"github.com/ammunoz/peekaboo/internal/store"
)

const testGame = "example-game"

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newFakeClock(ms int64) *fakeClock {
	return &fakeClock{t: time.UnixMilli(ms)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) NowMS() int64 { return c.Now().UnixMilli() }

func (c *fakeClock) Advance(ms int64) {
	c.mu.Lock()
	c.t = c.t.Add(time.Duration(ms) * time.Millisecond)
	c.mu.Unlock()
}

type goldenAuth struct {
	Protocol     string `json:"protocol"`
	GameID       string `json:"game_id"`
	ServerID     string `json:"server_id"`
	KeyID        string `json:"key_id"`
	Secret       string `json:"secret"`
	ClientNonce  string `json:"client_nonce"`
	ServerNonce  string `json:"server_nonce"`
	Transcript   string `json:"transcript"`
	ClientProof  string `json:"client_proof"`
	ServiceProof string `json:"service_proof"`
}

func loadGolden(t *testing.T) goldenAuth {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "contracts", "golden", "auth.json"))
	if err != nil {
		t.Fatal(err)
	}
	var g goldenAuth
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	return g
}

func readRepo(t *testing.T, parts ...string) []byte {
	t.Helper()
	p := filepath.Join(append([]string{"..", ".."}, parts...)...)
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func manifestMap(t *testing.T, gameID string, mutate func(map[string]any)) []byte {
	t.Helper()
	raw := readRepo(t, "examples", "minimal-game", "peekaboo.json")
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	m["game_id"] = gameID
	if mutate != nil {
		mutate(m)
	}
	out, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func openTestStore(t *testing.T, nowMS int64) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()
	if err := st.UpsertGame(ctx, testGame, "Example Game", nowMS); err != nil {
		t.Fatal(err)
	}
	return st
}

type testEnv struct {
	st    *store.Store
	hub   *hub.Hub
	clock *fakeClock
	alive *atomic.Bool
	srv   *agentws.Server
	ts    *httptest.Server
}

func newTestEnv(t *testing.T, nowMS int64, opts ...func(*agentws.Config)) *testEnv {
	t.Helper()
	clock := newFakeClock(nowMS)
	st := openTestStore(t, nowMS)
	alive := &atomic.Bool{}
	alive.Store(true)
	h := hub.New(
		hub.WithClock(clock.Now),
		hub.WithStore(st),
		hub.WithProcessChecker(func(pid int, pidStart int64) (bool, bool) {
			return alive.Load(), true
		}),
	)
	cfg := agentws.Config{Store: st, Hub: h, Now: clock.Now, AuthTimeout: 2 * time.Second}
	for _, o := range opts {
		o(&cfg)
	}
	srv := agentws.New(cfg)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return &testEnv{st: st, hub: h, clock: clock, alive: alive, srv: srv, ts: ts}
}

func addServer(t *testing.T, st *store.Store, gameID, serverID, keyID, secretB64 string, atMS int64) {
	t.Helper()
	err := st.CreateServer(context.Background(), &store.Server{
		GameID: gameID, ServerID: serverID, Kind: "dedicated",
		KeyID: keyID, KeySecret: secretB64, CreatedAt: atMS,
	})
	if err != nil {
		t.Fatal(err)
	}
}

func secretBytes(t *testing.T, b64 string) []byte {
	t.Helper()
	b, err := base64.RawURLEncoding.DecodeString(b64)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func newSecret() string {
	b := make([]byte, 32)
	for i := range b {
		b[i] = byte(i + 7)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

type client struct {
	t        *testing.T
	ws       *websocket.Conn
	gameID   string
	serverID string
	keyID    string
	secret   []byte
	idSeq    int
}

func dial(t *testing.T, ts *httptest.Server, gameID, serverID, keyID string, secret []byte) *client {
	t.Helper()
	url := "ws" + strings.TrimPrefix(ts.URL, "http") + "/v1/server"
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, url, &websocket.DialOptions{
		Subprotocols: []string{agentws.ProtocolName},
	})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	if ws.Subprotocol() != agentws.ProtocolName {
		t.Fatalf("subprotocol = %q, want %q", ws.Subprotocol(), agentws.ProtocolName)
	}
	ws.SetReadLimit(256 * 1024)
	c := &client{t: t, ws: ws, gameID: gameID, serverID: serverID, keyID: keyID, secret: secret}
	t.Cleanup(func() { _ = ws.CloseNow() })
	return c
}

func (c *client) nextID() string {
	c.idSeq++
	return "m_c" + string(rune('0'+c.idSeq%10)) + "_" + strings.Repeat("x", c.idSeq%3)
}

func (c *client) sendRaw(text string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return c.ws.Write(ctx, websocket.MessageText, []byte(text))
}

func (c *client) sendTyped(typ, gameID, serverID string, body any) error {
	var raw json.RawMessage
	if body != nil {
		if rm, ok := body.(json.RawMessage); ok {
			raw = rm
		} else {
			b, err := json.Marshal(body)
			if err != nil {
				return err
			}
			raw = b
		}
	}
	if len(raw) == 0 {
		raw = json.RawMessage("{}")
	}
	c.idSeq++
	env := agentws.Envelope{
		V:        1,
		Type:     typ,
		GameID:   gameID,
		ServerID: serverID,
		ID:       "m_c" + itoa(c.idSeq),
		TS:       time.Now().UnixMilli(),
		Body:     raw,
	}
	b, err := json.Marshal(env)
	if err != nil {
		return err
	}
	return c.sendRaw(string(b))
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

func (c *client) send(typ string, body any) error {
	return c.sendTyped(typ, c.gameID, c.serverID, body)
}

func (c *client) readEnv() (*agentws.Envelope, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	typ, data, err := c.ws.Read(ctx)
	if err != nil {
		return nil, err
	}
	if typ != websocket.MessageText {
		c.t.Fatalf("received non-text frame")
	}
	var env agentws.Envelope
	if err := json.Unmarshal(data, &env); err != nil {
		c.t.Fatalf("unmarshal envelope: %v", err)
	}
	return &env, nil
}

func (c *client) mustRead() *agentws.Envelope {
	c.t.Helper()
	env, err := c.readEnv()
	if err != nil {
		c.t.Fatalf("read envelope: %v", err)
	}
	return env
}

func (c *client) expectType(want string, out any) *agentws.Envelope {
	c.t.Helper()
	env := c.mustRead()
	if env.Type != want {
		c.t.Fatalf("message type = %q, want %q (body=%s)", env.Type, want, env.Body)
	}
	if out != nil {
		if err := json.Unmarshal(env.Body, out); err != nil {
			c.t.Fatalf("unmarshal %s body: %v (%s)", want, err, env.Body)
		}
	}
	return env
}

func (c *client) expectError() agentws.ErrorBody {
	c.t.Helper()
	env := c.mustRead()
	if env.Type != "error" {
		c.t.Fatalf("message type = %q, want error (body=%s)", env.Type, env.Body)
	}
	var eb agentws.ErrorBody
	if err := json.Unmarshal(env.Body, &eb); err != nil {
		c.t.Fatalf("unmarshal error: %v", err)
	}
	return eb
}

func randomClientNonce(t *testing.T) string {
	t.Helper()
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// auth performs the full auth handshake and returns the welcome body.
func (c *client) auth(clientNonce string) (agentws.ChallengeBody, agentws.WelcomeBody) {
	c.t.Helper()
	if clientNonce == "" {
		clientNonce = randomClientNonce(c.t)
	}
	if err := c.send("auth_init", agentws.AuthInitBody{
		KeyID:       c.keyID,
		ClientNonce: clientNonce,
		Protocol:    agentws.ProtocolRange{Min: 1, Max: 1},
	}); err != nil {
		c.t.Fatalf("send auth_init: %v", err)
	}
	var ch agentws.ChallengeBody
	c.expectType("challenge", &ch)
	transcript := model.Transcript(c.gameID, c.serverID, c.keyID, clientNonce, ch.ServerNonce)
	proof := model.Proof(c.secret, "C", transcript)
	if err := c.send("auth", agentws.AuthBody{Proof: proof}); err != nil {
		c.t.Fatalf("send auth: %v", err)
	}
	var welcome agentws.WelcomeBody
	c.expectType("welcome", &welcome)
	return ch, welcome
}

func (c *client) helloAndDeclare(manifestBody []byte, caps map[string]int, instanceID string) agentws.HelloOKBody {
	c.t.Helper()
	if caps == nil {
		caps = fullCaps()
	}
	if err := c.send("hello", agentws.HelloBody{
		Build: agentws.BuildBody{AppVersion: "0.1.0", BuildID: "b1", Engine: "godot-4.5"},
		Addon: agentws.AddonBody{Version: "1.0.0"},
		Instance: agentws.InstanceBody{
			ID: instanceID, PID: 4242, StartedAtMS: 1766966300000,
		},
		Capabilities: caps,
	}); err != nil {
		c.t.Fatalf("send hello: %v", err)
	}
	var hok agentws.HelloOKBody
	c.expectType("hello_ok", &hok)
	if err := c.send("declarations", json.RawMessage(manifestBody)); err != nil {
		c.t.Fatalf("send declarations: %v", err)
	}
	var dok agentws.DeclarationsOKBody
	c.expectType("declarations_ok", &dok)
	return hok
}

func fullCaps() map[string]int {
	return map[string]int{
		"core": 1, "gauges": 1, "events": 1, "commands": 1, "error_capture": 1,
		"rooms": 1, "players": 1, "matches": 1, "scores": 1, "participation": 1,
		"feedback": 1,
	}
}

func (c *client) readCloseCode() websocket.StatusCode {
	c.t.Helper()
	for i := 0; i < 5; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		typ, data, err := c.ws.Read(ctx)
		cancel()
		if err != nil {
			return websocket.CloseStatus(err)
		}
		// Drain any final error envelope before the close frame.
		if typ == websocket.MessageText && len(data) > 0 {
			var env agentws.Envelope
			if json.Unmarshal(data, &env) == nil && env.Type == "error" {
				continue
			}
		}
	}
	return -1
}

func TestGoldenAuthAndPipeline(t *testing.T) {
	g := loadGolden(t)
	clockMS := int64(1766966400000)
	var serverNonceBytes [32]byte
	if b, err := base64.RawURLEncoding.DecodeString(g.ServerNonce); err != nil || len(b) != 32 {
		t.Fatalf("golden server_nonce: %v len=%d", err, len(b))
	} else {
		copy(serverNonceBytes[:], b)
	}
	env := newTestEnv(t, clockMS, func(cfg *agentws.Config) {
		cfg.Rand = bytes.NewReader(serverNonceBytes[:])
	})
	addServer(t, env.st, g.GameID, g.ServerID, g.KeyID, g.Secret, clockMS)

	c := dial(t, env.ts, g.GameID, g.ServerID, g.KeyID, secretBytes(t, g.Secret))
	// Manually replay the golden auth vector using golden client_nonce/proof.
	if err := c.send("auth_init", agentws.AuthInitBody{
		KeyID:       g.KeyID,
		ClientNonce: g.ClientNonce,
		Protocol:    agentws.ProtocolRange{Min: 1, Max: 1},
	}); err != nil {
		t.Fatal(err)
	}
	var ch agentws.ChallengeBody
	c.expectType("challenge", &ch)
	if ch.ServerNonce != g.ServerNonce {
		t.Fatalf("challenge server_nonce = %q, want golden %q", ch.ServerNonce, g.ServerNonce)
	}
	if ch.KeyID != g.KeyID || ch.Protocol.Min != 1 || ch.Protocol.Max != 1 {
		t.Fatalf("challenge = %+v", ch)
	}
	transcript := model.Transcript(g.GameID, g.ServerID, g.KeyID, g.ClientNonce, ch.ServerNonce)
	if transcript != g.Transcript {
		t.Fatalf("transcript mismatch:\n%s\n%s", transcript, g.Transcript)
	}
	proof := model.Proof(secretBytes(t, g.Secret), "C", transcript)
	if proof != g.ClientProof {
		t.Fatalf("client proof = %s, want golden %s", proof, g.ClientProof)
	}
	if err := c.send("auth", agentws.AuthBody{Proof: proof}); err != nil {
		t.Fatal(err)
	}
	var welcome agentws.WelcomeBody
	c.expectType("welcome", &welcome)
	if welcome.ServerProof != g.ServiceProof {
		t.Fatalf("server_proof = %s, want golden %s", welcome.ServerProof, g.ServiceProof)
	}
	if welcome.HeartbeatMS != 1000 || welcome.ServerTimeMS != clockMS || welcome.Limits.FrameMax != 65536 {
		t.Fatalf("welcome = %+v", welcome)
	}
	if got := env.hub.Health(g.GameID, g.ServerID); got != hub.HealthStarting {
		t.Fatalf("health after welcome = %q, want starting", got)
	}

	// hello: unknown capability is ignored, supported ones intersected.
	if err := c.send("hello", agentws.HelloBody{
		Build:        agentws.BuildBody{AppVersion: "0.1.0", BuildID: "b1", Engine: "godot-4.5"},
		Addon:        agentws.AddonBody{Version: "1.0.0"},
		Instance:     agentws.InstanceBody{ID: "i_gold", PID: 4242, StartedAtMS: 1766966300000},
		Capabilities: map[string]int{"core": 1, "gauges": 1, "events": 1, "commands": 1, "error_capture": 1, "rooms": 1, "players": 1, "matches": 1, "scores": 1, "participation": 1, "bogus": 7},
	}); err != nil {
		t.Fatal(err)
	}
	var hok agentws.HelloOKBody
	c.expectType("hello_ok", &hok)
	if hok.Capabilities["core"] != 1 || hok.Capabilities["rooms"] != 1 || hok.Capabilities["participation"] != 1 {
		t.Fatalf("hello_ok caps = %v", hok.Capabilities)
	}
	if _, has := hok.Capabilities["bogus"]; has {
		t.Fatalf("unknown capability was negotiated: %v", hok.Capabilities)
	}
	if !hok.DeclarationsRequired {
		t.Fatal("declarations_required should be true")
	}

	// Invalid declaration is rejected whole with a pointer and no manifest stored.
	bad := manifestMap(t, testGame, func(m map[string]any) { m["bogus_field"] = true })
	if err := c.send("declarations", json.RawMessage(bad)); err != nil {
		t.Fatal(err)
	}
	eb := c.expectError()
	if eb.Code != "invalid_declaration" || eb.Fatal {
		t.Fatalf("invalid declaration error = %+v", eb)
	}
	if eb.Ref != "/bogus_field" || !strings.Contains(eb.Message, "bogus_field") {
		t.Fatalf("invalid declaration pointer = %+v", eb)
	}
	if got := env.hub.Health(g.GameID, g.ServerID); got != hub.HealthStarting {
		t.Fatalf("health after rejected declaration = %q, want starting", got)
	}

	// Valid declaration for the connection's game id.
	good := manifestMap(t, testGame, nil)
	goodHash, err := manifest.Hash(good)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.send("declarations", json.RawMessage(good)); err != nil {
		t.Fatal(err)
	}
	var dok agentws.DeclarationsOKBody
	c.expectType("declarations_ok", &dok)
	if dok.SchemaHash != goodHash || len(dok.Warnings) != 0 {
		t.Fatalf("declarations_ok = %+v, want hash %s", dok, goodHash)
	}
	ctx := context.Background()
	game, err := env.st.GetGame(ctx, testGame)
	if err != nil || game.CurrentManifestHash != goodHash {
		t.Fatalf("game current manifest = %+v, %v", game, err)
	}
	if _, err := env.st.GetManifest(ctx, testGame, goodHash); err != nil {
		t.Fatalf("manifest not stored: %v", err)
	}
	run, err := env.st.GetRun(ctx, testGame, g.ServerID, "i_gold")
	if err != nil || run.ManifestHash != goodHash {
		t.Fatalf("run after declarations = %+v, %v", run, err)
	}
	if got := env.hub.Health(g.GameID, g.ServerID); got != hub.HealthOK {
		t.Fatalf("health after declarations = %q, want ok", got)
	}

	// Heartbeat echo.
	if err := c.send("heartbeat", map[string]any{"seq": 7, "mono_ms": 1234, "queued": map[string]int{}, "dropped": map[string]int{}}); err != nil {
		t.Fatal(err)
	}
	var hb agentws.HeartbeatOKBody
	c.expectType("heartbeat_ok", &hb)
	if hb.EchoSeq != 7 || hb.ServerTimeMS != clockMS {
		t.Fatalf("heartbeat_ok = %+v", hb)
	}
	snap, ok := env.hub.Snapshot(g.GameID, g.ServerID)
	if !ok || snap.HeartbeatSeq != 7 || snap.InstanceID != "i_gold" || snap.PID != 4242 || snap.Build.BuildID != "b1" {
		t.Fatalf("hub snapshot = %+v, %v", snap, ok)
	}
	if snap.ManifestHash != goodHash || snap.SchemaHash != goodHash || len(snap.Commands) == 0 {
		t.Fatalf("hub declaration fields = %+v", snap)
	}

	// Batch: one valid event, one unknown event rejected, rooms, gauges, error.
	batch := agentws.BatchBody{
		BatchID: "b_0001",
		Seq:     1,
		Events: []agentws.EventEntry{
			{Name: "player.joined", AtMS: clockMS - 100, RoomID: "r_a1b2c3", PlayerRef: "seat-2"},
			{Name: "player.bogus", AtMS: clockMS - 50, PlayerRef: "seat-3"},
		},
		Gauges: map[string]float64{"rooms.open": 1},
		Rooms: []agentws.RoomUpdate{
			{RoomID: "r_a1b2c3", State: map[string]any{"phase": "playing"}},
			{RoomID: "r_stale", State: nil},
		},
		Errors: []agentws.ErrorEntry{{
			Kind: "TypeError", Message: "boom 42 at /tmp/x.gd:7",
			Stack: []string{"at f (a.gd:1)", "at g (b.gd:2)"}, Occurrences: 1,
		}},
	}
	if err := c.send("batch", batch); err != nil {
		t.Fatal(err)
	}
	var ack agentws.BatchAckBody
	c.expectType("batch_ack", &ack)
	if !ack.Accepted || ack.BatchID != "b_0001" || ack.Seq != 1 {
		t.Fatalf("batch_ack = %+v", ack)
	}
	if ack.Counts["events"] != 1 || ack.Counts["errors"] != 1 || ack.Counts["samples"] != 1 || ack.Counts["gauges"] != 1 || ack.Counts["rooms"] != 2 {
		t.Fatalf("batch_ack counts = %v", ack.Counts)
	}
	if len(ack.Rejects) != 1 || ack.Rejects[0].Path != "events.1.name" || ack.Rejects[0].Code != "unknown_event" {
		t.Fatalf("batch_ack rejects = %+v", ack.Rejects)
	}
	if n, err := env.st.CountEvents(ctx, testGame, g.ServerID); err != nil || n != 1 {
		t.Fatalf("stored events = %d, %v; want 1", n, err)
	}
	if n, err := env.st.CountSamples(ctx, testGame, g.ServerID); err != nil || n != 1 {
		t.Fatalf("stored samples = %d, %v; want 1", n, err)
	}
	groups, err := env.st.ListErrorGroups(ctx, testGame, g.ServerID, "server")
	if err != nil || len(groups) != 1 || groups[0].Count != 1 {
		t.Fatalf("error groups = %+v, %v", groups, err)
	}
	snap, _ = env.hub.Snapshot(g.GameID, g.ServerID)
	if _, has := snap.Rooms["r_a1b2c3"]; !has {
		t.Fatalf("hub rooms missing r_a1b2c3: %+v", snap.Rooms)
	}
	if _, has := snap.Rooms["r_stale"]; has {
		t.Fatalf("hub rooms should not contain removed r_stale: %+v", snap.Rooms)
	}
	if snap.Gauges["rooms.open"] != 1 {
		t.Fatalf("hub gauges = %+v", snap.Gauges)
	}

	// Duplicate batch_id is applied once and returns the same ack.
	if err := c.send("batch", batch); err != nil {
		t.Fatal(err)
	}
	var ack2 agentws.BatchAckBody
	c.expectType("batch_ack", &ack2)
	if ack2.Accepted != ack.Accepted || ack2.Counts["events"] != 1 || ack2.Counts["errors"] != 1 ||
		len(ack2.Rejects) != 1 || ack2.Rejects[0] != ack.Rejects[0] {
		t.Fatalf("duplicate batch ack = %+v, want %+v", ack2, ack)
	}
	if n, _ := env.st.CountEvents(ctx, testGame, g.ServerID); n != 1 {
		t.Fatalf("events after duplicate batch = %d, want 1", n)
	}
	if n, _ := env.st.CountSamples(ctx, testGame, g.ServerID); n != 1 {
		t.Fatalf("samples after duplicate batch = %d, want 1", n)
	}
	groups, _ = env.st.ListErrorGroups(ctx, testGame, g.ServerID, "server")
	if len(groups) != 1 || groups[0].Count != 1 {
		t.Fatalf("error groups after duplicate = %+v", groups)
	}

	// Health degrades with a fake clock: >3s degraded, >7s unresponsive.
	env.clock.Advance(3001)
	if got := env.hub.Health(g.GameID, g.ServerID); got != hub.HealthDegraded {
		t.Fatalf("health after 3.001s = %q, want degraded", got)
	}
	env.clock.Advance(4001)
	if got := env.hub.Health(g.GameID, g.ServerID); got != hub.HealthUnresponsive {
		t.Fatalf("health after 7.002s = %q, want unresponsive", got)
	}
	if err := c.send("heartbeat", map[string]any{"seq": 8, "mono_ms": 2234}); err != nil {
		t.Fatal(err)
	}
	var hb2 agentws.HeartbeatOKBody
	c.expectType("heartbeat_ok", &hb2)
	if hb2.EchoSeq != 8 || hb2.ServerTimeMS != env.clock.NowMS() {
		t.Fatalf("heartbeat_ok 2 = %+v", hb2)
	}
	if got := env.hub.Health(g.GameID, g.ServerID); got != hub.HealthOK {
		t.Fatalf("health after new heartbeat = %q, want ok", got)
	}

	// Clean goodbye ends the run cleanly and does not create a crash group.
	if err := c.send("goodbye", agentws.GoodbyeBody{Reason: "shutdown"}); err != nil {
		t.Fatal(err)
	}
	if code := c.readCloseCode(); code != websocket.StatusNormalClosure {
		t.Fatalf("goodbye close code = %d, want 1000", code)
	}
	waitFor(t, 2*time.Second, func() bool {
		r, err := env.st.GetRun(ctx, testGame, g.ServerID, "i_gold")
		return err == nil && r.EndReason == "stopped" && r.Clean && r.EndedAt != nil
	}, "run ended stopped/clean after goodbye")
	groups, _ = env.st.ListErrorGroups(ctx, testGame, g.ServerID, "server")
	for _, gr := range groups {
		if gr.Title == "server exited without goodbye" {
			t.Fatalf("clean goodbye created a crash group: %+v", gr)
		}
	}
	snap, _ = env.hub.Snapshot(g.GameID, g.ServerID)
	if snap.Connected || !snap.Goodbye {
		t.Fatalf("hub state after goodbye = %+v", snap)
	}
}

func TestBadProofAndUnknownKeyIdenticalError(t *testing.T) {
	env := newTestEnv(t, 1766966400000)
	g := loadGolden(t)
	addServer(t, env.st, testGame, "prod", "k1", g.Secret, 1)

	attempt := func(keyID string) (agentws.ErrorBody, websocket.StatusCode) {
		c := dial(t, env.ts, testGame, "prod", keyID, secretBytes(t, g.Secret))
		if err := c.send("auth_init", agentws.AuthInitBody{
			KeyID: keyID, ClientNonce: randomClientNonce(t),
			Protocol: agentws.ProtocolRange{Min: 1, Max: 1},
		}); err != nil {
			t.Fatal(err)
		}
		var ch agentws.ChallengeBody
		c.expectType("challenge", &ch)
		if err := c.send("auth", agentws.AuthBody{Proof: "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"}); err != nil {
			t.Fatal(err)
		}
		eb := c.expectError()
		code := c.readCloseCode()
		return eb, code
	}

	badProof, code1 := attempt("k1")
	unknownKey, code2 := attempt("nope")
	if code1 != agentws.CloseAuthFailed || code2 != agentws.CloseAuthFailed {
		t.Fatalf("close codes = %d, %d; want 4401", code1, code2)
	}
	if badProof != unknownKey {
		t.Fatalf("bad proof error %+v differs from unknown key error %+v", badProof, unknownKey)
	}
	if badProof.Code != "authentication_failed" || !badProof.Fatal {
		t.Fatalf("auth error = %+v", badProof)
	}
}

func TestWrongIDsAndInvalidIDsFatal(t *testing.T) {
	env := newTestEnv(t, 1766966400000)
	g := loadGolden(t)
	addServer(t, env.st, testGame, "prod", "k1", g.Secret, 1)

	// Invalid game_id pattern gets a clear handshake error.
	c0 := dial(t, env.ts, "G", "prod", "k1", secretBytes(t, g.Secret))
	if err := c0.sendTyped("auth_init", "G", "prod", agentws.AuthInitBody{
		KeyID: "k1", ClientNonce: randomClientNonce(t), Protocol: agentws.ProtocolRange{Min: 1, Max: 1},
	}); err != nil {
		t.Fatal(err)
	}
	eb := c0.expectError()
	if eb.Code != "bad_handshake" || !strings.Contains(eb.Message, "invalid game_id") {
		t.Fatalf("invalid game id error = %+v", eb)
	}
	if code := c0.readCloseCode(); code != agentws.CloseBadHandshake {
		t.Fatalf("invalid game id close code = %d, want 4400", code)
	}

	// Wrong game_id/server_id on an envelope is fatal.
	c := dial(t, env.ts, testGame, "prod", "k1", secretBytes(t, g.Secret))
	c.auth("")
	if err := c.sendTyped("heartbeat", "other-game", "prod", map[string]any{"seq": 1}); err != nil {
		t.Fatal(err)
	}
	eb = c.expectError()
	if eb.Code != "id_mismatch" || !eb.Fatal {
		t.Fatalf("id mismatch error = %+v", eb)
	}
	if code := c.readCloseCode(); code != agentws.CloseBadHandshake {
		t.Fatalf("id mismatch close code = %d, want 4400", code)
	}
}

func TestUndeclaredCapabilityRejected(t *testing.T) {
	env := newTestEnv(t, 1766966400000)
	g := loadGolden(t)
	addServer(t, env.st, testGame, "prod", "k1", g.Secret, 1)

	m := manifestMap(t, testGame, func(m map[string]any) {
		m["capabilities"] = []string{"rooms", "players", "matches"}
		delete(m, "feedback")
	})
	c := dial(t, env.ts, testGame, "prod", "k1", secretBytes(t, g.Secret))
	c.auth("")
	c.helloAndDeclare(m, nil, "i_caps")
	now := env.clock.NowMS()
	if err := c.send("batch", agentws.BatchBody{
		BatchID: "b_caps",
		Seq:     1,
		Events: []agentws.EventEntry{
			{Name: "scores.recorded", AtMS: now - 10, Props: map[string]any{
				"activity": "gather", "rules_version": "gather-1", "results": []any{},
			}},
			{Name: "game.powerup", AtMS: now - 10, Props: map[string]any{"kind": "speed"}},
		},
	}); err != nil {
		t.Fatal(err)
	}
	var ack agentws.BatchAckBody
	c.expectType("batch_ack", &ack)
	if !ack.Accepted || ack.Counts["events"] != 0 {
		t.Fatalf("ack = %+v", ack)
	}
	if len(ack.Rejects) != 2 {
		t.Fatalf("rejects = %+v", ack.Rejects)
	}
	for _, r := range ack.Rejects {
		if r.Code != "undeclared_capability" {
			t.Fatalf("reject = %+v, want undeclared_capability", r)
		}
	}

	// An undeclared custom event on a manifest that does declare custom_events.
	m2 := manifestMap(t, testGame, nil)
	c2 := dial(t, env.ts, testGame, "prod", "k1", secretBytes(t, g.Secret))
	c2.auth("")
	c2.helloAndDeclare(m2, nil, "i_custom")
	if err := c2.send("batch", agentws.BatchBody{
		BatchID: "b_custom",
		Seq:     2,
		Events:  []agentws.EventEntry{{Name: "game.notdeclared", AtMS: now - 10}},
	}); err != nil {
		t.Fatal(err)
	}
	var ack2 agentws.BatchAckBody
	c2.expectType("batch_ack", &ack2)
	if len(ack2.Rejects) != 1 || ack2.Rejects[0].Code != "unknown_event" {
		t.Fatalf("custom event rejects = %+v", ack2.Rejects)
	}
}

func TestCrashVsCleanAndLiveness(t *testing.T) {
	env := newTestEnv(t, 1766966400000)
	g := loadGolden(t)
	secret := secretBytes(t, g.Secret)
	addServer(t, env.st, testGame, "prod", "k1", g.Secret, 1)
	ctx := context.Background()
	var m []byte
	m = manifestMap(t, testGame, nil)

	// Crash: abrupt close without goodbye.
	c1 := dial(t, env.ts, testGame, "prod", "k1", secret)
	c1.auth("")
	c1.helloAndDeclare(m, nil, "i_crash")
	if err := c1.ws.CloseNow(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 2*time.Second, func() bool {
		r, err := env.st.GetRun(ctx, testGame, "prod", "i_crash")
		return err == nil && r.EndReason == "crashed" && !r.Clean && r.EndedAt != nil
	}, "run marked crashed after unclean disconnect")
	waitFor(t, 2*time.Second, func() bool {
		groups, err := env.st.ListErrorGroups(ctx, testGame, "prod", "server")
		if err != nil || len(groups) == 0 {
			return false
		}
		for _, gr := range groups {
			if gr.Title == "server exited without goodbye" && gr.Count == 1 {
				return true
			}
		}
		return false
	}, "crash error group created")
	if got := env.hub.Health(testGame, "prod"); got != hub.HealthLinkDown {
		t.Fatalf("health after crash, process alive = %q, want link_down", got)
	}
	env.alive.Store(false)
	if got := env.hub.Health(testGame, "prod"); got != hub.HealthDown {
		t.Fatalf("health after crash, process gone = %q, want down", got)
	}
	env.alive.Store(true)

	// Clean goodbye: stopped/clean, no second crash group.
	c2 := dial(t, env.ts, testGame, "prod", "k1", secret)
	c2.auth("")
	c2.helloAndDeclare(m, nil, "i_clean")
	if err := c2.send("goodbye", agentws.GoodbyeBody{Reason: "shutdown"}); err != nil {
		t.Fatal(err)
	}
	if code := c2.readCloseCode(); code != websocket.StatusNormalClosure {
		t.Fatalf("goodbye close code = %d", code)
	}
	run, err := env.st.GetRun(ctx, testGame, "prod", "i_clean")
	if err != nil || run.EndReason != "stopped" || !run.Clean {
		t.Fatalf("clean run = %+v, %v", run, err)
	}
	groups, err := env.st.ListErrorGroups(ctx, testGame, "prod", "server")
	if err != nil {
		t.Fatal(err)
	}
	crashGroups := 0
	for _, gr := range groups {
		if gr.Title == "server exited without goodbye" {
			crashGroups++
		}
	}
	if crashGroups != 1 {
		t.Fatalf("crash groups after clean goodbye = %d, want 1", crashGroups)
	}
}

func TestManifestDriftAndAudit(t *testing.T) {
	env := newTestEnv(t, 1766966400000)
	g := loadGolden(t)
	addServer(t, env.st, testGame, "prod", "k1", g.Secret, 1)
	k2 := newSecret()
	addServer(t, env.st, testGame, "prod2", "k2", k2, 1)

	mA := manifestMap(t, testGame, nil)
	hashA, _ := manifest.Hash(mA)
	mB := manifestMap(t, testGame, func(m map[string]any) {
		m["display_name"] = "Minimal Game B"
		m["labels"] = map[string]any{"room": "Lobby", "activity": "Game"}
	})
	hashB, _ := manifest.Hash(mB)
	if hashA == hashB {
		t.Fatal("test manifests should differ")
	}

	cA := dial(t, env.ts, testGame, "prod", "k1", secretBytes(t, g.Secret))
	cA.auth("")
	cA.helloAndDeclare(mA, nil, "i_a")

	cB := dial(t, env.ts, testGame, "prod2", "k2", secretBytes(t, k2))
	cB.auth("")
	cB.helloAndDeclare(mB, nil, "i_b")

	ctx := context.Background()
	game, err := env.st.GetGame(ctx, testGame)
	if err != nil || game.CurrentManifestHash != hashB {
		t.Fatalf("current manifest = %+v, %v; want latest %s", game, err, hashB)
	}
	sA, err := env.st.GetServer(ctx, testGame, "prod")
	if err != nil || sA.Drift != 1 {
		t.Fatalf("prod drift = %+v, %v; want 1", sA, err)
	}
	sB, err := env.st.GetServer(ctx, testGame, "prod2")
	if err != nil || sB.Drift != 0 {
		t.Fatalf("prod2 drift = %+v, %v; want 0", sB, err)
	}
	if _, err := env.st.GetManifest(ctx, testGame, hashA); err != nil {
		t.Fatalf("manifest A not stored immutably: %v", err)
	}
	if _, err := env.st.GetManifest(ctx, testGame, hashB); err != nil {
		t.Fatalf("manifest B not stored immutably: %v", err)
	}
	audit, err := env.st.ListAudit(ctx, testGame, 20)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, a := range audit {
		if a.Action == "manifest.changed" && a.ServerID == "prod2" &&
			strings.Contains(a.Params, hashA) && strings.Contains(a.Params, hashB) &&
			strings.Contains(a.Params, "display_name") {
			found = true
		}
	}
	if !found {
		t.Fatalf("audit diff entry for manifest drift not found: %+v", audit)
	}
}

func TestOversizeFrameClosed1009(t *testing.T) {
	env := newTestEnv(t, 1766966400000)
	g := loadGolden(t)
	addServer(t, env.st, testGame, "prod", "k1", g.Secret, 1)

	c := dial(t, env.ts, testGame, "prod", "k1", secretBytes(t, g.Secret))
	c.auth("")
	huge := `{"v":1,"type":"heartbeat","game_id":"example-game","server_id":"prod","id":"m_1","ts":0,"body":{"seq":1,"pad":"` +
		strings.Repeat("x", agentws.FrameMaxBytes) + `"}}`
	_ = c.sendRaw(huge)
	if code := c.readCloseCode(); code != websocket.StatusMessageTooBig {
		t.Fatalf("oversize close code = %d, want 1009", code)
	}
}

func TestAuthTimeoutClosed4408(t *testing.T) {
	env := newTestEnv(t, 1766966400000, func(cfg *agentws.Config) {
		cfg.AuthTimeout = 120 * time.Millisecond
	})
	c := dial(t, env.ts, testGame, "prod", "k1", []byte("01234567890123456789012345678901"))
	eb := c.expectError()
	if eb.Code != "auth_timeout" || !eb.Fatal {
		t.Fatalf("auth timeout error = %+v", eb)
	}
	if code := c.readCloseCode(); code != agentws.CloseAuthTimeout {
		t.Fatalf("auth timeout close code = %d, want 4408", code)
	}
}

func TestSupersededClose4001(t *testing.T) {
	env := newTestEnv(t, 1766966400000)
	g := loadGolden(t)
	secret := secretBytes(t, g.Secret)
	addServer(t, env.st, testGame, "prod", "k1", g.Secret, 1)

	c1 := dial(t, env.ts, testGame, "prod", "k1", secret)
	c1.auth("")
	c1.helloAndDeclare(manifestMap(t, testGame, nil), nil, "i_old")

	c2 := dial(t, env.ts, testGame, "prod", "k1", secret)
	c2.auth("")
	if code := c1.readCloseCode(); code != agentws.CloseSuperseded {
		t.Fatalf("superseded close code = %d, want 4001", code)
	}
	// The new connection remains healthy and the old connection did not crash the run.
	c2.helloAndDeclare(manifestMap(t, testGame, nil), nil, "i_new")
	if got := env.hub.Health(testGame, "prod"); got != hub.HealthOK {
		t.Fatalf("health on new connection = %q, want ok", got)
	}
	ctx := context.Background()
	run, err := env.st.GetRun(ctx, testGame, "prod", "i_old")
	if err != nil {
		t.Fatal(err)
	}
	if run.EndReason == "crashed" {
		t.Fatalf("superseded run was marked crashed: %+v", run)
	}
}

func feedbackManifest(t *testing.T, version int, label string) []byte {
	return manifestMap(t, testGame, func(m map[string]any) {
		m["feedback"] = []any{map[string]any{
			"id":      "post_match",
			"version": version,
			"label":   label,
			"questions": []any{
				map[string]any{"key": "fun", "type": "int", "min": 1, "max": 5},
			},
		}}
	})
}

func TestDeclarationsRegisterFeedbackForms(t *testing.T) {
	env := newTestEnv(t, 1766966400000)
	g := loadGolden(t)
	addServer(t, env.st, testGame, "prod", "k1", g.Secret, 1)
	c := dial(t, env.ts, testGame, "prod", "k1", secretBytes(t, g.Secret))
	c.auth("")

	m1 := feedbackManifest(t, 1, "Post-match")
	c.helloAndDeclare(m1, nil, "i_fb")
	ctx := context.Background()
	rows, err := env.st.ListFeedbackForms(ctx, testGame)
	if err != nil || len(rows) != 1 || rows[0].FormID != "post_match" || rows[0].Version != 1 {
		t.Fatalf("forms after first declaration = %+v, %v", rows, err)
	}
	firstHash, err := manifest.Hash(m1)
	if err != nil {
		t.Fatal(err)
	}
	game, err := env.st.GetGame(ctx, testGame)
	if err != nil || game.CurrentManifestHash != firstHash {
		t.Fatalf("current manifest after first declaration = %+v, %v", game, err)
	}

	// The same version with a changed label is rejected and the current manifest stays.
	mChanged := feedbackManifest(t, 1, "Changed label")
	if err := c.send("declarations", json.RawMessage(mChanged)); err != nil {
		t.Fatal(err)
	}
	eb := c.expectError()
	if eb.Code != "invalid_declaration" || eb.Fatal || eb.Ref != "/feedback" {
		t.Fatalf("conflict error = %+v", eb)
	}
	game, err = env.st.GetGame(ctx, testGame)
	if err != nil || game.CurrentManifestHash != firstHash {
		t.Fatalf("current manifest after conflict = %+v, %v", game, err)
	}
	stored, err := env.st.GetFeedbackForm(ctx, testGame, "post_match", 1)
	if err != nil || stored.Hash != rows[0].Hash || !strings.Contains(stored.Definition, "Post-match") {
		t.Fatalf("stored form after conflict = %+v, %v", stored, err)
	}

	// A new version is accepted and both versions are stored.
	m2 := feedbackManifest(t, 2, "Post-match v2")
	secondHash, err := manifest.Hash(m2)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.send("declarations", json.RawMessage(m2)); err != nil {
		t.Fatal(err)
	}
	var dok agentws.DeclarationsOKBody
	c.expectType("declarations_ok", &dok)
	if dok.SchemaHash != secondHash {
		t.Fatalf("declarations_ok hash = %s, want %s", dok.SchemaHash, secondHash)
	}
	rows, err = env.st.ListFeedbackForms(ctx, testGame)
	if err != nil || len(rows) != 2 || rows[0].Version != 1 || rows[1].Version != 2 {
		t.Fatalf("forms after second version = %+v, %v", rows, err)
	}
	game, err = env.st.GetGame(ctx, testGame)
	if err != nil || game.CurrentManifestHash != secondHash {
		t.Fatalf("current manifest after second version = %+v, %v", game, err)
	}
}

func intPtr(v int) *int { return &v }

func feedbackFormMap(anonymous bool) map[string]any {
	return map[string]any{
		"id":        "post_match",
		"version":   1,
		"label":     "Post-match",
		"anonymous": anonymous,
		"questions": []any{
			map[string]any{"key": "fun", "type": "int", "min": 1, "max": 5},
			map[string]any{"key": "again", "type": "bool"},
			map[string]any{"key": "mood", "type": "enum", "values": []any{"ok", "great"}},
			map[string]any{"key": "fair", "type": "float", "min": 0, "max": 10},
			map[string]any{"key": "comment", "type": "string", "max_len": 1000},
		},
	}
}

func feedbackManifestWith(t *testing.T, form map[string]any) []byte {
	t.Helper()
	return manifestMap(t, testGame, func(m map[string]any) {
		m["feedback"] = []any{form}
	})
}

func newFeedbackClient(t *testing.T, env *testEnv, m []byte, caps map[string]int, instance string) *client {
	t.Helper()
	g := loadGolden(t)
	addServer(t, env.st, testGame, "prod", "k1", g.Secret, 1)
	c := dial(t, env.ts, testGame, "prod", "k1", secretBytes(t, g.Secret))
	c.auth("")
	c.helloAndDeclare(m, caps, instance)
	return c
}

func queryInt(t *testing.T, env *testEnv, query string, args ...any) int {
	t.Helper()
	var n int
	if err := env.st.ReadDB().QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	return n
}

func TestFeedbackBatchSubmittedStoredAndPublishes(t *testing.T) {
	now := int64(1766966400000) + 120000
	at := now - 1000
	env := newTestEnv(t, now)
	c := newFeedbackClient(t, env, feedbackManifestWith(t, feedbackFormMap(false)), nil, "i_fb_store")

	fbEvents := make(chan hub.Event, 8)
	env.hub.Subscribe(func(ev hub.Event) {
		if ev.Type == "feedback" {
			fbEvents <- ev
		}
	})

	subID := strings.Repeat("a", 32)
	promptID := strings.Repeat("b", 32)
	ev := agentws.EventEntry{
		Name: "feedback.submitted", AtMS: at,
		RoomID: "r1", MatchID: "m1", Round: intPtr(2), PlayerRef: "p1",
		Props: map[string]any{
			"form": "post_match", "version": float64(1),
			"submission_id": subID, "activity": "gather", "prompt_id": promptID,
			"answers": map[string]any{
				"fun": float64(4), "again": true, "mood": "great",
				"fair": float64(3.5), "comment": " nice comment ",
			},
		},
	}
	batch := agentws.BatchBody{BatchID: "b_fb_store_1", Seq: 1, Events: []agentws.EventEntry{ev}}
	if err := c.send("batch", batch); err != nil {
		t.Fatal(err)
	}
	var ack agentws.BatchAckBody
	c.expectType("batch_ack", &ack)
	if !ack.Accepted || len(ack.Rejects) != 0 || ack.Counts["events"] != 1 {
		t.Fatalf("ack = %+v", ack)
	}
	if got := queryInt(t, env, `SELECT count(*) FROM events WHERE game_id = ?`, testGame); got != 0 {
		t.Fatalf("events rows = %d, want 0", got)
	}

	db := env.st.ReadDB()
	var serverID, recordID, formID, source, runID, installID, playerRef, roomID, matchID, activity, release, platform, promptIDGot string
	var formVersion, hasComment int
	var round sql.NullInt64
	var occurredAt, receivedAt int64
	err := db.QueryRow(`
		SELECT server_id, record_id, form_id, form_version, source,
		       run_id, install_id, player_ref, room_id, match_id, round,
		       activity, release, platform, prompt_id, has_comment,
		       occurred_at, received_at
		FROM feedback_responses WHERE game_id = ?`, testGame).
		Scan(&serverID, &recordID, &formID, &formVersion, &source,
			&runID, &installID, &playerRef, &roomID, &matchID, &round,
			&activity, &release, &platform, &promptIDGot, &hasComment,
			&occurredAt, &receivedAt)
	if err != nil {
		t.Fatal(err)
	}
	if serverID != "prod" || recordID != "srv:"+subID || formID != "post_match" || formVersion != 1 ||
		source != "server" || runID != "i_fb_store" || installID != "" || playerRef != "p1" ||
		roomID != "r1" || matchID != "m1" || !round.Valid || round.Int64 != 2 ||
		activity != "gather" || release != "0.1.0" || platform != "" || promptIDGot != promptID ||
		hasComment != 1 || occurredAt != at || receivedAt != now {
		t.Fatalf("stored response = server=%q record=%q form=%q v=%d source=%q run=%q install=%q player=%q room=%q match=%q round=%+v activity=%q release=%q platform=%q prompt=%q comment=%d at=%d received=%d",
			serverID, recordID, formID, formVersion, source, runID, installID, playerRef,
			roomID, matchID, round, activity, release, platform, promptIDGot, hasComment, occurredAt, receivedAt)
	}
	answerNum := func(key string) float64 {
		t.Helper()
		var num sql.NullFloat64
		if err := db.QueryRow(`
			SELECT a.num FROM feedback_answers a
			JOIN feedback_responses r ON r.id = a.response_id
			WHERE r.game_id = ? AND a.question_key = ?`, testGame, key).Scan(&num); err != nil {
			t.Fatalf("answer num %s: %v", key, err)
		}
		if !num.Valid {
			t.Fatalf("answer %s has no num", key)
		}
		return num.Float64
	}
	answerText := func(key string) string {
		t.Helper()
		var text sql.NullString
		if err := db.QueryRow(`
			SELECT a.text FROM feedback_answers a
			JOIN feedback_responses r ON r.id = a.response_id
			WHERE r.game_id = ? AND a.question_key = ?`, testGame, key).Scan(&text); err != nil {
			t.Fatalf("answer text %s: %v", key, err)
		}
		if !text.Valid {
			t.Fatalf("answer %s has no text", key)
		}
		return text.String
	}
	if got := answerNum("fun"); got != 4 {
		t.Fatalf("fun = %v, want 4", got)
	}
	if got := answerNum("again"); got != 1 {
		t.Fatalf("again = %v, want 1", got)
	}
	if got := answerNum("fair"); got != 3.5 {
		t.Fatalf("fair = %v, want 3.5", got)
	}
	if got := answerText("mood"); got != "great" {
		t.Fatalf("mood = %q, want great", got)
	}
	if got := answerText("comment"); got != "nice comment" {
		t.Fatalf("comment = %q, want trimmed comment", got)
	}
	if got := queryInt(t, env, `SELECT count(*) FROM feedback_answers`); got != 5 {
		t.Fatalf("answers rows = %d, want 5", got)
	}

	select {
	case hubEv := <-fbEvents:
		if hubEv.GameID != testGame || hubEv.ServerID != "prod" || hubEv.Data != nil {
			t.Fatalf("feedback hub event = %+v", hubEv)
		}
	case <-time.After(time.Second):
		t.Fatal("no feedback hub event")
	}

	// Replaying the same batch returns the stored ack and adds nothing.
	if err := c.send("batch", batch); err != nil {
		t.Fatal(err)
	}
	var ack2 agentws.BatchAckBody
	c.expectType("batch_ack", &ack2)
	if !ack2.Accepted || ack2.Counts["events"] != 1 || len(ack2.Rejects) != 0 {
		t.Fatalf("replay ack = %+v", ack2)
	}

	// The same submission_id in a new batch adds nothing.
	batch2 := batch
	batch2.BatchID = "b_fb_store_2"
	if err := c.send("batch", batch2); err != nil {
		t.Fatal(err)
	}
	var ack3 agentws.BatchAckBody
	c.expectType("batch_ack", &ack3)
	if !ack3.Accepted || len(ack3.Rejects) != 0 || ack3.Counts["events"] != 0 {
		t.Fatalf("duplicate submission ack = %+v", ack3)
	}
	if got := queryInt(t, env, `SELECT count(*) FROM feedback_responses`); got != 1 {
		t.Fatalf("responses rows = %d, want 1", got)
	}
	if got := queryInt(t, env, `SELECT count(*) FROM feedback_answers`); got != 5 {
		t.Fatalf("answers rows after replay = %d, want 5", got)
	}
	select {
	case hubEv := <-fbEvents:
		t.Fatalf("unexpected feedback hub event on replay: %+v", hubEv)
	default:
	}
}

func TestFeedbackAnonymousScrubsResponsesAndPrompts(t *testing.T) {
	now := int64(1766966400000) + 1234567
	at := now - 5000
	floored := int64(1766966400000)
	env := newTestEnv(t, now)
	if _, err := env.st.ReadDB().Exec(`
		INSERT INTO rounds (game_id, server_id, match_id, round, activity, started_at)
		VALUES (?, ?, ?, ?, ?, ?)`,
		testGame, "prod", "m9", 3, "gather", now-10000); err != nil {
		t.Fatalf("insert round: %v", err)
	}
	c := newFeedbackClient(t, env, feedbackManifestWith(t, feedbackFormMap(true)), nil, "i_fb_anon")

	subID := strings.Repeat("c", 32)
	shownSubID := strings.Repeat("d", 32)
	promptID := strings.Repeat("e", 32)
	shownPromptID := strings.Repeat("f", 32)
	submitted := agentws.EventEntry{
		Name: "feedback.submitted", AtMS: at,
		RoomID: "r9", MatchID: "m9", Round: intPtr(3), PlayerRef: "p9",
		Props: map[string]any{
			"form": "post_match", "version": float64(1),
			"submission_id": subID, "prompt_id": promptID,
			"answers": map[string]any{"fun": float64(5), "comment": "secret text"},
		},
	}
	shown := agentws.EventEntry{
		Name: "feedback.shown", AtMS: at,
		RoomID: "r9", MatchID: "m9", Round: intPtr(3), PlayerRef: "p9",
		Props: map[string]any{
			"form": "post_match", "version": float64(1),
			"submission_id": shownSubID, "prompt_id": shownPromptID,
		},
	}
	batch := agentws.BatchBody{BatchID: "b_anon_1", Seq: 1, Events: []agentws.EventEntry{submitted, shown}}
	if err := c.send("batch", batch); err != nil {
		t.Fatal(err)
	}
	var ack agentws.BatchAckBody
	c.expectType("batch_ack", &ack)
	if !ack.Accepted || len(ack.Rejects) != 0 || ack.Counts["events"] != 2 {
		t.Fatalf("ack = %+v", ack)
	}

	db := env.st.ReadDB()
	var serverID, recordID, formID, source, runID, installID, playerRef, roomID, matchID, activity, release, platform, promptIDGot string
	var round sql.NullInt64
	var occurredAt, receivedAt int64
	err := db.QueryRow(`
		SELECT server_id, record_id, form_id, source,
		       run_id, install_id, player_ref, room_id, match_id, round,
		       activity, release, platform, prompt_id, occurred_at, received_at
		FROM feedback_responses WHERE game_id = ?`, testGame).
		Scan(&serverID, &recordID, &formID, &source,
			&runID, &installID, &playerRef, &roomID, &matchID, &round,
			&activity, &release, &platform, &promptIDGot, &occurredAt, &receivedAt)
	if err != nil {
		t.Fatal(err)
	}
	if serverID != "prod" || recordID != "srv:"+subID || formID != "post_match" || source != "server" ||
		runID != "" || installID != "" || playerRef != "" || roomID != "" || matchID != "" || round.Valid ||
		activity != "gather" || release != "0.1.0" || platform != "" || promptIDGot != promptID ||
		occurredAt != floored || receivedAt != floored {
		t.Fatalf("anonymous response = server=%q record=%q form=%q source=%q run=%q install=%q player=%q room=%q match=%q round=%+v activity=%q release=%q platform=%q prompt=%q at=%d received=%d",
			serverID, recordID, formID, source, runID, installID, playerRef, roomID, matchID,
			round, activity, release, platform, promptIDGot, occurredAt, receivedAt)
	}
	joined := strings.Join([]string{serverID, recordID, formID, source, runID, installID, playerRef, roomID, matchID, activity, release, platform, promptIDGot}, "\x00")
	if strings.Contains(joined, batch.BatchID) {
		t.Fatalf("anonymous response contains batch id %q: %q", batch.BatchID, joined)
	}

	var pServerID, pRecordID, pFormID, pSource, pRunID, pInstallID, pPlayerRef, pRoomID, pMatchID, pActivity, pRelease, pPlatform, pPromptID string
	var pRound sql.NullInt64
	var pOccurredAt, pReceivedAt int64
	err = db.QueryRow(`
		SELECT server_id, record_id, form_id, source,
		       run_id, install_id, player_ref, room_id, match_id, round,
		       activity, release, platform, prompt_id, occurred_at, received_at
		FROM feedback_prompts WHERE game_id = ?`, testGame).
		Scan(&pServerID, &pRecordID, &pFormID, &pSource,
			&pRunID, &pInstallID, &pPlayerRef, &pRoomID, &pMatchID, &pRound,
			&pActivity, &pRelease, &pPlatform, &pPromptID, &pOccurredAt, &pReceivedAt)
	if err != nil {
		t.Fatal(err)
	}
	if pServerID != "prod" || pRecordID != "srv:"+shownSubID || pFormID != "post_match" || pSource != "server" ||
		pRunID != "" || pInstallID != "" || pPlayerRef != "" || pRoomID != "" || pMatchID != "" || pRound.Valid ||
		pActivity != "gather" || pRelease != "0.1.0" || pPlatform != "" || pPromptID != shownPromptID ||
		pOccurredAt != floored || pReceivedAt != floored {
		t.Fatalf("anonymous prompt = server=%q record=%q form=%q source=%q run=%q install=%q player=%q room=%q match=%q round=%+v activity=%q release=%q platform=%q prompt=%q at=%d received=%d",
			pServerID, pRecordID, pFormID, pSource, pRunID, pInstallID, pPlayerRef, pRoomID, pMatchID,
			pRound, pActivity, pRelease, pPlatform, pPromptID, pOccurredAt, pReceivedAt)
	}
	pJoined := strings.Join([]string{pServerID, pRecordID, pFormID, pSource, pRunID, pInstallID, pPlayerRef, pRoomID, pMatchID, pActivity, pRelease, pPlatform, pPromptID}, "\x00")
	if strings.Contains(pJoined, batch.BatchID) {
		t.Fatalf("anonymous prompt contains batch id %q: %q", batch.BatchID, pJoined)
	}
}

func TestFeedbackCapabilityNotDeclaredOrNotNegotiated(t *testing.T) {
	now := int64(1766966400000)
	validEvent := func(at int64, subID string) agentws.EventEntry {
		return agentws.EventEntry{
			Name: "feedback.submitted", AtMS: at,
			Props: map[string]any{
				"form": "post_match", "version": float64(1),
				"submission_id": subID,
				"answers":       map[string]any{"fun": float64(4)},
			},
		}
	}

	t.Run("capability not declared", func(t *testing.T) {
		env := newTestEnv(t, now)
		m := manifestMap(t, testGame, func(m map[string]any) {
			delete(m, "feedback")
			caps, _ := m["capabilities"].([]any)
			kept := make([]any, 0, len(caps))
			for _, c := range caps {
				if c != "feedback" {
					kept = append(kept, c)
				}
			}
			m["capabilities"] = kept
		})
		c := newFeedbackClient(t, env, m, nil, "i_fb_nodecl")
		batch := agentws.BatchBody{
			BatchID: "b_nodecl_1", Seq: 1,
			Events: []agentws.EventEntry{validEvent(now-1000, strings.Repeat("1", 32))},
		}
		if err := c.send("batch", batch); err != nil {
			t.Fatal(err)
		}
		var ack agentws.BatchAckBody
		c.expectType("batch_ack", &ack)
		if !ack.Accepted || len(ack.Rejects) != 1 || ack.Rejects[0].Code != "undeclared_capability" {
			t.Fatalf("ack = %+v", ack)
		}
		if got := queryInt(t, env, `SELECT count(*) FROM feedback_responses`); got != 0 {
			t.Fatalf("responses rows = %d, want 0", got)
		}
	})

	t.Run("capability not negotiated", func(t *testing.T) {
		env := newTestEnv(t, now)
		caps := fullCaps()
		delete(caps, "feedback")
		c := newFeedbackClient(t, env, feedbackManifestWith(t, feedbackFormMap(false)), caps, "i_fb_noneg")
		batch := agentws.BatchBody{
			BatchID: "b_noneg_1", Seq: 1,
			Events: []agentws.EventEntry{validEvent(now-1000, strings.Repeat("2", 32))},
		}
		if err := c.send("batch", batch); err != nil {
			t.Fatal(err)
		}
		var ack agentws.BatchAckBody
		c.expectType("batch_ack", &ack)
		if !ack.Accepted || len(ack.Rejects) != 0 || ack.Counts["events"] != 0 {
			t.Fatalf("ack = %+v", ack)
		}
		if got := queryInt(t, env, `SELECT count(*) FROM feedback_responses`); got != 0 {
			t.Fatalf("responses rows = %d, want 0", got)
		}
	})
}

func TestFeedbackIdAndValidationRejects(t *testing.T) {
	now := int64(1766966400000)
	env := newTestEnv(t, now)
	c := newFeedbackClient(t, env, feedbackManifestWith(t, feedbackFormMap(false)), nil, "i_fb_reject")

	baseProps := func() map[string]any {
		return map[string]any{
			"form": "post_match", "version": float64(1),
			"submission_id": strings.Repeat("3", 32),
			"answers":       map[string]any{"fun": float64(4)},
		}
	}
	validPrompt := strings.Repeat("4", 32)
	cases := []struct {
		name   string
		event  string
		mutate func(map[string]any)
		code   string
	}{
		{
			name: "missing submission_id", event: "feedback.submitted",
			mutate: func(p map[string]any) { delete(p, "submission_id") },
			code:   "bad_submission_id",
		},
		{
			name: "short submission_id", event: "feedback.submitted",
			mutate: func(p map[string]any) { p["submission_id"] = "abc" },
			code:   "bad_submission_id",
		},
		{
			name: "uppercase submission_id", event: "feedback.submitted",
			mutate: func(p map[string]any) { p["submission_id"] = strings.Repeat("A", 32) },
			code:   "bad_submission_id",
		},
		{
			name: "bad prompt_id", event: "feedback.submitted",
			mutate: func(p map[string]any) { p["prompt_id"] = "nope" },
			code:   "bad_prompt_id",
		},
		{
			name: "shown missing prompt_id", event: "feedback.shown",
			mutate: func(p map[string]any) { delete(p, "answers") },
			code:   "bad_prompt_id",
		},
		{
			name: "shown bad prompt_id", event: "feedback.shown",
			mutate: func(p map[string]any) { delete(p, "answers"); p["prompt_id"] = "xyz" },
			code:   "bad_prompt_id",
		},
		{
			name: "shown answers", event: "feedback.shown",
			mutate: func(p map[string]any) { p["prompt_id"] = validPrompt },
			code:   "undeclared_prop",
		},
		{
			name: "unknown prop", event: "feedback.submitted",
			mutate: func(p map[string]any) { p["extra"] = "x" },
			code:   "undeclared_prop",
		},
		{
			name: "undeclared form", event: "feedback.submitted",
			mutate: func(p map[string]any) { p["form"] = "missing_form" },
			code:   "undeclared_form",
		},
		{
			name: "undeclared question", event: "feedback.submitted",
			mutate: func(p map[string]any) {
				p["answers"] = map[string]any{"nope": float64(1)}
			},
			code: "undeclared_question",
		},
		{
			name: "bad type", event: "feedback.submitted",
			mutate: func(p map[string]any) {
				p["answers"] = map[string]any{"fun": "four"}
			},
			code: "bad_type",
		},
	}
	for i, tc := range cases {
		props := baseProps()
		tc.mutate(props)
		batch := agentws.BatchBody{
			BatchID: "b_reject_" + itoa(i), Seq: int64(i + 1),
			Events: []agentws.EventEntry{{
				Name: tc.event, AtMS: now - 1000, Props: props,
			}},
		}
		if err := c.send("batch", batch); err != nil {
			t.Fatal(err)
		}
		var ack agentws.BatchAckBody
		c.expectType("batch_ack", &ack)
		if len(ack.Rejects) != 1 || ack.Rejects[0].Code != tc.code {
			t.Fatalf("%s: ack rejects = %+v, want %s", tc.name, ack.Rejects, tc.code)
		}
		if ack.Counts["events"] != 0 {
			t.Fatalf("%s: counts = %v, want events 0", tc.name, ack.Counts)
		}
	}
	if got := queryInt(t, env, `SELECT count(*) FROM feedback_responses`); got != 0 {
		t.Fatalf("responses rows = %d, want 0", got)
	}
	if got := queryInt(t, env, `SELECT count(*) FROM feedback_prompts`); got != 0 {
		t.Fatalf("prompts rows = %d, want 0", got)
	}
}

func TestFeedbackDeletedSubmissionDoesNotReturn(t *testing.T) {
	now := int64(1766966400000)
	env := newTestEnv(t, now)
	c := newFeedbackClient(t, env, feedbackManifestWith(t, feedbackFormMap(false)), nil, "i_fb_delete")
	subID := strings.Repeat("5", 32)
	ev := agentws.EventEntry{
		Name: "feedback.submitted", AtMS: now - 1000,
		Props: map[string]any{
			"form": "post_match", "version": float64(1),
			"submission_id": subID,
			"answers":       map[string]any{"fun": float64(4), "comment": "hello"},
		},
	}
	batch := agentws.BatchBody{BatchID: "b_del_1", Seq: 1, Events: []agentws.EventEntry{ev}}
	if err := c.send("batch", batch); err != nil {
		t.Fatal(err)
	}
	var ack agentws.BatchAckBody
	c.expectType("batch_ack", &ack)
	if ack.Counts["events"] != 1 {
		t.Fatalf("ack = %+v", ack)
	}
	var id int64
	if err := env.st.ReadDB().QueryRow(`SELECT id FROM feedback_responses WHERE game_id = ?`, testGame).Scan(&id); err != nil {
		t.Fatal(err)
	}
	err := env.st.DeleteFeedbackResponse(context.Background(), testGame, id, now, store.AuditEntry{
		At: now, Actor: "mod", Role: "moderator", Action: "feedback.delete",
		GameID: testGame, Target: "1", Params: "{}", Result: "ok",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := queryInt(t, env, `SELECT count(*) FROM feedback_responses`); got != 0 {
		t.Fatalf("responses after delete = %d, want 0", got)
	}
	if got := queryInt(t, env, `SELECT count(*) FROM feedback_answers`); got != 0 {
		t.Fatalf("answers after delete = %d, want 0", got)
	}

	// The same batch id returns its stored ack; a new batch with the same
	// submission_id is stopped by the tombstone.
	if err := c.send("batch", batch); err != nil {
		t.Fatal(err)
	}
	var ack2 agentws.BatchAckBody
	c.expectType("batch_ack", &ack2)
	// A batch that was never acknowledged (no stored ack) can be sent again
	// after the delete; the tombstone still keeps the response out.
	if err := env.st.WithTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`DELETE FROM batches WHERE game_id = ? AND batch_id = ?`, testGame, batch.BatchID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := c.send("batch", batch); err != nil {
		t.Fatal(err)
	}
	var ackUnacked agentws.BatchAckBody
	c.expectType("batch_ack", &ackUnacked)
	if !ackUnacked.Accepted || len(ackUnacked.Rejects) != 0 || ackUnacked.Counts["events"] != 0 {
		t.Fatalf("unacked retry after delete ack = %+v", ackUnacked)
	}
	batch2 := batch
	batch2.BatchID = "b_del_2"
	if err := c.send("batch", batch2); err != nil {
		t.Fatal(err)
	}
	var ack3 agentws.BatchAckBody
	c.expectType("batch_ack", &ack3)
	if !ack3.Accepted || len(ack3.Rejects) != 0 || ack3.Counts["events"] != 0 {
		t.Fatalf("retry after delete ack = %+v", ack3)
	}
	if got := queryInt(t, env, `SELECT count(*) FROM feedback_responses`); got != 0 {
		t.Fatalf("responses after retry = %d, want 0", got)
	}
	if got := queryInt(t, env, `SELECT count(*) FROM feedback_answers`); got != 0 {
		t.Fatalf("answers after retry = %d, want 0", got)
	}
}

func TestFeedbackStoreFailureSendsNoAck(t *testing.T) {
	now := int64(1766966400000)
	ev := func(withActivity bool) agentws.EventEntry {
		props := map[string]any{
			"form": "post_match", "version": float64(1),
			"submission_id": strings.Repeat("6", 32),
			"answers":       map[string]any{"fun": float64(4)},
		}
		e := agentws.EventEntry{
			Name: "feedback.submitted", AtMS: now - 1000,
			MatchID: "m_fail", Round: intPtr(1), Props: props,
		}
		if withActivity {
			props["activity"] = "gather"
		}
		return e
	}

	t.Run("insert failure", func(t *testing.T) {
		env := newTestEnv(t, now)
		c := newFeedbackClient(t, env, feedbackManifestWith(t, feedbackFormMap(false)), nil, "i_fb_fail_ins")
		if _, err := env.st.ReadDB().Exec(`DROP TABLE feedback_answers`); err != nil {
			t.Fatal(err)
		}
		batchID := "b_fail_insert"
		batch := agentws.BatchBody{BatchID: batchID, Seq: 1, Events: []agentws.EventEntry{ev(true)}}
		if err := c.send("batch", batch); err != nil {
			t.Fatal(err)
		}
		envMsg := c.mustRead()
		if envMsg.Type != "error" {
			t.Fatalf("message type = %q, want error (body=%s)", envMsg.Type, envMsg.Body)
		}
		var eb agentws.ErrorBody
		if err := json.Unmarshal(envMsg.Body, &eb); err != nil {
			t.Fatal(err)
		}
		if eb.Code != "store_error" {
			t.Fatalf("error = %+v, want store_error", eb)
		}
		if got := queryInt(t, env, `SELECT count(*) FROM batches WHERE game_id = ? AND batch_id = ?`, testGame, batchID); got != 0 {
			t.Fatalf("batches rows = %d, want 0 (no ack stored)", got)
		}
	})

	t.Run("activity lookup failure", func(t *testing.T) {
		env := newTestEnv(t, now)
		c := newFeedbackClient(t, env, feedbackManifestWith(t, feedbackFormMap(false)), nil, "i_fb_fail_lookup")
		if _, err := env.st.ReadDB().Exec(`DROP TABLE rounds`); err != nil {
			t.Fatal(err)
		}
		batchID := "b_fail_lookup"
		batch := agentws.BatchBody{BatchID: batchID, Seq: 1, Events: []agentws.EventEntry{ev(false)}}
		if err := c.send("batch", batch); err != nil {
			t.Fatal(err)
		}
		envMsg := c.mustRead()
		if envMsg.Type != "error" {
			t.Fatalf("message type = %q, want error (body=%s)", envMsg.Type, envMsg.Body)
		}
		var eb agentws.ErrorBody
		if err := json.Unmarshal(envMsg.Body, &eb); err != nil {
			t.Fatal(err)
		}
		if eb.Code != "store_error" {
			t.Fatalf("error = %+v, want store_error", eb)
		}
		if got := queryInt(t, env, `SELECT count(*) FROM batches WHERE game_id = ? AND batch_id = ?`, testGame, batchID); got != 0 {
			t.Fatalf("batches rows = %d, want 0 (no ack stored)", got)
		}
	})
}

func TestFeedbackMixedBatchCountsSum(t *testing.T) {
	now := int64(1766966400000)
	env := newTestEnv(t, now)
	c := newFeedbackClient(t, env, feedbackManifestWith(t, feedbackFormMap(false)), nil, "i_fb_mixed")
	events := []agentws.EventEntry{
		{Name: "player.joined", AtMS: now - 1000, PlayerRef: "p1"},
		{
			Name: "feedback.submitted", AtMS: now - 1000,
			Props: map[string]any{
				"form": "post_match", "version": float64(1),
				"submission_id": strings.Repeat("7", 32),
				"answers":       map[string]any{"fun": float64(4)},
			},
		},
		{
			Name: "feedback.shown", AtMS: now - 1000,
			Props: map[string]any{
				"form": "post_match", "version": float64(1),
				"submission_id": strings.Repeat("8", 32),
				"prompt_id":     strings.Repeat("9", 32),
			},
		},
	}
	batch := agentws.BatchBody{BatchID: "b_mixed_1", Seq: 1, Events: events}
	if err := c.send("batch", batch); err != nil {
		t.Fatal(err)
	}
	var ack agentws.BatchAckBody
	c.expectType("batch_ack", &ack)
	if !ack.Accepted || len(ack.Rejects) != 0 || ack.Counts["events"] != 3 {
		t.Fatalf("ack = %+v, want events 3", ack)
	}
	if got := queryInt(t, env, `SELECT count(*) FROM events WHERE game_id = ?`, testGame); got != 1 {
		t.Fatalf("events rows = %d, want 1", got)
	}
	if got := queryInt(t, env, `SELECT count(*) FROM feedback_responses`); got != 1 {
		t.Fatalf("responses rows = %d, want 1", got)
	}
	if got := queryInt(t, env, `SELECT count(*) FROM feedback_prompts`); got != 1 {
		t.Fatalf("prompts rows = %d, want 1", got)
	}
}

func waitFor(t *testing.T, timeout time.Duration, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}
