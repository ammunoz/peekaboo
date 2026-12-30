package agentws_test

import (
	"bytes"
	"context"
	"crypto/rand"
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
		caps, _ := m["capabilities"].([]any)
		m["capabilities"] = append(caps, "feedback")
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
