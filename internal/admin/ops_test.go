package admin_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ammunoz/peekaboo/internal/admin"
	"github.com/ammunoz/peekaboo/internal/config"
	"github.com/ammunoz/peekaboo/internal/hub"
	"github.com/ammunoz/peekaboo/internal/ops"
	"github.com/ammunoz/peekaboo/internal/store"
	"github.com/ammunoz/peekaboo/web"
)

type safeBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *safeBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *safeBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func opsScript(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "script.sh")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func opsProbeScript(t *testing.T, js string) string {
	t.Helper()
	return opsScript(t, "printf '%s\\n' '"+js+"'")
}

func writeOpsAdapter(t *testing.T, dir, game, server, body string) string {
	t.Helper()
	p := filepath.Join(dir, game+"."+server+".toml")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Chmod(p, 0o644)
	return p
}

func startOpsHelper(t *testing.T, adaptersDir string, audit io.Writer) string {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "control.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(sock, 0o660); err != nil {
		t.Fatal(err)
	}
	h := ops.NewHelper(ops.HelperConfig{
		AdaptersDir: adaptersDir,
		AllowedUIDs: []uint32{uint32(os.Getuid())},
		Audit:       audit,
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = h.Serve(ctx, ln)
	}()
	t.Cleanup(func() {
		cancel()
		_ = ln.Close()
		<-done
	})
	return sock
}

func newOpsHarness(t *testing.T, grants config.Grants, adaptersDir, socket string, st *store.Store, h *hub.Hub) *harness {
	t.Helper()
	if st == nil {
		st, h, _ = seed(t)
	}
	mgr := ops.New(ops.Config{
		Store: st, Hub: h, SocketPath: socket, AdaptersDir: adaptersDir,
	})
	srv := admin.New(admin.Config{
		Store: st, Hub: h, TailscaleHost: tsHost, Grants: grants, UI: web.FS(),
		Heartbeat: 30 * time.Millisecond, Ops: mgr,
	})
	t.Cleanup(srv.Close)
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)
	return &harness{t: t, st: st, hub: h, srv: srv, ts: ts, now: time.Now(), grants: grants}
}

// defaultOpsAdapter writes an adapter for (game, server) with all actions and
// hold support. Each restart appends one line to counterFile.
func defaultOpsAdapter(t *testing.T, dir, game, server string) (adapterPath, counterFile, holdFile, lockFile string) {
	t.Helper()
	work := t.TempDir()
	counterFile = filepath.Join(work, "counter")
	holdFile = filepath.Join(work, "deploy.hold")
	lockFile = filepath.Join(work, "deploy.lock")
	probe := opsProbeScript(t, `{"unit":"active","version":"1.2.3","drained":true,"pending":null,"previous":"1.2.2","detail":"ready"}`)
	restart := opsScript(t, fmt.Sprintf(`printf 'x\n' >> %q`, counterFile))
	pending := opsScript(t, fmt.Sprintf(`printf 'x\n' >> %q`, filepath.Join(work, "pending-counter")))
	discard := opsScript(t, fmt.Sprintf(`printf 'x\n' >> %q`, filepath.Join(work, "discard-counter")))
	rollback := opsScript(t, fmt.Sprintf(`printf 'x\n' >> %q`, filepath.Join(work, "rollback-counter")))
	body := fmt.Sprintf(`
[adapter]
game_id = %q
server_id = %q
probe = [%q]
hold_file = %q
native_lock = %q
writable_paths = [%q]

[actions.restart]
argv = [%q]
timeout = "2s"
needs_drained = true
allow_force = true

[actions.apply_pending]
argv = [%q]
timeout = "2s"

[actions.rollback]
argv = [%q]
timeout = "2s"
requires_no_pending = true

[actions.discard_pending]
argv = [%q]
timeout = "2s"

[actions.logs]
argv = ["/bin/echo", "log line from adapter"]
timeout = "2s"
`, game, server, probe, holdFile, lockFile, work, restart, pending, rollback, discard)
	adapterPath = writeOpsAdapter(t, dir, game, server, body)
	return
}

func opsPost(t *testing.T, hs *harness, path, login, body string) (int, map[string]any) {
	t.Helper()
	token := hs.csrf(login)
	rec := hs.request("POST", path, reqOpts{
		login: login, body: body,
		headers: map[string]string{
			"Origin":          "https://" + tsHost,
			"X-Peekaboo-CSRF": token,
		},
	})
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode %s %q: %v", path, rec.Body.String(), err)
	}
	return rec.Code, out
}

func TestOpsRoleMatrixAndOverview(t *testing.T) {
	st, h, _ := seed(t)
	ctx := context.Background()
	if err := st.CreateServer(ctx, &store.Server{GameID: gameB, ServerID: "stage", Kind: "dedicated", CreatedAt: 1000}); err != nil {
		t.Fatal(err)
	}
	adapterDir := t.TempDir()
	defaultOpsAdapter(t, adapterDir, gameA, serverA)
	audit := &safeBuffer{}
	sock := startOpsHelper(t, adapterDir, audit)
	grants := config.Grants{
		{Login: "viewer", Game: gameA, Role: config.RoleViewer},
		{Login: "mod", Game: gameA, Role: config.RoleModerator},
		{Login: "op", Game: gameA, Role: config.RoleOperator},
		{Login: "opB", Game: gameB, Role: config.RoleOperator},
		{Login: "owner", Game: "*", Role: config.RoleOwner},
	}
	hs := newOpsHarness(t, grants, adapterDir, sock, st, h)

	for _, login := range []string{"viewer", "mod"} {
		if code, _ := getJSON(hs, "/api/v1/games/"+gameA+"/ops?server=prod", login); code != 403 {
			t.Fatalf("%s GET ops = %d, want 403", login, code)
		}
		if code, _ := opsPost(t, hs, "/api/v1/games/"+gameA+"/ops/preview", login, `{"server_id":"prod","action":"restart"}`); code != 403 {
			t.Fatalf("%s preview = %d, want 403", login, code)
		}
		if code, _ := opsPost(t, hs, "/api/v1/games/"+gameA+"/ops", login, `{"server_id":"prod","action":"restart","reason":"x","confirm_phrase":"RESTART"}`); code != 403 {
			t.Fatalf("%s action = %d, want 403", login, code)
		}
	}

	code, out := getJSON(hs, "/api/v1/games/"+gameA+"/ops?server=prod", "op")
	if code != 200 {
		t.Fatalf("op GET ops = %d %v", code, out)
	}
	if out["server_id"] != "prod" || out["helper_available"] != true {
		t.Fatalf("overview = %v", out)
	}
	caps := out["capabilities"].(map[string]any)
	for _, k := range []string{"restart", "apply_pending", "rollback", "discard_pending", "logs", "probe", "hold"} {
		if caps[k] != true {
			t.Fatalf("capability %s = %v", k, caps[k])
		}
	}
	if out["hold"] != false {
		t.Fatalf("hold = %v, want false", out["hold"])
	}
	lp, ok := out["last_probe"].(map[string]any)
	if !ok || lp["drained"] != true || lp["unit"] != "active" || lp["version"] != "1.2.3" {
		t.Fatalf("last_probe = %v", out["last_probe"])
	}
	if jobs, ok := out["recent_jobs"].([]any); !ok || len(jobs) != 0 {
		t.Fatalf("recent_jobs = %v", out["recent_jobs"])
	}

	// GET without server picks the first dedicated server with an adapter.
	if code, out := getJSON(hs, "/api/v1/games/"+gameA+"/ops", "op"); code != 200 || out["server_id"] != "prod" {
		t.Fatalf("GET ops default server = %d %v", code, out)
	}
	// Unknown server -> 404.
	if code, _ := getJSON(hs, "/api/v1/games/"+gameA+"/ops?server=nope", "op"); code != 404 {
		t.Fatalf("unknown server = %d, want 404", code)
	}
	// Client server is not allowed.
	if code, out := getJSON(hs, "/api/v1/games/"+gameB+"/ops?server=client", "opB"); code != 409 || out["error"] != "not_dedicated" {
		t.Fatalf("client server ops = %d %v", code, out)
	}
	// Dedicated server with no adapter -> 409 adapter_not_registered.
	if code, out := getJSON(hs, "/api/v1/games/"+gameB+"/ops?server=stage", "opB"); code != 409 || out["error"] != "adapter_not_registered" {
		t.Fatalf("no adapter ops = %d %v", code, out)
	}
	// Owner works too.
	if code, _ := getJSON(hs, "/api/v1/games/"+gameA+"/ops?server=prod", "owner"); code != 200 {
		t.Fatalf("owner GET ops = %d", code)
	}
}

func TestOpsPreviewConfirmationAndValidation(t *testing.T) {
	st, h, _ := seed(t)
	adapterDir := t.TempDir()
	_, counter, holdFile, _ := defaultOpsAdapter(t, adapterDir, gameA, serverA)
	sock := startOpsHelper(t, adapterDir, io.Discard)
	grants := config.Grants{
		{Login: "op", Game: gameA, Role: config.RoleOperator},
		{Login: "viewer", Game: gameA, Role: config.RoleViewer},
	}
	hs := newOpsHarness(t, grants, adapterDir, sock, st, h)
	base := "/api/v1/games/" + gameA + "/ops"

	// Preview shapes and typed confirmation.
	for _, tc := range []struct {
		action, phrase, confirm string
	}{
		{"restart", "RESTART", "typed"},
		{"rollback", "ROLLBACK", "typed"},
		{"apply_pending", "APPLY_PENDING", "typed"},
		{"discard_pending", "DISCARD_PENDING", "typed"},
		{"logs", "", "none"},
		{"probe", "", "none"},
		{"hold_set", "", "none"},
	} {
		code, out := opsPost(t, hs, base+"/preview", "op", fmt.Sprintf(`{"server_id":"prod","action":%q}`, tc.action))
		if code != 200 {
			t.Fatalf("preview %s = %d %v", tc.action, code, out)
		}
		if out["allowed"] != true || out["requires_confirmation"] != tc.confirm || out["confirm_phrase"] != tc.phrase {
			t.Fatalf("preview %s = %v", tc.action, out)
		}
		if tc.action != "probe" {
			probe, _ := out["probe"].(map[string]any)
			if probe == nil || probe["drained"] != true {
				t.Fatalf("preview %s probe summary = %v", tc.action, out["probe"])
			}
		}
		will := out["will"].(map[string]any)
		if will["action"] != tc.action {
			t.Fatalf("will = %v", will)
		}
		if _, has := will["argv"]; has {
			t.Fatalf("will leaks argv: %v", will)
		}
	}
	// hold_clear: confirmation only with force.
	code, out := opsPost(t, hs, base+"/preview", "op", `{"server_id":"prod","action":"hold_clear"}`)
	if code != 200 || out["confirm_phrase"] != "" || out["requires_confirmation"] != "none" {
		t.Fatalf("preview hold_clear = %d %v", code, out)
	}
	code, out = opsPost(t, hs, base+"/preview", "op", `{"server_id":"prod","action":"hold_clear","force":true}`)
	if code != 200 || out["confirm_phrase"] != "HOLD_CLEAR" || out["requires_confirmation"] != "typed" {
		t.Fatalf("preview hold_clear force = %d %v", code, out)
	}
	// Bad action / unknown field / missing server.
	if code, out := opsPost(t, hs, base+"/preview", "op", `{"server_id":"prod","action":"shell"}`); code != 400 || out["error"] != "invalid_action" {
		t.Fatalf("bad action preview = %d %v", code, out)
	}
	if code, out := opsPost(t, hs, base+"/preview", "op", `{"server_id":"prod","action":"restart","argv":["/bin/true"]}`); code != 400 || out["error"] != "invalid_body" {
		t.Fatalf("unknown field preview = %d %v", code, out)
	}
	if code, _ := opsPost(t, hs, base+"/preview", "op", `{"action":"restart"}`); code != 400 {
		t.Fatalf("missing server preview = %d, want 400", code)
	}

	// Execute: strict body and validations.
	if code, out := opsPost(t, hs, base, "op", `{"server_id":"prod","action":"restart","reason":"x","confirm_phrase":"RESTART","argv":["/bin/true"]}`); code != 400 || out["error"] != "invalid_body" {
		t.Fatalf("unknown field action = %d %v", code, out)
	}
	if code, out := opsPost(t, hs, base, "op", `{"server_id":"prod","action":"bogus","reason":"x","confirm_phrase":"BOGUS"}`); code != 400 || out["error"] != "invalid_action" {
		t.Fatalf("bad action = %d %v", code, out)
	}
	if code, out := opsPost(t, hs, base, "op", `{"server_id":"prod","action":"restart","confirm_phrase":"RESTART"}`); code != 400 || out["error"] != "reason_required" {
		t.Fatalf("missing reason = %d %v", code, out)
	}
	if code, out := opsPost(t, hs, base, "op", `{"server_id":"prod","action":"restart","reason":"maint","confirm_phrase":"restart"}`); code != 400 || out["error"] != "confirmation_required" {
		t.Fatalf("wrong phrase = %d %v", code, out)
	}
	if code, out := opsPost(t, hs, base, "op", `{"server_id":"prod","action":"restart","reason":"maint"}`); code != 400 || out["error"] != "confirmation_required" {
		t.Fatalf("missing phrase = %d %v", code, out)
	}
	longReason := strings.Repeat("a", 201)
	if code, out := opsPost(t, hs, base, "op", fmt.Sprintf(`{"server_id":"prod","action":"restart","reason":%q,"confirm_phrase":"RESTART"}`, longReason)); code != 400 || out["error"] != "invalid_reason" {
		t.Fatalf("long reason = %d %v", code, out)
	}

	// Valid restart executes.
	code, out = opsPost(t, hs, base, "op", `{"server_id":"prod","action":"restart","reason":"patch","confirm_phrase":"RESTART"}`)
	if code != 200 || out["ok"] != true {
		t.Fatalf("restart = %d %v", code, out)
	}
	job := out["job"].(map[string]any)
	if job["state"] != "succeeded" || job["requested_by"] != "op" || job["reason"] != "patch" {
		t.Fatalf("job = %v", job)
	}
	data, _ := os.ReadFile(counter)
	if len(strings.Fields(string(data))) != 1 {
		t.Fatalf("restart counter = %q", data)
	}

	// Logs and probe relay without requiring a reason.
	code, out = opsPost(t, hs, base, "op", `{"server_id":"prod","action":"logs"}`)
	if code != 200 || out["ok"] != true {
		t.Fatalf("logs = %d %v", code, out)
	}
	lj := out["job"].(map[string]any)
	lres := lj["result"].(map[string]any)["result"].(map[string]any)
	if !strings.Contains(lres["stdout"].(string), "log line from adapter") {
		t.Fatalf("logs result = %v", lres)
	}
	code, out = opsPost(t, hs, base, "op", `{"server_id":"prod","action":"probe"}`)
	if code != 200 || out["ok"] != true {
		t.Fatalf("probe = %d %v", code, out)
	}

	// hold_clear with force requires typed confirmation and a reason.
	if code, out := opsPost(t, hs, base, "op", `{"server_id":"prod","action":"hold_clear","force":true,"reason":"done"}`); code != 400 || out["error"] != "confirmation_required" {
		t.Fatalf("hold_clear force no phrase = %d %v", code, out)
	}
	if code, out := opsPost(t, hs, base, "op", `{"server_id":"prod","action":"hold_clear","force":true,"reason":"done","confirm_phrase":"HOLD_CLEAR"}`); code != 200 || out["ok"] != true {
		t.Fatalf("hold_clear force = %d %v", code, out)
	}
	// hold_set creates the hold file.
	code, out = opsPost(t, hs, base, "op", `{"server_id":"prod","action":"hold_set","reason":"drain"}`)
	if code != 200 || out["ok"] != true {
		t.Fatalf("hold_set = %d %v", code, out)
	}
	if _, err := os.Stat(holdFile); err != nil {
		t.Fatalf("hold file not created: %v", err)
	}
	// Now hold_clear without force needs no phrase.
	code, out = opsPost(t, hs, base, "op", `{"server_id":"prod","action":"hold_clear","reason":"done"}`)
	if code != 200 || out["ok"] != true {
		t.Fatalf("hold_clear = %d %v", code, out)
	}
	if _, err := os.Stat(holdFile); !os.IsNotExist(err) {
		t.Fatalf("hold file still exists: %v", err)
	}
}

func TestOpsPreconditionsAndCapabilities(t *testing.T) {
	st, h, _ := seed(t)
	ctx := context.Background()
	adapterDir := t.TempDir()
	// Server "pending": rollback requires no pending, probe reports pending.
	probePending := opsProbeScript(t, `{"unit":"active","version":"2","drained":true,"pending":["v2"],"previous":"1","detail":""}`)
	writeOpsAdapter(t, adapterDir, gameA, "pending", fmt.Sprintf(`
[adapter]
game_id = %q
server_id = "pending"
probe = [%q]

[actions.rollback]
argv = ["/bin/true"]
timeout = "2s"
requires_no_pending = true
`, gameA, probePending))
	// Server "held": needs hold and drained.
	work := t.TempDir()
	holdFile := filepath.Join(work, "hold")
	lockFile := filepath.Join(work, "lock")
	probeDrained := opsProbeScript(t, `{"unit":"active","version":"3","drained":true,"pending":null,"previous":"2","detail":""}`)
	writeOpsAdapter(t, adapterDir, gameA, "held", fmt.Sprintf(`
[adapter]
game_id = %q
server_id = "held"
probe = [%q]
hold_file = %q
native_lock = %q

[actions.restart]
argv = ["/bin/true"]
timeout = "2s"
needs_hold = true
needs_drained = true
allow_force = true
`, gameA, probeDrained, holdFile, lockFile))
	// Server "nodrain": needs drained, force allowed, probe not drained.
	probeNotDrained := opsProbeScript(t, `{"unit":"active","version":"3","drained":false,"pending":null,"previous":"2","detail":""}`)
	writeOpsAdapter(t, adapterDir, gameA, "nodrain", fmt.Sprintf(`
[adapter]
game_id = %q
server_id = "nodrain"
probe = [%q]

[actions.restart]
argv = ["/bin/true"]
timeout = "2s"
needs_drained = true
allow_force = true
`, gameA, probeNotDrained))
	// Server "minimal": only restart, no rollback, no probe.
	writeOpsAdapter(t, adapterDir, gameA, "minimal", fmt.Sprintf(`
[adapter]
game_id = %q
server_id = "minimal"

[actions.restart]
argv = ["/bin/true"]
timeout = "2s"
`, gameA))
	for _, sid := range []string{"pending", "held", "nodrain", "minimal"} {
		if err := st.CreateServer(ctx, &store.Server{GameID: gameA, ServerID: sid, Kind: "dedicated", CreatedAt: 1000}); err != nil {
			t.Fatal(err)
		}
	}
	sock := startOpsHelper(t, adapterDir, io.Discard)
	grants := config.Grants{{Login: "op", Game: gameA, Role: config.RoleOperator}}
	hs := newOpsHarness(t, grants, adapterDir, sock, st, h)
	base := "/api/v1/games/" + gameA + "/ops"

	// Pending blocks rollback.
	code, out := opsPost(t, hs, base+"/preview", "op", `{"server_id":"pending","action":"rollback"}`)
	if code != 200 || out["allowed"] != false {
		t.Fatalf("pending preview = %d %v", code, out)
	}
	blockers := fmt.Sprint(out["blockers"])
	if !strings.Contains(blockers, "pending") || out["confirm_phrase"] != "ROLLBACK" {
		t.Fatalf("pending preview = %v", out)
	}
	code, out = opsPost(t, hs, base, "op", `{"server_id":"pending","action":"rollback","reason":"rollback","confirm_phrase":"ROLLBACK"}`)
	if code != 409 || out["error"] != "preconditions_failed" || !strings.Contains(fmt.Sprint(out["blockers"]), "pending") {
		t.Fatalf("pending rollback = %d %v", code, out)
	}
	if out["job_id"] == "" || out["job"] == nil {
		t.Fatalf("expected failed job details: %v", out)
	}

	// Hold required: blocked until hold_set.
	code, out = opsPost(t, hs, base+"/preview", "op", `{"server_id":"held","action":"restart"}`)
	if code != 200 || out["allowed"] != false || !strings.Contains(fmt.Sprint(out["blockers"]), "hold_not_set") {
		t.Fatalf("held preview = %d %v", code, out)
	}
	code, out = opsPost(t, hs, base, "op", `{"server_id":"held","action":"restart","reason":"restart","confirm_phrase":"RESTART"}`)
	if code != 409 || !strings.Contains(fmt.Sprint(out["blockers"]), "hold_not_set") {
		t.Fatalf("held restart = %d %v", code, out)
	}
	if code, out := opsPost(t, hs, base, "op", `{"server_id":"held","action":"hold_set","reason":"maint"}`); code != 200 || out["ok"] != true {
		t.Fatalf("held hold_set = %d %v", code, out)
	}
	code, out = opsPost(t, hs, base+"/preview", "op", `{"server_id":"held","action":"restart"}`)
	if code != 200 || out["allowed"] != true {
		t.Fatalf("held preview after hold = %d %v", code, out)
	}
	if code, out := opsPost(t, hs, base, "op", `{"server_id":"held","action":"restart","reason":"restart","confirm_phrase":"RESTART"}`); code != 200 || out["ok"] != true {
		t.Fatalf("held restart after hold = %d %v", code, out)
	}

	// needs_drained refuses unless force && allow_force.
	if code, out := opsPost(t, hs, base, "op", `{"server_id":"nodrain","action":"restart","reason":"restart","confirm_phrase":"RESTART"}`); code != 409 || !strings.Contains(fmt.Sprint(out["blockers"]), "not_drained") {
		t.Fatalf("not drained restart = %d %v", code, out)
	}
	code, out = opsPost(t, hs, base+"/preview", "op", `{"server_id":"nodrain","action":"restart","force":true}`)
	if code != 200 || out["allowed"] != true {
		t.Fatalf("nodrain force preview = %d %v", code, out)
	}
	if code, out := opsPost(t, hs, base, "op", `{"server_id":"nodrain","action":"restart","force":true,"reason":"forced","confirm_phrase":"RESTART"}`); code != 200 || out["ok"] != true {
		t.Fatalf("nodrain force restart = %d %v", code, out)
	}

	// Rollback not configured -> rejected with unsupported blocker.
	code, out = opsPost(t, hs, base, "op", `{"server_id":"minimal","action":"rollback","reason":"rollback","confirm_phrase":"ROLLBACK"}`)
	if code != 409 || out["error"] != "preconditions_failed" || !strings.Contains(fmt.Sprint(out["blockers"]), "unsupported") {
		t.Fatalf("unconfigured rollback = %d %v", code, out)
	}
}

func TestOpsHelperUnavailable(t *testing.T) {
	st, h, _ := seed(t)
	adapterDir := t.TempDir()
	defaultOpsAdapter(t, adapterDir, gameA, serverA)
	sock := filepath.Join(t.TempDir(), "no-such.sock")
	grants := config.Grants{{Login: "op", Game: gameA, Role: config.RoleOperator}}
	hs := newOpsHarness(t, grants, adapterDir, sock, st, h)
	base := "/api/v1/games/" + gameA + "/ops"

	code, out := getJSON(hs, base+"?server=prod", "op")
	if code != 200 || out["helper_available"] != false {
		t.Fatalf("GET ops without helper = %d %v", code, out)
	}
	caps := out["capabilities"].(map[string]any)
	if caps["restart"] != true || caps["hold"] != true {
		t.Fatalf("capabilities from adapter = %v", caps)
	}
	if code, out := opsPost(t, hs, base+"/preview", "op", `{"server_id":"prod","action":"restart"}`); code != 503 || out["error"] != "helper_unavailable" {
		t.Fatalf("preview without helper = %d %v", code, out)
	}
	if code, out := opsPost(t, hs, base, "op", `{"server_id":"prod","action":"restart","reason":"x","confirm_phrase":"RESTART"}`); code != 503 || out["error"] != "helper_unavailable" {
		t.Fatalf("action without helper = %d %v", code, out)
	}
	// No fake job records.
	jobs, err := st.ListOpsJobs(context.Background(), gameA, serverA, 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 0 {
		t.Fatalf("jobs created while helper unavailable: %v", jobs)
	}
	// Empty socket path behaves the same (dev/no helper).
	hs2 := newOpsHarness(t, grants, adapterDir, "", st, h)
	if code, out := opsPost(t, hs2, base+"/preview", "op", `{"server_id":"prod","action":"restart"}`); code != 503 || out["error"] != "helper_unavailable" {
		t.Fatalf("preview with empty socket = %d %v", code, out)
	}
}

func TestOpsTimeoutAndHelperRejects(t *testing.T) {
	st, h, _ := seed(t)
	adapterDir := t.TempDir()
	writeOpsAdapter(t, adapterDir, gameA, serverA, fmt.Sprintf(`
[adapter]
game_id = %q
server_id = %q

[actions.restart]
argv = ["/bin/sleep", "5"]
timeout = "150ms"
`, gameA, serverA))
	sock := startOpsHelper(t, adapterDir, io.Discard)
	grants := config.Grants{{Login: "op", Game: gameA, Role: config.RoleOperator}}
	hs := newOpsHarness(t, grants, adapterDir, sock, st, h)
	base := "/api/v1/games/" + gameA + "/ops"

	start := time.Now()
	code, out := opsPost(t, hs, base, "op", `{"server_id":"prod","action":"restart","reason":"timeout test","confirm_phrase":"RESTART"}`)
	if time.Since(start) > 4*time.Second {
		t.Fatalf("timeout response took too long: %s", time.Since(start))
	}
	if code != 200 || out["ok"] != false || out["error"] != "timeout" {
		t.Fatalf("timeout response = %d %v", code, out)
	}
	job := out["job"].(map[string]any)
	if job["state"] != "failed" {
		t.Fatalf("timeout job = %v", job)
	}
	if res := job["result"].(map[string]any); res["error"] != "timeout" {
		t.Fatalf("timeout job result = %v", res)
	}

	// Fake helper that rejects with preconditions_failed.
	fakeSock := startFakeHelper(t, func(req []byte) []byte {
		return []byte(`{"id":"x","ok":false,"error":"preconditions_failed","message":"blocked","blockers":["pending"]}`)
	})
	// Adapter with rollback configured so local capability check passes.
	writeOpsAdapter(t, adapterDir, gameA, "fake", fmt.Sprintf(`
[adapter]
game_id = %q
server_id = "fake"

[actions.rollback]
argv = ["/bin/true"]
timeout = "2s"
`, gameA))
	if err := st.CreateServer(context.Background(), &store.Server{GameID: gameA, ServerID: "fake", Kind: "dedicated", CreatedAt: 1000}); err != nil {
		t.Fatal(err)
	}
	hsFake := newOpsHarness(t, grants, adapterDir, fakeSock, st, h)
	code, out = opsPost(t, hsFake, base, "op", `{"server_id":"fake","action":"rollback","reason":"r","confirm_phrase":"ROLLBACK"}`)
	if code != 409 || out["error"] != "preconditions_failed" || !strings.Contains(fmt.Sprint(out["blockers"]), "pending") {
		t.Fatalf("fake helper reject = %d %v", code, out)
	}
	if out["job_id"] == nil || out["job"] == nil {
		t.Fatalf("fake helper reject missing job: %v", out)
	}
}

func startFakeHelper(t *testing.T, handler func([]byte) []byte) string {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "fake.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(3 * time.Second))
				data, _ := io.ReadAll(io.LimitReader(c, 8192))
				if len(bytes.TrimSpace(data)) == 0 {
					return
				}
				resp := handler(data)
				_, _ = c.Write(append(resp, '\n'))
			}(conn)
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		<-done
	})
	return sock
}

func TestOpsIdempotencyAuditAndSSE(t *testing.T) {
	st, h, _ := seed(t)
	adapterDir := t.TempDir()
	_, counter, _, _ := defaultOpsAdapter(t, adapterDir, gameA, serverA)
	audit := &safeBuffer{}
	sock := startOpsHelper(t, adapterDir, audit)
	grants := config.Grants{
		{Login: "op", Game: gameA, Role: config.RoleOperator},
		{Login: "viewer", Game: gameA, Role: config.RoleViewer},
	}
	hs := newOpsHarness(t, grants, adapterDir, sock, st, h)
	base := "/api/v1/games/" + gameA + "/ops"

	var mu sync.Mutex
	var events []hub.Event
	sub := h.Subscribe(func(ev hub.Event) {
		if ev.Type == "ops" {
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
		}
	})
	defer h.Unsubscribe(sub)

	body := `{"server_id":"prod","action":"restart","reason":"idem","confirm_phrase":"RESTART","idempotency_key":"idem-1"}`
	code, out := opsPost(t, hs, base, "op", body)
	if code != 200 || out["ok"] != true || out["idempotent"] != false {
		t.Fatalf("first idempotent request = %d %v", code, out)
	}
	job1 := out["job"].(map[string]any)
	jobID := job1["job_id"].(string)
	code, out = opsPost(t, hs, base, "op", body)
	if code != 200 || out["idempotent"] != true {
		t.Fatalf("second idempotent request = %d %v", code, out)
	}
	job2 := out["job"].(map[string]any)
	if job2["job_id"] != jobID {
		t.Fatalf("idempotent job id = %v, want %s", job2["job_id"], jobID)
	}
	data, _ := os.ReadFile(counter)
	if len(strings.Fields(string(data))) != 1 {
		t.Fatalf("restart executed more than once: %q", data)
	}
	jobs, _ := st.ListOpsJobs(context.Background(), gameA, serverA, 20)
	if len(jobs) != 1 {
		t.Fatalf("jobs count = %d, want 1", len(jobs))
	}

	// GET job (op) and unknown/role checks.
	code, job := getJSON(hs, base+"/jobs/"+jobID, "op")
	if code != 200 || job["job_id"] != jobID || job["state"] != "succeeded" {
		t.Fatalf("GET job = %d %v", code, job)
	}
	if code, _ := getJSON(hs, base+"/jobs/"+jobID, "viewer"); code != 403 {
		t.Fatalf("viewer GET job = %d, want 403", code)
	}
	if code, _ := getJSON(hs, base+"/jobs/job_nope", "op"); code != 404 {
		t.Fatalf("unknown job = %d, want 404", code)
	}

	// SSE ops events published.
	mu.Lock()
	evCount := len(events)
	for _, ev := range events {
		if ev.GameID != gameA || ev.ServerID != serverA {
			t.Fatalf("ops event = %+v", ev)
		}
	}
	mu.Unlock()
	if evCount < 1 {
		t.Fatalf("no ops SSE events published")
	}

	// Audit rows: request + outcome ok, plus denied rows for bad action/role.
	if _, out := opsPost(t, hs, base, "op", `{"server_id":"prod","action":"nope"}`); out["error"] != "invalid_action" {
		t.Fatalf("bad action = %v", out)
	}
	if code, _ := opsPost(t, hs, base, "viewer", `{"server_id":"prod","action":"restart","reason":"x","confirm_phrase":"RESTART"}`); code != 403 {
		t.Fatalf("viewer action = %d", code)
	}
	rows, err := st.ListAuditRows(context.Background(), store.AuditFilter{GameID: gameA, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	for _, r := range rows {
		key := r.Action + ":" + r.Result
		found[key] = true
		if r.Action == "ops.request" && r.Actor != "op" {
			t.Fatalf("ops.request actor = %q", r.Actor)
		}
	}
	for _, want := range []string{"ops.request:ok", "ops.outcome:ok", "ops.action:denied"} {
		if !found[want] {
			t.Fatalf("audit missing %s; found %v", want, found)
		}
	}

	// Helper audit lines.
	auditText := audit.String()
	if !strings.Contains(auditText, "peekaboo-audit ") || !strings.Contains(auditText, `"action":"restart"`) {
		t.Fatalf("helper audit = %q", auditText)
	}
}

func TestOpsBrokenAdapterErrorsAndNav(t *testing.T) {
	st, h, _ := seed(t)
	ctx := context.Background()
	if err := st.CreateServer(ctx, &store.Server{GameID: gameB, ServerID: "stage", Kind: "dedicated", CreatedAt: 1000}); err != nil {
		t.Fatal(err)
	}
	adapterDir := t.TempDir()
	const secret = "do-not-leak-this-content"
	writeOpsAdapter(t, adapterDir, gameA, serverA, fmt.Sprintf(`
[adapter]
game_id = %q
server_id = %q
extra = %q
`, gameA, serverA, secret))
	sock := startOpsHelper(t, adapterDir, io.Discard)
	grants := config.Grants{
		{Login: "op", Game: gameA, Role: config.RoleOperator},
		{Login: "opB", Game: gameB, Role: config.RoleOperator},
	}
	hs := newOpsHarness(t, grants, adapterDir, sock, st, h)
	base := "/api/v1/games/" + gameA + "/ops"

	// A broken adapter keeps the Operations screen visible.
	_, nav := getJSON(hs, "/api/v1/nav", "op")
	found := false
	for _, g := range nav["games"].([]any) {
		gm := g.(map[string]any)
		if gm["game_id"] == gameA && strings.Contains(fmt.Sprint(gm["screens"]), "operations") {
			found = true
		}
	}
	if !found {
		t.Fatalf("nav missing operations for game with broken adapter: %v", nav)
	}
	// No adapter file means no Operations screen.
	_, navB := getJSON(hs, "/api/v1/nav", "opB")
	for _, g := range navB["games"].([]any) {
		gm := g.(map[string]any)
		if gm["game_id"] == gameB && strings.Contains(fmt.Sprint(gm["screens"]), "operations") {
			t.Fatalf("nav has operations without adapter: %v", gm["screens"])
		}
	}

	// Invalid adapter is reported with its reason, not its file contents.
	code, out := getJSON(hs, base+"?server="+serverA, "op")
	if code != 409 || out["error"] != "adapter_invalid" {
		t.Fatalf("broken adapter ops = %d %v", code, out)
	}
	msg := fmt.Sprint(out["message"])
	if msg == "" || !strings.Contains(msg, "unknown key") || strings.Contains(msg, secret) {
		t.Fatalf("adapter_invalid message = %q", msg)
	}
	// Choosing a server without an explicit id surfaces the broken adapter error.
	if code, out := getJSON(hs, base, "op"); code != 409 || out["error"] != "adapter_invalid" {
		t.Fatalf("GET ops default broken = %d %v", code, out)
	}

	// Untrusted (group-writable) adapter is reported separately.
	writeOpsAdapter(t, adapterDir, gameA, serverA, fmt.Sprintf(`
[adapter]
game_id = %q
server_id = %q
`, gameA, serverA))
	p := filepath.Join(adapterDir, gameA+"."+serverA+".toml")
	if err := os.Chmod(p, 0o664); err != nil {
		t.Fatal(err)
	}
	code, out = getJSON(hs, base+"?server="+serverA, "op")
	if code != 409 || out["error"] != "adapter_untrusted" || !strings.Contains(fmt.Sprint(out["message"]), "writable") {
		t.Fatalf("untrusted adapter ops = %d %v", code, out)
	}
	code, out = opsPost(t, hs, base+"/preview", "op", `{"server_id":"prod","action":"restart"}`)
	if code != 409 || out["error"] != "adapter_untrusted" {
		t.Fatalf("untrusted adapter preview = %d %v", code, out)
	}

	// A working adapter on another dedicated server is preferred.
	if err := st.CreateServer(ctx, &store.Server{GameID: gameA, ServerID: "working", Kind: "dedicated", CreatedAt: 1000}); err != nil {
		t.Fatal(err)
	}
	writeOpsAdapter(t, adapterDir, gameA, "working", fmt.Sprintf(`
[adapter]
game_id = %q
server_id = "working"
`, gameA))
	if code, out := getJSON(hs, base, "op"); code != 200 || out["server_id"] != "working" {
		t.Fatalf("GET ops prefers working adapter = %d %v", code, out)
	}
}

func TestOpsNavScreenWithAdapter(t *testing.T) {
	st, h, _ := seed(t)
	adapterDir := t.TempDir()
	defaultOpsAdapter(t, adapterDir, gameA, serverA)
	sock := startOpsHelper(t, adapterDir, io.Discard)
	grants := config.Grants{
		{Login: "viewer", Game: gameA, Role: config.RoleViewer},
		{Login: "op", Game: gameA, Role: config.RoleOperator},
	}
	hs := newOpsHarness(t, grants, adapterDir, sock, st, h)
	_, nav := getJSON(hs, "/api/v1/nav", "op")
	for _, g := range nav["games"].([]any) {
		gm := g.(map[string]any)
		screens := fmt.Sprint(gm["screens"])
		if strings.Contains(screens, "operations") && !strings.HasSuffix(screens, "operations audit]") {
			t.Fatalf("operator screens = %s", screens)
		}
	}
	_, navV := getJSON(hs, "/api/v1/nav", "viewer")
	for _, g := range navV["games"].([]any) {
		gm := g.(map[string]any)
		if strings.Contains(fmt.Sprint(gm["screens"]), "operations") {
			t.Fatalf("viewer screens contain operations: %v", gm["screens"])
		}
	}
}

func TestOpsHoldFallbackOldHelperAndInvisibleFolder(t *testing.T) {
	st, h, _ := seed(t)
	adapterDir := t.TempDir()
	missingDir := filepath.Join(t.TempDir(), "not-visible")
	writeOpsAdapter(t, adapterDir, gameA, serverA, fmt.Sprintf(`
[adapter]
game_id = %q
server_id = %q
hold_file = %q
native_lock = %q

[actions.restart]
argv = ["/bin/true"]
timeout = "2s"
needs_hold = true
`, gameA, serverA, filepath.Join(missingDir, "hold"), filepath.Join(missingDir, "lock")))
	oldSocket := startFakeHelper(t, func(req []byte) []byte {
		if bytes.Contains(req, []byte(`"action":"status"`)) {
			return []byte(`{"id":"x","ok":false,"action":"status","error":"unknown_action","message":"unknown action"}`)
		}
		return []byte(`{"id":"x","ok":true,"result":{"duration_ms":0}}`)
	})
	grants := config.Grants{{Login: "op", Game: gameA, Role: config.RoleOperator}}
	hs := newOpsHarness(t, grants, adapterDir, oldSocket, st, h)
	base := "/api/v1/games/" + gameA + "/ops"

	code, out := getJSON(hs, base+"?server=prod", "op")
	if code != 200 || out["hold"] != nil || out["hold_unknown"] != true {
		t.Fatalf("GET ops old helper invisible folder = %d %v", code, out)
	}
	// Preview must not claim "hold not set" when it cannot see the folder.
	code, out = opsPost(t, hs, base+"/preview", "op", `{"server_id":"prod","action":"restart"}`)
	if code != 200 || !strings.Contains(fmt.Sprint(out["blockers"]), "hold_unknown") || strings.Contains(fmt.Sprint(out["blockers"]), "hold_not_set") {
		t.Fatalf("preview old helper invisible folder = %d %v", code, out)
	}
	// When the folder exists and the hold file is missing, local fallback says false.
	if err := os.Mkdir(missingDir, 0o755); err != nil {
		t.Fatal(err)
	}
	code, out = getJSON(hs, base+"?server=prod", "op")
	if code != 200 || out["hold"] != false || out["hold_unknown"] == true {
		t.Fatalf("GET ops old helper visible empty folder = %d %v", code, out)
	}
}
