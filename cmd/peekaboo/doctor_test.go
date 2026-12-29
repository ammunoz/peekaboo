package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDoctorMinimalGameClean(t *testing.T) {
	dir := filepath.Join("..", "..", "examples", "minimal-game")
	var out, errBuf bytes.Buffer
	code := doctorRun([]string{"--project", dir}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("doctor exit = %d, want 0; out=%s err=%s", code, out.String(), errBuf.String())
	}
	if !strings.Contains(out.String(), "ok: no findings") {
		t.Fatalf("text output = %q", out.String())
	}
	out.Reset()
	code = doctorRun([]string{"--project", dir, "--json"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("doctor --json exit = %d", code)
	}
	var rep DoctorReport
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatalf("json: %v (%s)", err, out.String())
	}
	if !rep.OK || len(rep.Findings) != 0 {
		t.Fatalf("report = %+v", rep)
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestDoctorMissingAndInvalidManifest(t *testing.T) {
	// Missing manifest -> PB001, exit 1.
	empty := t.TempDir()
	var out, errBuf bytes.Buffer
	code := doctorRun([]string{"--project", empty, "--json"}, &out, &errBuf)
	if code != 1 {
		t.Fatalf("missing manifest exit = %d, want 1", code)
	}
	var rep DoctorReport
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	if len(rep.Findings) != 1 || rep.Findings[0].ID != "PB001" {
		t.Fatalf("findings = %+v", rep.Findings)
	}

	// Broken copy: invalid game_id -> PB002 with pointer, exit 1.
	broken := t.TempDir()
	writeFile(t, filepath.Join(broken, "peekaboo.json"), `{"manifest_version":1,"game_id":"Bad_ID","display_name":"Broken"}`)
	out.Reset()
	code = doctorRun([]string{"--project", broken, "--json"}, &out, &errBuf)
	if code != 1 {
		t.Fatalf("broken manifest exit = %d, want 1", code)
	}
	rep = DoctorReport{}
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	if len(rep.Findings) == 0 {
		t.Fatal("expected findings")
	}
	f := rep.Findings[0]
	if f.ID != "PB002" || f.Pointer == "" || !strings.Contains(f.Message, f.Pointer) {
		t.Fatalf("broken finding = %+v", f)
	}

	// Invalid JSON -> PB002 as well.
	inval := t.TempDir()
	writeFile(t, filepath.Join(inval, "peekaboo.json"), `{not json`)
	out.Reset()
	if code := doctorRun([]string{"--project", inval}, &out, &errBuf); code != 1 {
		t.Fatalf("invalid json exit = %d, want 1", code)
	}
	if !strings.Contains(out.String(), "PB002") {
		t.Fatalf("text output = %q", out.String())
	}
}

func TestDoctorOptionalKeyAndService(t *testing.T) {
	proj := t.TempDir()
	src, err := os.ReadFile(filepath.Join("..", "..", "examples", "minimal-game", "peekaboo.json"))
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(proj, "peekaboo.json"), string(src))

	// Good key file.
	keyPath := filepath.Join(proj, "key.json")
	writeFile(t, keyPath, `{"key_id":"k1","secret":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"}`)
	var out, errBuf bytes.Buffer
	if code := doctorRun([]string{"--project", proj, "--key", keyPath}, &out, &errBuf); code != 0 {
		t.Fatalf("good key exit = %d: %s", code, out.String())
	}
	// Bad key file.
	badKey := filepath.Join(proj, "badkey.json")
	writeFile(t, badKey, `{"key_id":"k1","secret":"short"}`)
	out.Reset()
	if code := doctorRun([]string{"--project", proj, "--key", badKey}, &out, &errBuf); code != 1 {
		t.Fatalf("bad key exit = %d, want 1", code)
	}
	if !strings.Contains(out.String(), "PB003") {
		t.Fatalf("output = %q", out.String())
	}

	// Reachable service.
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(200)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer ts.Close()
	out.Reset()
	if code := doctorRun([]string{"--project", proj, "--service-url", ts.URL}, &out, &errBuf); code != 0 {
		t.Fatalf("reachable service exit = %d: %s", code, out.String())
	}
	// Unreachable / unhealthy service.
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(503)
	}))
	defer bad.Close()
	out.Reset()
	if code := doctorRun([]string{"--project", proj, "--service-url", bad.URL}, &out, &errBuf); code != 1 {
		t.Fatalf("unhealthy service exit = %d, want 1", code)
	}
	if !strings.Contains(out.String(), "PB004") {
		t.Fatalf("output = %q", out.String())
	}
}

func TestDoctorToolError(t *testing.T) {
	var out, errBuf bytes.Buffer
	if code := doctorRun([]string{"--project", filepath.Join(t.TempDir(), "does-not-exist")}, &out, &errBuf); code != 2 {
		t.Fatalf("missing project dir exit = %d, want 2", code)
	}
	if code := doctorRun([]string{}, &out, &errBuf); code != 2 {
		t.Fatalf("missing flag exit = %d, want 2", code)
	}
}
