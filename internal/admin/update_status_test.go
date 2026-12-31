package admin_test

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ammunoz/peekaboo/internal/admin"
	"github.com/ammunoz/peekaboo/internal/config"
	"github.com/ammunoz/peekaboo/web"
)

func newUpdateHarness(t *testing.T, path string) *harness {
	t.Helper()
	return newUpdateHarnessWith(t, path, filepath.Join(t.TempDir(), "backup-hook.json"), nil)
}

func newUpdateHarnessWith(t *testing.T, statusPath, hookPath string, now func() time.Time) *harness {
	t.Helper()
	st, h, _ := seed(t)
	grants := config.Grants{{Login: "viewer", Game: gameA, Role: config.RoleViewer}}
	srv := admin.New(admin.Config{
		Store: st, Hub: h, TailscaleHost: tsHost, Grants: grants, UI: web.FS(),
		Heartbeat: 30 * time.Millisecond, UpdateStatusPath: statusPath,
		BackupHookPath: hookPath, Now: now,
	})
	t.Cleanup(srv.Close)
	hs := &harness{t: t, st: st, hub: h, srv: srv, now: time.Now(), grants: grants}
	hs.ts = httptest.NewServer(srv)
	t.Cleanup(hs.ts.Close)
	return hs
}

func TestUpdateStatusEndpoint(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "status.json")
	hs := newUpdateHarness(t, path)

	// Requires authentication.
	if rec := hs.request("GET", "/api/v1/update-status", reqOpts{}); rec.Code != 401 {
		t.Fatalf("unauthenticated update-status = %d, want 401", rec.Code)
	}

	get := func() map[string]any {
		t.Helper()
		rec := hs.request("GET", "/api/v1/update-status", reqOpts{login: "viewer"})
		if rec.Code != 200 {
			t.Fatalf("update-status = %d %s", rec.Code, rec.Body.String())
		}
		return decodeJSON(t, rec)
	}

	// Missing file is normal: no updater installed.
	out := get()
	if out["status"] != "missing" {
		t.Fatalf("missing status = %v", out)
	}
	if _, has := out["result"]; has {
		t.Fatalf("missing status has result: %v", out)
	}

	// Present status exposes only the safe fields, never channel/failed digest.
	body := `{"schema":1,"channel":"ghcr.io/ammunoz/peekaboo:latest","digest":"ghcr.io/ammunoz/peekaboo@sha256:aaaa","previous_digest":"ghcr.io/ammunoz/peekaboo@sha256:bbbb","failed_digest":"ghcr.io/ammunoz/peekaboo@sha256:cccc","result":"updated","tailscale":"unchanged","host_tools":{"version":"0.2.0","commit":"4f0c2a1b3d5e","matches":true},"finished_at":"2026-12-30T03:00:00Z"}`
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	out = get()
	if out["status"] != "ok" || out["result"] != "updated" || out["digest"] != "ghcr.io/ammunoz/peekaboo@sha256:aaaa" ||
		out["previous_digest"] != "ghcr.io/ammunoz/peekaboo@sha256:bbbb" || out["finished_at"] != "2026-12-30T03:00:00Z" ||
		out["tailscale"] != "unchanged" {
		t.Fatalf("present status = %v", out)
	}
	if _, has := out["channel"]; has {
		t.Fatalf("update status leaked channel: %v", out)
	}
	if _, has := out["failed_digest"]; has {
		t.Fatalf("update status leaked failed_digest: %v", out)
	}
	ht := out["host_tools"].(map[string]any)
	if ht["version"] != "0.2.0" || ht["commit"] != "4f0c2a1b3d5e" || ht["matches"] != true {
		t.Fatalf("host_tools = %v", ht)
	}

	// matches:null is allowed (peekaboo-ctl missing or image unreadable).
	nullMatches := `{"schema":1,"result":"rolled_back","digest":"d","previous_digest":"p","finished_at":"2026-12-30T03:00:00Z","tailscale":"failed","host_tools":{"version":"","commit":"","matches":null}}`
	if err := os.WriteFile(path, []byte(nullMatches), 0o644); err != nil {
		t.Fatal(err)
	}
	out = get()
	if out["result"] != "rolled_back" || out["host_tools"].(map[string]any)["matches"] != nil {
		t.Fatalf("null matches status = %v", out)
	}

	// Host-tools mismatch is exposed as false.
	mismatch := `{"schema":1,"result":"updated","digest":"d","previous_digest":"p","finished_at":"2026-12-30T03:00:00Z","tailscale":"unchanged","host_tools":{"version":"0.1.0","commit":"old","matches":false}}`
	if err := os.WriteFile(path, []byte(mismatch), 0o644); err != nil {
		t.Fatal(err)
	}
	out = get()
	if out["host_tools"].(map[string]any)["matches"] != false {
		t.Fatalf("mismatch status = %v", out)
	}

	// Unknown result values and corrupt JSON are invalid.
	for _, bad := range []string{
		`{"schema":1,"result":"unknown","digest":"d","finished_at":"t","tailscale":"s"}`,
		`{"schema":2,"result":"updated"}`,
		`{"schema":1,"result":"updated","host_tools":{"matches":"yes"}}`,
		`not json`,
		`{"schema":1,"result":"updated"} trailing`,
	} {
		if err := os.WriteFile(path, []byte(bad), 0o644); err != nil {
			t.Fatal(err)
		}
		out = get()
		if out["status"] != "invalid" || out["error"] == "" {
			t.Fatalf("bad status %q = %v, want invalid", bad, out)
		}
		if strings.Contains(out["error"].(string), dir) {
			t.Fatalf("error leaks path: %v", out)
		}
	}

	// Symlink is rejected.
	realPath := filepath.Join(dir, "real.json")
	if err := os.WriteFile(realPath, []byte(`{"schema":1,"result":"updated"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	linkPath := filepath.Join(dir, "link.json")
	if err := os.Symlink(realPath, linkPath); err != nil {
		t.Fatal(err)
	}
	linkHs := newUpdateHarness(t, linkPath)
	rec := linkHs.request("GET", "/api/v1/update-status", reqOpts{login: "viewer"})
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"status":"invalid"`) || !strings.Contains(rec.Body.String(), "symlink") {
		t.Fatalf("symlink update-status = %d %s", rec.Code, rec.Body.String())
	}

	// Oversized file is rejected without reading it all.
	bigPath := filepath.Join(dir, "big.json")
	big := `{"schema":1,"result":"updated","digest":"` + strings.Repeat("a", 70*1024) + `"}`
	if err := os.WriteFile(bigPath, []byte(big), 0o644); err != nil {
		t.Fatal(err)
	}
	bigHs := newUpdateHarness(t, bigPath)
	rec = bigHs.request("GET", "/api/v1/update-status", reqOpts{login: "viewer"})
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"status":"invalid"`) || !strings.Contains(rec.Body.String(), "too large") {
		t.Fatalf("oversized update-status = %d %s", rec.Code, rec.Body.String())
	}

	// A directory is not a regular file.
	dirPath := filepath.Join(dir, "status-dir")
	if err := os.Mkdir(dirPath, 0o755); err != nil {
		t.Fatal(err)
	}
	dirHs := newUpdateHarness(t, dirPath)
	rec = dirHs.request("GET", "/api/v1/update-status", reqOpts{login: "viewer"})
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"status":"invalid"`) {
		t.Fatalf("directory update-status = %d %s", rec.Code, rec.Body.String())
	}
}

func TestBackupHookStatusEndpoint(t *testing.T) {
	dir := t.TempDir()
	statusPath := filepath.Join(dir, "status.json")
	hookPath := filepath.Join(dir, "backup-hook.json")
	base := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	clock := base
	hs := newUpdateHarnessWith(t, statusPath, hookPath, func() time.Time { return clock })

	// Requires authentication.
	if rec := hs.request("GET", "/api/v1/update-status", reqOpts{}); rec.Code != 401 {
		t.Fatalf("unauthenticated update-status = %d, want 401", rec.Code)
	}

	get := func() map[string]any {
		t.Helper()
		rec := hs.request("GET", "/api/v1/update-status", reqOpts{login: "viewer"})
		if rec.Code != 200 {
			t.Fatalf("update-status = %d %s", rec.Code, rec.Body.String())
		}
		return decodeJSON(t, rec)
	}
	hook := func() map[string]any {
		t.Helper()
		out := get()
		h, ok := out["backup_hook"].(map[string]any)
		if !ok {
			t.Fatalf("backup_hook missing or not an object: %v", out)
		}
		return h
	}
	writeHook := func(body string) {
		t.Helper()
		if err := os.WriteFile(hookPath, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Missing hook file: opt-in not installed. The updater part still reports missing.
	out := get()
	if out["status"] != "missing" {
		t.Fatalf("updater status = %v", out)
	}
	h := out["backup_hook"].(map[string]any)
	if h["status"] != "missing" || h["stale"] != false {
		t.Fatalf("missing backup_hook = %v", h)
	}
	for _, key := range []string{"result", "archive", "last_success_at", "finished_at", "message", "error"} {
		if _, has := h[key]; has {
			t.Fatalf("missing backup_hook has %s: %v", key, h)
		}
	}

	// Ok results for all allowed values, with extra fields ignored and never leaked.
	for _, result := range []string{"delivered", "unchanged", "failed", "error"} {
		writeHook(`{"schema":1,"result":"` + result + `","archive":"peekaboo-2026-12-31.db.zst",` +
			`"last_success_at":"2026-12-31T10:00:00Z","finished_at":"2026-12-31T12:00:00Z",` +
			`"message":"done","private":"secret","path":"/secret/path"}`)
		out = get()
		h = out["backup_hook"].(map[string]any)
		if h["status"] != "ok" || h["result"] != result || h["stale"] != false {
			t.Fatalf("result %s backup_hook = %v", result, h)
		}
		if h["archive"] != "peekaboo-2026-12-31.db.zst" || h["last_success_at"] != "2026-12-31T10:00:00Z" ||
			h["finished_at"] != "2026-12-31T12:00:00Z" || h["message"] != "done" {
			t.Fatalf("result %s fields = %v", result, h)
		}
		for _, key := range []string{"private", "path", "error"} {
			if _, has := h[key]; has {
				t.Fatalf("result %s backup_hook leaked %s: %v", result, key, h)
			}
		}
	}

	// Only schema and result are required; empty fields are omitted.
	writeHook(`{"schema":1,"result":"delivered"}`)
	h = hook()
	if h["status"] != "ok" || h["result"] != "delivered" || h["stale"] != true {
		t.Fatalf("minimal backup_hook = %v", h)
	}
	for _, key := range []string{"archive", "last_success_at", "finished_at", "message", "error"} {
		if _, has := h[key]; has {
			t.Fatalf("minimal backup_hook has %s: %v", key, h)
		}
	}

	// Stale rule: empty last_success_at is stale; 35 h and exactly 36 h are fresh; 37 h is stale.
	staleCases := []struct {
		lastSuccess string
		wantStale   bool
	}{
		{"", true},
		{"2026-12-31T10:00:00Z", false}, // 2 h
		{"2026-12-30T12:00:00Z", false}, // exactly 36 h is not older
		{"2026-12-30T01:00:00Z", false}, // 35 h
		{"2026-12-29T23:00:00Z", true},  // 37 h
	}
	for _, tc := range staleCases {
		writeHook(`{"schema":1,"result":"delivered","last_success_at":"` + tc.lastSuccess + `"}`)
		h = hook()
		if h["stale"] != tc.wantStale {
			t.Fatalf("last_success_at %q stale = %v, want %v (%v)", tc.lastSuccess, h["stale"], tc.wantStale, h)
		}
	}

	// Invalid contents.
	for _, bad := range []string{
		`{"schema":1,"result":"unknown"}`,
		`{"schema":2,"result":"delivered"}`,
		`{"schema":1,"result":"delivered","last_success_at":"not-a-time"}`,
		`{"schema":1,"result":"delivered","finished_at":"not-a-time"}`,
		`{"schema":1,"result":"delivered"} trailing`,
		`{"schema":1,"result":"delivered","message":"` + strings.Repeat("a", 600) + `"}`,
		`not json`,
	} {
		writeHook(bad)
		h = hook()
		if h["status"] != "invalid" || h["stale"] != false || h["error"] == "" {
			t.Fatalf("bad backup hook %q = %v, want invalid", bad, h)
		}
		if _, has := h["result"]; has {
			t.Fatalf("invalid backup_hook has result: %v", h)
		}
		if strings.Contains(h["error"].(string), dir) {
			t.Fatalf("backup hook error leaks path: %v", h)
		}
	}

	// Oversized file.
	bigPath := filepath.Join(dir, "big-hook.json")
	big := `{"schema":1,"result":"delivered","message":"` + strings.Repeat("a", 70*1024) + `"}`
	if err := os.WriteFile(bigPath, []byte(big), 0o644); err != nil {
		t.Fatal(err)
	}
	bigHs := newUpdateHarnessWith(t, statusPath, bigPath, nil)
	rec := bigHs.request("GET", "/api/v1/update-status", reqOpts{login: "viewer"})
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"status":"invalid"`) ||
		!strings.Contains(rec.Body.String(), "too large") {
		t.Fatalf("oversized backup hook = %d %s", rec.Code, rec.Body.String())
	}

	// Symlink is rejected.
	realHook := filepath.Join(dir, "real-hook.json")
	if err := os.WriteFile(realHook, []byte(`{"schema":1,"result":"delivered"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	linkPath := filepath.Join(dir, "link-hook.json")
	if err := os.Symlink(realHook, linkPath); err != nil {
		t.Fatal(err)
	}
	linkHs := newUpdateHarnessWith(t, statusPath, linkPath, nil)
	rec = linkHs.request("GET", "/api/v1/update-status", reqOpts{login: "viewer"})
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"status":"invalid"`) ||
		!strings.Contains(rec.Body.String(), "symlink") {
		t.Fatalf("symlink backup hook = %d %s", rec.Code, rec.Body.String())
	}

	// A directory is not a regular file.
	dirHook := filepath.Join(dir, "hook-dir")
	if err := os.Mkdir(dirHook, 0o755); err != nil {
		t.Fatal(err)
	}
	dirHs := newUpdateHarnessWith(t, statusPath, dirHook, nil)
	rec = dirHs.request("GET", "/api/v1/update-status", reqOpts{login: "viewer"})
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"status":"invalid"`) {
		t.Fatalf("directory backup hook = %d %s", rec.Code, rec.Body.String())
	}

	// The backup section appears even when the updater file is missing.
	writeHook(`{"schema":1,"result":"unchanged","last_success_at":"2026-12-31T10:00:00Z"}`)
	out = get()
	if out["status"] != "missing" {
		t.Fatalf("updater status with hook = %v", out)
	}
	if h = out["backup_hook"].(map[string]any); h["status"] != "ok" || h["result"] != "unchanged" {
		t.Fatalf("backup_hook with missing updater = %v", h)
	}
}
