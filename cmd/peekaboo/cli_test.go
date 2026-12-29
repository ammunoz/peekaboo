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
