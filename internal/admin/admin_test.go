package admin_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ammunoz/peekaboo/internal/admin"
	"github.com/ammunoz/peekaboo/internal/config"
	"github.com/ammunoz/peekaboo/internal/hub"
	"github.com/ammunoz/peekaboo/internal/manifest"
	"github.com/ammunoz/peekaboo/internal/store"
	"github.com/ammunoz/peekaboo/web"
)

const (
	tsHost  = "vps.example.ts.net:8443"
	gameA   = "minimal-game"
	gameB   = "plain-game"
	serverA = "prod"
)

type harness struct {
	t      *testing.T
	st     *store.Store
	hub    *hub.Hub
	srv    *admin.Server
	ts     *httptest.Server
	now    time.Time
	grants config.Grants
	dev    bool
}

func openStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "peekaboo.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func readExample(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "examples", "minimal-game", "peekaboo.json"))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func putManifest(t *testing.T, st *store.Store, data []byte) string {
	t.Helper()
	m, err := manifest.Parse(data)
	if err != nil {
		t.Fatalf("manifest.Parse: %v", err)
	}
	canon, err := manifest.Canonical(data)
	if err != nil {
		t.Fatal(err)
	}
	hash, err := manifest.Hash(data)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := st.PutManifest(ctx, m.GameID, hash, string(canon), 1000, "test"); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertGame(ctx, m.GameID, m.DisplayName, 1000); err != nil {
		t.Fatal(err)
	}
	if err := st.SetCurrentManifest(ctx, m.GameID, hash); err != nil {
		t.Fatal(err)
	}
	return hash
}

// seed creates two games: minimal-game with the example manifest and
// plain-game with a capability-less manifest.
func seed(t *testing.T) (*store.Store, *hub.Hub, string) {
	t.Helper()
	st := openStore(t)
	ctx := context.Background()
	hash := putManifest(t, st, readExample(t))
	plain := []byte(`{"manifest_version":1,"game_id":"plain-game","display_name":"Plain Game"}`)
	putManifest(t, st, plain)
	if err := st.CreateServer(ctx, &store.Server{
		GameID: gameA, ServerID: serverA, Kind: "dedicated", CreatedAt: 1000,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateServer(ctx, &store.Server{
		GameID: gameB, ServerID: "client", Kind: "client", CreatedAt: 1000,
	}); err != nil {
		t.Fatal(err)
	}
	h := hub.New(hub.WithStore(st))
	return st, h, hash
}

func newHarness(t *testing.T, grants config.Grants, dev bool, st *store.Store, h *hub.Hub) *harness {
	t.Helper()
	return newHarnessProto(t, grants, dev, st, h, "")
}

func newHarnessProto(t *testing.T, grants config.Grants, dev bool, st *store.Store, h *hub.Hub, protocol string) *harness {
	t.Helper()
	return newHarnessDevLogin(t, grants, dev, "", st, h, protocol)
}

func newHarnessDevLogin(t *testing.T, grants config.Grants, dev bool, devLogin string, st *store.Store, h *hub.Hub, protocol string) *harness {
	t.Helper()
	if st == nil {
		st, h, _ = seed(t)
	}
	srv := admin.New(admin.Config{
		Store:             st,
		Hub:               h,
		TailscaleHost:     tsHost,
		TailscaleProtocol: protocol,
		Dev:               dev,
		DevLogin:          devLogin,
		Grants:            grants,
		UI:                web.FS(),
		Heartbeat:         30 * time.Millisecond,
	})
	t.Cleanup(srv.Close)
	hs := &harness{t: t, st: st, hub: h, srv: srv, now: time.Now(), grants: grants, dev: dev}
	hs.ts = httptest.NewServer(srv)
	t.Cleanup(hs.ts.Close)
	return hs
}

type reqOpts struct {
	login   string
	remote  string
	host    string
	funnel  bool
	headers map[string]string
	body    string
}

func (h *harness) request(method, path string, o reqOpts) *httptest.ResponseRecorder {
	h.t.Helper()
	var body io.Reader
	if o.body != "" {
		body = strings.NewReader(o.body)
	}
	req := httptest.NewRequest(method, path, body)
	if o.login != "" {
		req.Header.Set(admin.HeaderLogin, o.login)
	}
	if o.funnel {
		req.Header.Set(admin.HeaderFunnel, "true")
	}
	req.RemoteAddr = "127.0.0.1:34567"
	if o.remote != "" {
		req.RemoteAddr = o.remote
	}
	if h.dev {
		req.Host = "127.0.0.1:8787"
	} else {
		req.Host = tsHost
	}
	if o.host != "" {
		req.Host = o.host
	}
	for k, v := range o.headers {
		req.Header.Set(k, v)
	}
	if o.body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	h.srv.ServeHTTP(rec, req)
	return rec
}

func decodeJSON(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode response %q: %v", rec.Body.String(), err)
	}
	return out
}

func responseCookie(rec *httptest.ResponseRecorder, name string) *http.Cookie {
	for _, c := range rec.Result().Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func (h *harness) csrf(login string) string {
	h.t.Helper()
	rec := h.request("GET", "/api/v1/me", reqOpts{login: login})
	if rec.Code != 200 {
		h.t.Fatalf("GET /me for %s = %d %s", login, rec.Code, rec.Body.String())
	}
	m := decodeJSON(h.t, rec)
	return m["csrf"].(string)
}

func TestAuth(t *testing.T) {
	st, h, _ := seed(t)
	hs := newHarness(t, config.Grants{{Login: "alice", Game: gameA, Role: config.RoleViewer}}, false, st, h)

	cases := []struct {
		name string
		opts reqOpts
		want int
	}{
		{"missing header", reqOpts{}, 401},
		{"non-loopback", reqOpts{login: "alice", remote: "10.0.0.9:1234"}, 403},
		{"funnel header", reqOpts{login: "alice", funnel: true}, 403},
		{"wrong host", reqOpts{login: "alice", host: "evil.example:8443"}, 403},
		{"correct", reqOpts{login: "alice"}, 200},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := hs.request("GET", "/api/v1/me", tc.opts)
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d (%s)", rec.Code, tc.want, rec.Body.String())
			}
			if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
				t.Fatalf("Content-Type = %q, want JSON", ct)
			}
		})
	}

	// Healthz is reachable without headers.
	rec := hs.request("GET", "/healthz", reqOpts{})
	if rec.Code != 200 {
		t.Fatalf("healthz = %d", rec.Code)
	}

	// Denied auth attempts are audited.
	rows, err := st.ListAuditRows(context.Background(), store.AuditFilter{All: true, Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) == 0 || rows[0].Result != "denied" {
		t.Fatalf("expected denied audit rows, got %+v", rows)
	}
}

func TestDevModeAuth(t *testing.T) {
	st, h, _ := seed(t)
	hs := newHarness(t, config.Grants{{Login: "dev", Game: "*", Role: config.RoleOwner}}, true, st, h)

	rec := hs.request("GET", "/api/v1/me", reqOpts{login: "dev"})
	if rec.Code != 200 {
		t.Fatalf("dev /me = %d %s", rec.Code, rec.Body.String())
	}
	m := decodeJSON(t, rec)
	if m["login"] != "dev" || len(m["grants"].([]any)) != 1 {
		t.Fatalf("unexpected /me: %v", m)
	}
	// dev still refuses non-loopback peers and non-loopback Host.
	if rec := hs.request("GET", "/api/v1/me", reqOpts{login: "dev", remote: "192.168.1.5:9"}); rec.Code != 403 {
		t.Fatalf("dev non-loopback = %d, want 403", rec.Code)
	}
	if rec := hs.request("GET", "/api/v1/me", reqOpts{login: "dev", host: "evil.example:8787"}); rec.Code != 403 {
		t.Fatalf("dev bad host = %d, want 403", rec.Code)
	}
	// Dev allows mutations with Origin matching the request Host.
	csrf := hs.csrf("dev")
	body := `{"status":"resolved"}`
	rec = hs.request("POST", "/api/v1/games/"+gameA+"/errors/whatever/status", reqOpts{
		login: "dev", body: body,
		headers: map[string]string{"Origin": "http://127.0.0.1:8787", admin.HeaderCSRF: csrf},
	})
	if rec.Code != 404 { // CSRF passed; group does not exist
		t.Fatalf("dev POST status = %d %s, want 404 after CSRF", rec.Code, rec.Body.String())
	}
}

func TestDevLoginFallback(t *testing.T) {
	st, h, _ := seed(t)
	grants := config.Grants{{Login: "alice", Game: gameA, Role: config.RoleViewer}}

	// Without the flag a header-less request is still 401, even in dev mode.
	noFlag := newHarness(t, grants, true, st, h)
	if rec := noFlag.request("GET", "/api/v1/me", reqOpts{}); rec.Code != 401 {
		t.Fatalf("dev without dev-login = %d, want 401", rec.Code)
	}
	// The fallback is ignored outside dev mode.
	nonDev := newHarnessDevLogin(t, grants, false, "dev", st, h, "")
	if rec := nonDev.request("GET", "/api/v1/me", reqOpts{}); rec.Code != 401 {
		t.Fatalf("non-dev with dev-login = %d, want 401", rec.Code)
	}

	hs := newHarnessDevLogin(t, grants, true, "dev", st, h, "")
	rec := hs.request("GET", "/api/v1/me", reqOpts{})
	if rec.Code != 200 {
		t.Fatalf("header-less dev-login /me = %d %s, want 200", rec.Code, rec.Body.String())
	}
	m := decodeJSON(t, rec)
	if m["login"] != "dev" {
		t.Fatalf("fallback login = %v, want dev", m["login"])
	}
	if len(m["grants"].([]any)) != 0 {
		t.Fatalf("fallback granted roles by itself: %v", m["grants"])
	}

	// An explicit header wins over the fallback.
	rec = hs.request("GET", "/api/v1/me", reqOpts{login: "alice"})
	if rec.Code != 200 {
		t.Fatalf("explicit header /me = %d %s", rec.Code, rec.Body.String())
	}
	m = decodeJSON(t, rec)
	if m["login"] != "alice" || len(m["grants"].([]any)) != 1 {
		t.Fatalf("explicit header did not override fallback: %v", m)
	}

	// Peer, Funnel and Host checks still run before the fallback.
	for _, tc := range []struct {
		name string
		opts reqOpts
	}{
		{"non-loopback", reqOpts{remote: "10.0.0.9:1234"}},
		{"funnel header", reqOpts{funnel: true}},
		{"foreign host", reqOpts{host: "evil.example:8787"}},
	} {
		if rec := hs.request("GET", "/api/v1/me", tc.opts); rec.Code != 403 {
			t.Fatalf("%s with dev-login = %d, want 403", tc.name, rec.Code)
		}
	}

	// A mutation still requires Origin and CSRF.
	body := `{"status":"resolved"}`
	path := "/api/v1/games/" + gameA + "/errors/whatever/status"
	if rec := hs.request("POST", path, reqOpts{body: body}); rec.Code != 403 {
		t.Fatalf("mutation without Origin/CSRF = %d, want 403", rec.Code)
	}
	csrf := decodeJSON(t, hs.request("GET", "/api/v1/me", reqOpts{}))["csrf"].(string)
	if rec := hs.request("POST", path, reqOpts{body: body, headers: map[string]string{
		"Origin": "http://127.0.0.1:8787",
	}}); rec.Code != 403 {
		t.Fatalf("mutation without CSRF = %d, want 403", rec.Code)
	}
	if rec := hs.request("POST", path, reqOpts{body: body, headers: map[string]string{
		"Origin": "http://127.0.0.1:8787", admin.HeaderCSRF: csrf,
	}}); rec.Code != 404 {
		t.Fatalf("mutation with Origin and CSRF = %d %s, want 404 after CSRF", rec.Code, rec.Body.String())
	}
}

func seedError(t *testing.T, st *store.Store, gameID string, now int64) (string, string) {
	t.Helper()
	ctx := context.Background()
	groupID, err := st.UpsertErrorGroup(ctx, store.ErrorGroup{
		GameID: gameID, ServerID: serverA, Scope: "server",
		Fingerprint: "fp-1", Title: "boom", FirstSeen: now - 5000,
		LastSeen: now - 1000, Count: 2, Sample: `{"message":"boom"}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	for i, at := range []int64{now - 1000, now - 2*3600*1000} {
		if err := st.InsertErrorEvent(ctx, store.ErrorEvent{
			GroupID: groupID, GameID: gameID, ServerID: serverA, RunID: "i_1",
			At: at, ReceivedAt: at, Detail: fmt.Sprintf(`{"message":"boom %d","stack":["a","b"]}`, i),
		}); err != nil {
			t.Fatal(err)
		}
	}
	return groupID, "fp-1"
}

func TestTailscaleProtocolHTTP(t *testing.T) {
	st, h, _ := seed(t)
	now := time.Now().UnixMilli()
	groupID, _ := seedError(t, st, gameA, now)
	hs := newHarnessProto(t, config.Grants{{Login: "mod", Game: gameA, Role: config.RoleModerator}}, false, st, h, config.TailscaleProtocolHTTP)

	rec := hs.request("GET", "/api/v1/me", reqOpts{login: "mod"})
	if rec.Code != 200 {
		t.Fatalf("GET /me = %d %s", rec.Code, rec.Body.String())
	}
	cookie := responseCookie(rec, admin.CookieName)
	if cookie == nil {
		t.Fatal("GET /me did not set a session cookie")
	}
	if cookie.Secure {
		t.Fatal("http protocol set Secure on the session cookie")
	}
	csrf := decodeJSON(t, rec)["csrf"].(string)

	path := "/api/v1/games/" + gameA + "/errors/" + groupID + "/status"
	body := `{"status":"resolved"}`
	// The https origin is refused in HTTP mode.
	rec = hs.request("POST", path, reqOpts{login: "mod", body: body, headers: map[string]string{
		"Origin": "https://" + tsHost, admin.HeaderCSRF: csrf,
	}})
	if rec.Code != 403 {
		t.Fatalf("https origin in http mode = %d %s, want 403", rec.Code, rec.Body.String())
	}
	// The matching http origin is accepted.
	rec = hs.request("POST", path, reqOpts{login: "mod", body: body, headers: map[string]string{
		"Origin": "http://" + tsHost, admin.HeaderCSRF: csrf,
	}})
	if rec.Code != 200 {
		t.Fatalf("http origin in http mode = %d %s, want 200", rec.Code, rec.Body.String())
	}
}

func TestTailscaleProtocolHTTPSDefault(t *testing.T) {
	st, h, _ := seed(t)
	now := time.Now().UnixMilli()
	groupID, _ := seedError(t, st, gameA, now)
	hs := newHarness(t, config.Grants{{Login: "mod", Game: gameA, Role: config.RoleModerator}}, false, st, h)

	rec := hs.request("GET", "/api/v1/me", reqOpts{login: "mod"})
	if rec.Code != 200 {
		t.Fatalf("GET /me = %d %s", rec.Code, rec.Body.String())
	}
	cookie := responseCookie(rec, admin.CookieName)
	if cookie == nil {
		t.Fatal("GET /me did not set a session cookie")
	}
	if !cookie.Secure {
		t.Fatal("https protocol did not set Secure on the session cookie")
	}
	csrf := decodeJSON(t, rec)["csrf"].(string)

	path := "/api/v1/games/" + gameA + "/errors/" + groupID + "/status"
	body := `{"status":"resolved"}`
	// The http origin is refused in HTTPS mode.
	rec = hs.request("POST", path, reqOpts{login: "mod", body: body, headers: map[string]string{
		"Origin": "http://" + tsHost, admin.HeaderCSRF: csrf,
	}})
	if rec.Code != 403 {
		t.Fatalf("http origin in https mode = %d %s, want 403", rec.Code, rec.Body.String())
	}
	// The matching https origin is accepted.
	rec = hs.request("POST", path, reqOpts{login: "mod", body: body, headers: map[string]string{
		"Origin": "https://" + tsHost, admin.HeaderCSRF: csrf,
	}})
	if rec.Code != 200 {
		t.Fatalf("https origin in https mode = %d %s, want 200", rec.Code, rec.Body.String())
	}
}

func TestCSRFAndOriginOnPost(t *testing.T) {
	st, h, _ := seed(t)
	now := time.Now().UnixMilli()
	groupID, _ := seedError(t, st, gameA, now)
	hs := newHarness(t, config.Grants{{Login: "mod", Game: gameA, Role: config.RoleModerator}}, false, st, h)
	csrf := hs.csrf("mod")
	path := "/api/v1/games/" + gameA + "/errors/" + groupID + "/status"
	body := `{"status":"resolved"}`
	origin := "https://" + tsHost

	bad := []struct {
		name string
		hdr  map[string]string
	}{
		{"missing origin", map[string]string{admin.HeaderCSRF: csrf}},
		{"wrong origin", map[string]string{"Origin": "https://evil.example", admin.HeaderCSRF: csrf}},
		{"missing csrf", map[string]string{"Origin": origin}},
		{"wrong csrf", map[string]string{"Origin": origin, admin.HeaderCSRF: "nope"}},
	}
	for _, tc := range bad {
		t.Run(tc.name, func(t *testing.T) {
			rec := hs.request("POST", path, reqOpts{login: "mod", body: body, headers: tc.hdr})
			if rec.Code != 403 {
				t.Fatalf("status = %d, want 403 (%s)", rec.Code, rec.Body.String())
			}
		})
	}
	// Still open after rejected attempts.
	g, _ := st.GetErrorGroup(context.Background(), gameA, groupID)
	if g.Status != "open" {
		t.Fatalf("status changed to %q", g.Status)
	}
	rec := hs.request("POST", path, reqOpts{login: "mod", body: body, headers: map[string]string{
		"Origin": origin, admin.HeaderCSRF: csrf,
	}})
	if rec.Code != 200 {
		t.Fatalf("valid POST = %d %s", rec.Code, rec.Body.String())
	}
	g, _ = st.GetErrorGroup(context.Background(), gameA, groupID)
	if g.Status != "resolved" {
		t.Fatalf("status = %q, want resolved", g.Status)
	}
	// No GET mutations.
	rec = hs.request("GET", path, reqOpts{login: "mod"})
	if rec.Code != 405 {
		t.Fatalf("GET mutation route = %d, want 405", rec.Code)
	}
	if !strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("405 content type = %q", rec.Header().Get("Content-Type"))
	}
}

func TestRoleMatrix(t *testing.T) {
	st, h, _ := seed(t)
	now := time.Now().UnixMilli()
	groupA, _ := seedError(t, st, gameA, now)
	groupB, _ := seedError(t, st, gameB, now)
	grants := config.Grants{
		{Login: "viewer", Game: gameA, Role: config.RoleViewer},
		{Login: "modA", Game: gameA, Role: config.RoleModerator},
		{Login: "modB", Game: gameB, Role: config.RoleModerator},
		{Login: "opA", Game: gameA, Role: config.RoleOperator},
		{Login: "opPlain", Game: gameB, Role: config.RoleOperator},
		{Login: "owner", Game: "*", Role: config.RoleOwner},
		{Login: "nobody", Game: gameA, Role: config.RoleViewer}, // revoke below? keep as viewer
	}
	hs := newHarness(t, grants, false, st, h)
	origin := "https://" + tsHost

	// viewer can read but cannot mutate.
	if rec := hs.request("GET", "/api/v1/games/"+gameA+"/overview", reqOpts{login: "viewer"}); rec.Code != 200 {
		t.Fatalf("viewer overview = %d", rec.Code)
	}
	viewerCSRF := hs.csrf("viewer")
	rec := hs.request("POST", "/api/v1/games/"+gameA+"/errors/"+groupA+"/status", reqOpts{
		login: "viewer", body: `{"status":"ignored"}`,
		headers: map[string]string{"Origin": origin, admin.HeaderCSRF: viewerCSRF},
	})
	if rec.Code != 403 {
		t.Fatalf("viewer mutate = %d, want 403", rec.Code)
	}
	if g, _ := st.GetErrorGroup(context.Background(), gameA, groupA); g.Status != "open" {
		t.Fatalf("viewer mutated status: %q", g.Status)
	}

	// moderator cannot read audit (game audit requires operator).
	if rec := hs.request("GET", "/api/v1/audit?game_id="+gameA, reqOpts{login: "modA"}); rec.Code != 403 {
		t.Fatalf("moderator audit = %d, want 403", rec.Code)
	}
	if rec := hs.request("GET", "/api/v1/audit", reqOpts{login: "modA"}); rec.Code != 403 {
		t.Fatalf("moderator global audit = %d, want 403", rec.Code)
	}

	// game-A moderator cannot touch game-B: 404 (no existence leak).
	if rec := hs.request("GET", "/api/v1/games/"+gameB+"/overview", reqOpts{login: "modA"}); rec.Code != 404 {
		t.Fatalf("modA overview gameB = %d, want 404", rec.Code)
	}
	modCSRF := hs.csrf("modA")
	rec = hs.request("POST", "/api/v1/games/"+gameB+"/errors/"+groupB+"/status", reqOpts{
		login: "modA", body: `{"status":"ignored"}`,
		headers: map[string]string{"Origin": origin, admin.HeaderCSRF: modCSRF},
	})
	if rec.Code != 404 {
		t.Fatalf("modA mutate gameB = %d, want 404 (%s)", rec.Code, rec.Body.String())
	}
	if g, _ := st.GetErrorGroup(context.Background(), gameB, groupB); g.Status != "open" {
		t.Fatalf("modA mutated gameB status: %q", g.Status)
	}
	// modA can mutate game-A.
	rec = hs.request("POST", "/api/v1/games/"+gameA+"/errors/"+groupA+"/status", reqOpts{
		login: "modA", body: `{"status":"ignored"}`,
		headers: map[string]string{"Origin": origin, admin.HeaderCSRF: modCSRF},
	})
	if rec.Code != 200 {
		t.Fatalf("modA mutate gameA = %d %s", rec.Code, rec.Body.String())
	}

	// game-A operator can read game-A audit but not game-B or global.
	if rec := hs.request("GET", "/api/v1/audit?game_id="+gameA, reqOpts{login: "opA"}); rec.Code != 200 {
		t.Fatalf("opA audit gameA = %d %s", rec.Code, rec.Body.String())
	}
	if rec := hs.request("GET", "/api/v1/audit?game_id="+gameB, reqOpts{login: "opA"}); rec.Code != 404 {
		t.Fatalf("opA audit gameB = %d, want 404", rec.Code)
	}
	if rec := hs.request("GET", "/api/v1/audit", reqOpts{login: "opA"}); rec.Code != 403 {
		t.Fatalf("opA global audit = %d, want 403", rec.Code)
	}
	// Owner reads global audit and sees the denied attempts.
	rec = hs.request("GET", "/api/v1/audit?limit=200", reqOpts{login: "owner"})
	if rec.Code != 200 {
		t.Fatalf("owner audit = %d %s", rec.Code, rec.Body.String())
	}
	m := decodeJSON(t, rec)
	entries := m["entries"].([]any)
	foundDenied := false
	for _, e := range entries {
		em := e.(map[string]any)
		if em["result"] == "denied" && em["action"] == "error.status" {
			foundDenied = true
		}
	}
	if !foundDenied {
		t.Fatalf("expected denied error.status audit entry, got %v", entries)
	}

	// Unknown game -> 404; bad game id -> 404.
	if rec := hs.request("GET", "/api/v1/games/no-such-game/overview", reqOpts{login: "owner"}); rec.Code != 404 {
		t.Fatalf("unknown game = %d, want 404", rec.Code)
	}
	if rec := hs.request("GET", "/api/v1/games/BAD_ID/overview", reqOpts{login: "owner"}); rec.Code != 404 {
		t.Fatalf("invalid game id = %d, want 404", rec.Code)
	}
}

func TestNavHidingWithoutCapabilities(t *testing.T) {
	st, h, _ := seed(t)
	hs := newHarness(t, config.Grants{
		{Login: "viewer", Game: gameA, Role: config.RoleViewer},
		{Login: "viewer", Game: gameB, Role: config.RoleViewer},
		{Login: "plainop", Game: gameB, Role: config.RoleOperator},
		{Login: "owner", Game: "*", Role: config.RoleOwner},
	}, false, st, h)

	rec := hs.request("GET", "/api/v1/nav", reqOpts{login: "viewer"})
	if rec.Code != 200 {
		t.Fatalf("nav = %d %s", rec.Code, rec.Body.String())
	}
	m := decodeJSON(t, rec)
	games := m["games"].([]any)
	if len(games) != 2 {
		t.Fatalf("nav games = %d, want 2", len(games))
	}
	byID := map[string]map[string]any{}
	for _, g := range games {
		gm := g.(map[string]any)
		byID[gm["game_id"].(string)] = gm
	}
	plain := byID[gameB]
	if len(plain["capabilities"].([]any)) != 0 {
		t.Fatalf("plain capabilities = %v, want empty", plain["capabilities"])
	}
	screens := fmt.Sprint(plain["screens"])
	if screens != "[overview crashes explore audience alerts releases]" {
		t.Fatalf("plain viewer screens = %s", screens)
	}
	minimal := byID[gameA]
	if len(minimal["capabilities"].([]any)) == 0 {
		t.Fatalf("minimal-game capabilities missing")
	}
	minimalCaps := fmt.Sprint(minimal["capabilities"])
	if !strings.Contains(minimalCaps, "feedback") {
		t.Fatalf("minimal-game capabilities missing feedback: %s", minimalCaps)
	}
	minimalScreens := fmt.Sprint(minimal["screens"])
	if !strings.Contains(minimalScreens, "overview") || !strings.Contains(minimalScreens, "feedback") || strings.Contains(minimalScreens, "audit") {
		t.Fatalf("minimal viewer screens = %s", minimalScreens)
	}

	// Operator on plain-game sees audit even without optional capabilities.
	rec = hs.request("GET", "/api/v1/nav", reqOpts{login: "plainop"})
	m = decodeJSON(t, rec)
	for _, g := range m["games"].([]any) {
		gm := g.(map[string]any)
		if strings.Contains(fmt.Sprint(gm["screens"]), "audit") == false {
			t.Fatalf("operator screens = %v, want audit", gm["screens"])
		}
	}
	// Owner sees all games with audit.
	rec = hs.request("GET", "/api/v1/nav", reqOpts{login: "owner"})
	if rec.Code != 200 {
		t.Fatalf("owner nav = %d", rec.Code)
	}
	m = decodeJSON(t, rec)
	if len(m["games"].([]any)) != 2 {
		t.Fatalf("owner nav games = %d", len(m["games"].([]any)))
	}
}

func TestOverviewTimeseriesServersAndErrors(t *testing.T) {
	st, h, hash := seed(t)
	ctx := context.Background()
	now := time.Now().UnixMilli()

	// Live hub state: connected, declared, ok health, gauges, build.
	h.Connect(gameA, serverA, "i_1", "dedicated")
	h.SetBuild(gameA, serverA, hub.BuildInfo{AppVersion: "1.2.3", BuildID: "b1", Engine: "4.5"}, "0.2.0", "0123456789abcdef")
	h.SetCapabilities(gameA, serverA, map[string]int{"core": 1, "gauges": 1})
	h.SetDeclared(gameA, serverA, hash, hash, nil)
	h.Heartbeat(gameA, serverA, 1)
	h.SetGauges(gameA, serverA, map[string]float64{"rooms.open": 3})

	// Seed a run and error group/events.
	if err := st.UpsertRun(ctx, store.Run{
		GameID: gameA, ServerID: serverA, RunID: "i_1", Kind: "server",
		AppVersion: "1.2.3", BuildID: "b1", ManifestHash: hash, StartedAt: now - 5000,
	}); err != nil {
		t.Fatal(err)
	}
	groupID, _ := seedError(t, st, gameA, now)

	hs := newHarness(t, config.Grants{
		{Login: "viewer", Game: gameA, Role: config.RoleViewer},
		{Login: "mod", Game: gameA, Role: config.RoleModerator},
		{Login: "op", Game: gameA, Role: config.RoleOperator},
	}, false, st, h)
	// Seed history with raw samples.
	hs.srv.History().Record(gameA, serverA, "rooms.open", now-60_000, 1)
	hs.srv.History().Record(gameA, serverA, "rooms.open", now-30_000, 2)

	// Overview.
	rec := hs.request("GET", "/api/v1/games/"+gameA+"/overview", reqOpts{login: "viewer"})
	if rec.Code != 200 {
		t.Fatalf("overview = %d %s", rec.Code, rec.Body.String())
	}
	ov := decodeJSON(t, rec)
	if ov["game_id"] != gameA || ov["source"] != "mixed" {
		t.Fatalf("overview header = %v", ov)
	}
	servers := ov["servers"].([]any)
	if len(servers) != 1 {
		t.Fatalf("overview servers = %v", servers)
	}
	srv0 := servers[0].(map[string]any)
	if srv0["health"] != hub.HealthOK {
		t.Fatalf("overview health = %v, want ok", srv0["health"])
	}
	if srv0["addon_version"] != "0.2.0" || srv0["addon_commit"] != "0123456789abcdef" {
		t.Fatalf("overview addon = %v %v", srv0["addon_version"], srv0["addon_commit"])
	}
	rel := ov["release"].(map[string]any)
	if rel["app_version"] != "1.2.3" || rel["build_id"] != "b1" || rel["manifest_hash"] != hash {
		t.Fatalf("release = %v", rel)
	}
	counts := ov["counts"].(map[string]any)
	if counts["runs_24h"].(float64) < 1 || counts["errors_24h"].(float64) != 2 {
		t.Fatalf("counts = %v", counts)
	}
	if len(ov["recent_errors"].([]any)) != 1 {
		t.Fatalf("recent_errors = %v", ov["recent_errors"])
	}
	if _, ok := ov["host"].(map[string]any); !ok {
		t.Fatalf("host missing: %v", ov["host"])
	}
	metrics := fmt.Sprint(ov["metrics"])
	if !strings.Contains(metrics, "rooms.open") {
		t.Fatalf("metrics = %s", metrics)
	}
	series := ov["series"].(map[string]any)
	if len(series["points"].([]any)) != 25 {
		t.Fatalf("overview series points = %d, want 25", len(series["points"].([]any)))
	}

	// Timeseries: gauge raw (1h).
	rec = hs.request("GET", "/api/v1/games/"+gameA+"/timeseries?metric=rooms.open&server="+serverA+"&range=1h", reqOpts{login: "viewer"})
	if rec.Code != 200 {
		t.Fatalf("timeseries gauge = %d %s", rec.Code, rec.Body.String())
	}
	tsResp := decodeJSON(t, rec)
	if tsResp["source"] != "raw" || tsResp["bucket_ms"].(float64) != 0 {
		t.Fatalf("timeseries meta = %v", tsResp)
	}
	pts := tsResp["points"].([]any)
	if len(pts) < 2 {
		t.Fatalf("timeseries points = %v", pts)
	}
	// Timeseries: repeated gauges over 24h use hourly aggregates.
	rec = hs.request("GET", "/api/v1/games/"+gameA+"/timeseries?metric=rooms.open&range=24h", reqOpts{login: "viewer"})
	if rec.Code != 200 {
		t.Fatalf("timeseries 24h = %d", rec.Code)
	}
	tsResp = decodeJSON(t, rec)
	if tsResp["source"] != "aggregate" || tsResp["bucket_ms"].(float64) != 3600000 {
		t.Fatalf("timeseries 24h meta = %v", tsResp)
	}
	// Timeseries: errors sum to 2 over 24h.
	rec = hs.request("GET", "/api/v1/games/"+gameA+"/timeseries?metric=errors&range=24h", reqOpts{login: "viewer"})
	if rec.Code != 200 {
		t.Fatalf("timeseries errors = %d %s", rec.Code, rec.Body.String())
	}
	tsResp = decodeJSON(t, rec)
	var sum float64
	for _, p := range tsResp["points"].([]any) {
		sum += p.(map[string]any)["value"].(float64)
	}
	if sum != 2 {
		t.Fatalf("error series sum = %v, want 2", sum)
	}
	// Invalid range.
	if rec := hs.request("GET", "/api/v1/games/"+gameA+"/timeseries?metric=errors&range=bogus", reqOpts{login: "viewer"}); rec.Code != 400 {
		t.Fatalf("invalid range = %d, want 400", rec.Code)
	}

	// Servers list.
	rec = hs.request("GET", "/api/v1/games/"+gameA+"/servers", reqOpts{login: "viewer"})
	if rec.Code != 200 {
		t.Fatalf("servers = %d %s", rec.Code, rec.Body.String())
	}
	sv := decodeJSON(t, rec)
	srvList := sv["servers"].([]any)
	if len(srvList) != 1 {
		t.Fatalf("servers list = %v", srvList)
	}
	sm := srvList[0].(map[string]any)
	if sm["health"] != hub.HealthOK || sm["drift"] != false || sm["manifest_hash"] != hash {
		t.Fatalf("server item = %v", sm)
	}
	if sm["addon_version"] != "0.2.0" || sm["addon_commit"] != "0123456789abcdef" {
		t.Fatalf("server addon = %v %v", sm["addon_version"], sm["addon_commit"])
	}
	if fmt.Sprint(sm["capabilities"]) != "[core gauges]" {
		t.Fatalf("server capabilities = %v", sm["capabilities"])
	}

	// Errors list and detail.
	rec = hs.request("GET", "/api/v1/games/"+gameA+"/errors?status=open&range=24h", reqOpts{login: "viewer"})
	if rec.Code != 200 {
		t.Fatalf("errors list = %d %s", rec.Code, rec.Body.String())
	}
	el := decodeJSON(t, rec)
	errs := el["errors"].([]any)
	if len(errs) != 1 {
		t.Fatalf("errors = %v", errs)
	}
	eg := errs[0].(map[string]any)
	if eg["group_id"] != groupID || eg["title"] != "boom" {
		t.Fatalf("error group = %v", eg)
	}
	if eg["sample"].(map[string]any)["message"] != "boom" {
		t.Fatalf("error sample = %v", eg["sample"])
	}
	// Filter excluding it.
	rec = hs.request("GET", "/api/v1/games/"+gameA+"/errors?status=resolved", reqOpts{login: "viewer"})
	if len(decodeJSON(t, rec)["errors"].([]any)) != 0 {
		t.Fatalf("resolved filter returned errors")
	}
	rec = hs.request("GET", "/api/v1/games/"+gameA+"/errors?range=1h", reqOpts{login: "viewer"})
	// last_seen is now-1000, still inside 1h.
	if len(decodeJSON(t, rec)["errors"].([]any)) != 1 {
		t.Fatalf("range=1h missing recent group: %s", rec.Body.String())
	}

	rec = hs.request("GET", "/api/v1/games/"+gameA+"/errors/"+groupID, reqOpts{login: "viewer"})
	if rec.Code != 200 {
		t.Fatalf("error detail = %d %s", rec.Code, rec.Body.String())
	}
	ed := decodeJSON(t, rec)
	if ed["error"].(map[string]any)["group_id"] != groupID {
		t.Fatalf("error detail group = %v", ed["error"])
	}
	samples := ed["samples"].([]any)
	if len(samples) != 2 {
		t.Fatalf("samples = %v", samples)
	}
	if _, ok := samples[0].(map[string]any)["detail"].(map[string]any); !ok {
		t.Fatalf("sample detail not decoded: %v", samples[0])
	}
	if rec := hs.request("GET", "/api/v1/games/"+gameA+"/errors/eg_nope", reqOpts{login: "viewer"}); rec.Code != 404 {
		t.Fatalf("unknown error group = %d, want 404", rec.Code)
	}

	// Status update (moderator), audit visible to operator.
	modCSRF := hs.csrf("mod")
	rec = hs.request("POST", "/api/v1/games/"+gameA+"/errors/"+groupID+"/status", reqOpts{
		login: "mod", body: `{"status":"resolved"}`,
		headers: map[string]string{"Origin": "https://" + tsHost, admin.HeaderCSRF: modCSRF},
	})
	if rec.Code != 200 {
		t.Fatalf("status update = %d %s", rec.Code, rec.Body.String())
	}
	m := decodeJSON(t, rec)
	if m["ok"] != true || m["error"].(map[string]any)["status"] != "resolved" {
		t.Fatalf("status update body = %v", m)
	}
	rec = hs.request("GET", "/api/v1/games/"+gameA+"/errors?status=resolved", reqOpts{login: "viewer"})
	if len(decodeJSON(t, rec)["errors"].([]any)) != 1 {
		t.Fatalf("resolved filter after update failed")
	}
	rec = hs.request("GET", "/api/v1/audit?game_id="+gameA, reqOpts{login: "op"})
	if rec.Code != 200 {
		t.Fatalf("operator audit = %d", rec.Code)
	}
	auditEntries := decodeJSON(t, rec)["entries"].([]any)
	found := false
	for _, e := range auditEntries {
		em := e.(map[string]any)
		if em["action"] == "error.status" && em["result"] == "ok" && em["actor"] == "mod" {
			found = true
			if em["remote"] == "" || em["request_id"] == "" {
				t.Fatalf("audit missing remote/request_id: %v", em)
			}
		}
	}
	if !found {
		t.Fatalf("missing ok error.status audit entry: %v", auditEntries)
	}
}

func TestSSEBasic(t *testing.T) {
	st, h, _ := seed(t)
	hs := newHarness(t, config.Grants{
		{Login: "viewer", Game: gameA, Role: config.RoleViewer},
		{Login: "owner", Game: "*", Role: config.RoleOwner},
	}, false, st, h)

	// Unauthorised game returns JSON 404 before streaming.
	rec := hs.request("GET", "/api/v1/stream?game_id="+gameB, reqOpts{login: "viewer"})
	if rec.Code != 404 {
		t.Fatalf("stream unauth game = %d, want 404", rec.Code)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", hs.ts.URL+"/api/v1/stream?game_id="+gameA+"&topics=gauges", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = tsHost
	req.Header.Set(admin.HeaderLogin, "viewer")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("stream status = %d %s", resp.StatusCode, b)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("stream content-type = %q", ct)
	}
	// Trigger a disallowed game event first (different game) and a rooms event
	// for the allowed game (wrong topic), then a gauges event.
	h.SetGauges(gameB, serverA, map[string]float64{"x": 1})
	h.Connect(gameA, serverA, "i_1", "dedicated")
	h.SetGauges(gameA, serverA, map[string]float64{"rooms.open": 4})

	reader := bufio.NewReader(resp.Body)
	gotEvent := ""
	gotData := ""
	deadline := time.After(2 * time.Second)
	lines := make(chan string, 64)
	go func() {
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				close(lines)
				return
			}
			lines <- strings.TrimRight(line, "\r\n")
		}
	}()
loop:
	for {
		select {
		case <-deadline:
			t.Fatalf("timed out waiting for SSE event (got %q %q)", gotEvent, gotData)
		case line, ok := <-lines:
			if !ok {
				t.Fatalf("stream closed early")
			}
			if strings.HasPrefix(line, "event: ") {
				gotEvent = strings.TrimPrefix(line, "event: ")
			} else if strings.HasPrefix(line, "data: ") {
				gotData = strings.TrimPrefix(line, "data: ")
				if gotEvent == "gauges" {
					break loop
				}
			}
		}
	}
	if gotEvent != "gauges" {
		t.Fatalf("event = %q, want gauges", gotEvent)
	}
	var ev map[string]any
	if err := json.Unmarshal([]byte(gotData), &ev); err != nil {
		t.Fatalf("event data %q: %v", gotData, err)
	}
	if ev["game_id"] != gameA || ev["type"] != "gauges" {
		t.Fatalf("event = %v", ev)
	}
	cancel()

	// Heartbeats on the SSE stream.
	ctx2, cancel2 := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel2()
	req2, _ := http.NewRequestWithContext(ctx2, "GET", hs.ts.URL+"/api/v1/stream?game_id="+gameA, nil)
	req2.Host = tsHost
	req2.Header.Set(admin.HeaderLogin, "viewer")
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	r2 := bufio.NewReader(resp2.Body)
	sawHeartbeat := false
	for i := 0; i < 10; i++ {
		line, err := r2.ReadString('\n')
		if err != nil {
			break
		}
		if strings.TrimSpace(line) == ": heartbeat" {
			sawHeartbeat = true
			break
		}
	}
	if !sawHeartbeat {
		t.Fatalf("did not see SSE heartbeat")
	}
}

func TestStaticUICSPAndFallback(t *testing.T) {
	st, h, _ := seed(t)
	hs := newHarness(t, config.Grants{{Login: "viewer", Game: gameA, Role: config.RoleViewer}}, false, st, h)
	wantCSP := "default-src 'self'; connect-src 'self'; img-src 'self' data:; style-src 'self' 'unsafe-inline'; script-src 'self'; frame-ancestors 'none'"

	rec := hs.request("GET", "/", reqOpts{})
	if rec.Code != 200 {
		t.Fatalf("GET / = %d", rec.Code)
	}
	if got := rec.Header().Get("Content-Security-Policy"); got != wantCSP {
		t.Fatalf("CSP = %q", got)
	}
	if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatal("missing nosniff")
	}
	if rec.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatal("missing Referrer-Policy")
	}
	if rec.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatal("unexpected CORS header")
	}
	// SPA fallback for client-side route.
	rec = hs.request("GET", "/games/minimal-game/crashes", reqOpts{})
	if rec.Code != 200 || !strings.Contains(rec.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("SPA fallback = %d ct=%q", rec.Code, rec.Header().Get("Content-Type"))
	}
	if got := rec.Header().Get("Content-Security-Policy"); got != wantCSP {
		t.Fatalf("fallback CSP = %q", got)
	}
	// API 404 is JSON, not index.html; no CORS headers.
	rec = hs.request("GET", "/api/v1/nope", reqOpts{login: "viewer"})
	if rec.Code != 404 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("api 404 = %d ct=%q body=%s", rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
	}
	if rec.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatal("unexpected CORS header on API")
	}
	// /v1 is not served by the admin listener.
	rec = hs.request("GET", "/v1/server", reqOpts{login: "viewer"})
	if rec.Code != 404 {
		t.Fatalf("/v1/server on admin = %d, want 404", rec.Code)
	}
	// UI asset served if present.
	if _, err := os.Stat(filepath.Join("..", "..", "web", "dist", "index.html")); err == nil {
		rec = hs.request("GET", "/index.html", reqOpts{})
		if rec.Code != 200 || !strings.Contains(rec.Body.String(), "<") {
			t.Fatalf("index.html = %d", rec.Code)
		}
	}
}

func TestBodySizeCapAndJSONErrors(t *testing.T) {
	st, h, _ := seed(t)
	now := time.Now().UnixMilli()
	groupID, _ := seedError(t, st, gameA, now)
	hs := newHarness(t, config.Grants{{Login: "mod", Game: gameA, Role: config.RoleModerator}}, false, st, h)
	csrf := hs.csrf("mod")
	big := `{"status":"` + strings.Repeat("x", admin.MaxBodyBytes+10) + `"}`
	rec := hs.request("POST", "/api/v1/games/"+gameA+"/errors/"+groupID+"/status", reqOpts{
		login: "mod", body: big,
		headers: map[string]string{"Origin": "https://" + tsHost, admin.HeaderCSRF: csrf},
	})
	if rec.Code != 413 {
		t.Fatalf("oversize body = %d, want 413 (%s)", rec.Code, rec.Body.String())
	}
	// Invalid body / unknown fields.
	rec = hs.request("POST", "/api/v1/games/"+gameA+"/errors/"+groupID+"/status", reqOpts{
		login: "mod", body: `{"status":"open","extra":1}`,
		headers: map[string]string{"Origin": "https://" + tsHost, admin.HeaderCSRF: csrf},
	})
	if rec.Code != 400 {
		t.Fatalf("unknown field body = %d, want 400", rec.Code)
	}
	rec = hs.request("POST", "/api/v1/games/"+gameA+"/errors/"+groupID+"/status", reqOpts{
		login: "mod", body: `{"status":"bogus"}`,
		headers: map[string]string{"Origin": "https://" + tsHost, admin.HeaderCSRF: csrf},
	})
	if rec.Code != 400 {
		t.Fatalf("bad status = %d, want 400", rec.Code)
	}
	if !bytes.Contains(rec.Body.Bytes(), []byte("invalid_status")) {
		t.Fatalf("body = %s", rec.Body.String())
	}
}
