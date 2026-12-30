package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ammunoz/peekaboo/internal/store"
)

func TestCLIAddCommands(t *testing.T) {
	db := filepath.Join(t.TempDir(), "cli.db")
	var out, errBuf bytes.Buffer

	// game add
	code := gameCmd(context.Background(), []string{"add", "--id", "minimal-game", "--name", "Minimal Game", "--db", db}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("game add exit = %d: %s", code, errBuf.String())
	}
	var gameOut map[string]any
	if err := json.Unmarshal(out.Bytes(), &gameOut); err != nil || gameOut["game_id"] != "minimal-game" {
		t.Fatalf("game add output = %s", out.String())
	}
	// bad game id
	out.Reset()
	if code := gameCmd(context.Background(), []string{"add", "--id", "Bad_ID", "--name", "x", "--db", db}, &out, &errBuf); code == 0 {
		t.Fatal("expected bad game id failure")
	}

	// server add with key-out
	keyOut := filepath.Join(t.TempDir(), "keys", "prod.json")
	out.Reset()
	code = serverCmd(context.Background(), []string{"add", "--game", "minimal-game", "--id", "prod", "--kind", "dedicated", "--key-out", keyOut, "--db", db}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("server add exit = %d: %s", code, errBuf.String())
	}
	var srvOut map[string]any
	if err := json.Unmarshal(out.Bytes(), &srvOut); err != nil {
		t.Fatalf("server add output: %v (%s)", err, out.String())
	}
	if srvOut["key_id"] == "" || srvOut["secret"] == "" || srvOut["server_id"] != "prod" {
		t.Fatalf("server add output = %v", srvOut)
	}
	keyRaw, err := os.ReadFile(keyOut)
	if err != nil {
		t.Fatalf("read key file: %v", err)
	}
	var keyDoc map[string]string
	if err := json.Unmarshal(keyRaw, &keyDoc); err != nil || keyDoc["key_id"] != srvOut["key_id"] || keyDoc["secret"] != srvOut["secret"] {
		t.Fatalf("key file = %s", keyRaw)
	}
	info, _ := os.Stat(keyOut)
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("key file mode = %o, want 600", info.Mode().Perm())
	}

	// manifest add from example
	manifestFile := filepath.Join("..", "..", "examples", "minimal-game", "peekaboo.json")
	out.Reset()
	errBuf.Reset()
	code = manifestCmd(context.Background(), []string{"add", "--game", "minimal-game", "--db", db, manifestFile}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("manifest add exit = %d: %s", code, errBuf.String())
	}
	var manOut map[string]any
	if err := json.Unmarshal(out.Bytes(), &manOut); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(manOut["hash"].(string), "sha256:") || manOut["inserted"] != true {
		t.Fatalf("manifest add output = %v", manOut)
	}
	// Adding same manifest again is idempotent (inserted false).
	out.Reset()
	errBuf.Reset()
	code = manifestCmd(context.Background(), []string{"add", "--game", "minimal-game", "--db", db, manifestFile}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("manifest re-add exit = %d: %s", code, errBuf.String())
	}
	manOut = map[string]any{}
	_ = json.Unmarshal(out.Bytes(), &manOut)
	if manOut["inserted"] != false {
		t.Fatalf("re-add inserted = %v", manOut["inserted"])
	}

	// Invalid manifest fails with pointer.
	badDir := t.TempDir()
	badFile := filepath.Join(badDir, "peekaboo.json")
	if err := os.WriteFile(badFile, []byte(`{"manifest_version":1,"game_id":"minimal-game"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errBuf.Reset()
	if code := manifestCmd(context.Background(), []string{"add", "--game", "minimal-game", "--db", db, badFile}, &out, &errBuf); code == 0 {
		t.Fatal("expected invalid manifest failure")
	}

	// list-servers never exposes the secret.
	out.Reset()
	code = listServersCmd(context.Background(), []string{"--db", db}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("list-servers exit = %d: %s", code, errBuf.String())
	}
	if strings.Contains(out.String(), srvOut["secret"].(string)) {
		t.Fatal("list-servers leaked secret")
	}
	var servers []map[string]any
	if err := json.Unmarshal(out.Bytes(), &servers); err != nil || len(servers) != 1 || servers[0]["server_id"] != "prod" {
		t.Fatalf("list-servers = %s", out.String())
	}

	// Verify manifest was set current and audit row written.
	st, err := store.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	g, err := st.GetGame(context.Background(), "minimal-game")
	if err != nil || g.CurrentManifestHash != manOut["hash"] {
		t.Fatalf("game current manifest = %+v, err=%v", g, err)
	}
	rows, err := st.ListAuditRows(context.Background(), store.AuditFilter{GameID: "minimal-game", Limit: 10})
	if err != nil || len(rows) == 0 || rows[0].Action != "manifest.add" {
		t.Fatalf("audit rows = %+v, err=%v", rows, err)
	}
}

func TestCLIManifestRegistersFeedbackForms(t *testing.T) {
	ctx := context.Background()
	db := filepath.Join(t.TempDir(), "cli.db")
	var out, errBuf bytes.Buffer
	if code := gameCmd(ctx, []string{"add", "--id", "minimal-game", "--name", "Minimal Game", "--db", db}, &out, &errBuf); code != 0 {
		t.Fatalf("game add exit = %d: %s", code, errBuf.String())
	}

	writeManifest := func(version int, label string) string {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join("..", "..", "examples", "minimal-game", "peekaboo.json"))
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatal(err)
		}
		m["feedback"] = []any{map[string]any{
			"id":      "post_match",
			"version": version,
			"label":   label,
			"questions": []any{
				map[string]any{"key": "fun", "type": "int", "min": 1, "max": 5},
			},
		}}
		body, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(t.TempDir(), "peekaboo.json")
		if err := os.WriteFile(path, body, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}

	firstFile := writeManifest(1, "Post-match")
	out.Reset()
	errBuf.Reset()
	code := manifestCmd(ctx, []string{"add", "--game", "minimal-game", "--db", db, firstFile}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("manifest add exit = %d: %s", code, errBuf.String())
	}
	var manOut map[string]any
	if err := json.Unmarshal(out.Bytes(), &manOut); err != nil {
		t.Fatal(err)
	}
	firstHash := manOut["hash"].(string)

	st, err := store.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	rows, err := st.ListFeedbackForms(ctx, "minimal-game")
	if err != nil || len(rows) != 1 || rows[0].FormID != "post_match" || rows[0].Version != 1 {
		t.Fatalf("forms after first add = %+v, %v", rows, err)
	}
	originalDefinition := rows[0].Definition

	// Same version with a changed label fails; the current manifest stays.
	changedFile := writeManifest(1, "Changed label")
	out.Reset()
	errBuf.Reset()
	code = manifestCmd(ctx, []string{"add", "--game", "minimal-game", "--db", db, changedFile}, &out, &errBuf)
	if code != 1 {
		t.Fatalf("conflicting manifest add exit = %d, want 1", code)
	}
	if !strings.Contains(errBuf.String(), "peekaboo manifest add:") {
		t.Fatalf("conflicting manifest stderr = %q", errBuf.String())
	}
	g, err := st.GetGame(ctx, "minimal-game")
	if err != nil || g.CurrentManifestHash != firstHash {
		t.Fatalf("current manifest after conflict = %+v, %v", g, err)
	}
	stored, err := st.GetFeedbackForm(ctx, "minimal-game", "post_match", 1)
	if err != nil || stored.Definition != originalDefinition {
		t.Fatalf("stored form after conflict = %+v, %v", stored, err)
	}

	// A new version is accepted and both versions are stored.
	secondFile := writeManifest(2, "Post-match v2")
	out.Reset()
	errBuf.Reset()
	code = manifestCmd(ctx, []string{"add", "--game", "minimal-game", "--db", db, secondFile}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("second version manifest add exit = %d: %s", code, errBuf.String())
	}
	rows, err = st.ListFeedbackForms(ctx, "minimal-game")
	if err != nil || len(rows) != 2 || rows[0].Version != 1 || rows[1].Version != 2 {
		t.Fatalf("forms after second version = %+v, %v", rows, err)
	}
}

func TestCLIVersion(t *testing.T) {
	old := version
	version = "1.2.3-test"
	t.Cleanup(func() { version = old })
	var out, errBuf bytes.Buffer
	if code := versionCmd(nil, &out, &errBuf); code != 0 {
		t.Fatalf("version exit = %d: %s", code, errBuf.String())
	}
	if got, want := out.String(), "peekaboo 1.2.3-test\n"; got != want {
		t.Fatalf("version output = %q, want %q", got, want)
	}
	out.Reset()
	errBuf.Reset()
	if code := versionCmd([]string{"extra"}, &out, &errBuf); code != 2 {
		t.Fatalf("version with args exit = %d, want 2", code)
	}
	if !strings.Contains(errBuf.String(), "usage: peekaboo version") {
		t.Fatalf("version usage = %q", errBuf.String())
	}
}
