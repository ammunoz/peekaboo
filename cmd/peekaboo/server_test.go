package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	_ "modernc.org/sqlite"

	"github.com/ammunoz/peekaboo/internal/store"
)

func runServerCLIQuiet(args ...string) (int, map[string]any, string, string, error) {
	var out, errBuf bytes.Buffer
	code := serverCmd(context.Background(), args, &out, &errBuf)
	var obj map[string]any
	if strings.TrimSpace(out.String()) != "" {
		dec := json.NewDecoder(bytes.NewReader(out.Bytes()))
		if err := dec.Decode(&obj); err != nil {
			return code, nil, out.String(), errBuf.String(), err
		}
		if dec.More() {
			return code, obj, out.String(), errBuf.String(), errors.New("more than one JSON value")
		}
	}
	return code, obj, out.String(), errBuf.String(), nil
}

func runServerCLI(t *testing.T, args ...string) (int, map[string]any, string, string) {
	t.Helper()
	var out, errBuf bytes.Buffer
	code := serverCmd(context.Background(), args, &out, &errBuf)
	var obj map[string]any
	if strings.TrimSpace(out.String()) != "" {
		dec := json.NewDecoder(bytes.NewReader(out.Bytes()))
		if err := dec.Decode(&obj); err != nil {
			t.Fatalf("server %v stdout is not JSON: %v: %q", args, err, out.String())
		}
		if dec.More() {
			t.Fatalf("server %v printed more than one JSON value: %q", args, out.String())
		}
	}
	return code, obj, out.String(), errBuf.String()
}

func TestServerAddIfMissing(t *testing.T) {
	ctx := context.Background()
	db := filepath.Join(t.TempDir(), "cli.db")
	addGameCLI(t, db)
	keyOut := filepath.Join(t.TempDir(), "keys", "my-game.prod-1.json")

	code, created, rawCreated, stderr := runServerCLI(t, "add",
		"--game", "minimal-game", "--id", "prod-1", "--kind", "dedicated",
		"--if-missing", "--key-out", keyOut, "--db", db)
	if code != 0 {
		t.Fatalf("first --if-missing add exit = %d: %s", code, stderr)
	}
	if created["created"] != true || created["game_id"] != "minimal-game" ||
		created["server_id"] != "prod-1" || created["kind"] != "dedicated" ||
		created["key_id"] == "" || created["secret"] == "" || created["key_file"] != keyOut {
		t.Fatalf("first --if-missing output = %+v", created)
	}
	oldKeyID := created["key_id"].(string)
	oldSecret := created["secret"].(string)
	if !strings.Contains(rawCreated, oldSecret) {
		t.Fatalf("create did not print secret: %q", rawCreated)
	}

	// Remove alert rules to simulate a half-finished registration.
	raw, err := sql.Open("sqlite", "file:"+db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(ctx,
		`DELETE FROM alert_rules WHERE game_id = ? AND server_id = ?`, "minimal-game", "prod-1"); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	secondKeyOut := filepath.Join(t.TempDir(), "should-not-exist.json")
	code, existing, rawExisting, stderr := runServerCLI(t, "add",
		"--game", "minimal-game", "--id", "prod-1", "--kind", "dedicated",
		"--if-missing", "--key-out", secondKeyOut, "--db", db)
	if code != 0 {
		t.Fatalf("second --if-missing add exit = %d: %s", code, stderr)
	}
	if existing["created"] != false || existing["game_id"] != "minimal-game" ||
		existing["server_id"] != "prod-1" || existing["kind"] != "dedicated" {
		t.Fatalf("second --if-missing output = %+v", existing)
	}
	for _, forbidden := range []string{"key_id", "secret", "key_file"} {
		if _, ok := existing[forbidden]; ok {
			t.Fatalf("existing output includes %s: %+v", forbidden, existing)
		}
	}
	if strings.Contains(rawExisting, oldSecret) || strings.Contains(rawExisting, oldKeyID) {
		t.Fatalf("existing output leaked key material: %q", rawExisting)
	}
	if _, err := os.Stat(secondKeyOut); !os.IsNotExist(err) {
		t.Fatalf("existing server wrote key file: %v", err)
	}

	st, err := store.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := st.GetServer(ctx, "minimal-game", "prod-1")
	if err != nil {
		st.Close()
		t.Fatal(err)
	}
	if stored.KeyID != oldKeyID || stored.KeySecret != oldSecret || stored.Kind != "dedicated" {
		st.Close()
		t.Fatalf("existing server key changed: %+v", stored)
	}
	rules, err := st.ListAlertRules(ctx, "minimal-game", "prod-1")
	st.Close()
	if err != nil {
		t.Fatal(err)
	}
	if len(rules) != len(store.DefaultAlertRulesFor("dedicated")) {
		t.Fatalf("alert rules after heal = %d, want %d", len(rules), len(store.DefaultAlertRulesFor("dedicated")))
	}

	// A different kind is an error naming both kinds, and changes nothing.
	code, obj, rawOther, stderr := runServerCLI(t, "add",
		"--game", "minimal-game", "--id", "prod-1", "--kind", "client", "--if-missing", "--db", db)
	if code != 1 {
		t.Fatalf("different kind exit = %d, want 1", code)
	}
	if obj != nil || rawOther != "" {
		t.Fatalf("different kind printed JSON: %q", rawOther)
	}
	if !strings.Contains(stderr, "dedicated") || !strings.Contains(stderr, "client") {
		t.Fatalf("different kind stderr = %q, want both kinds", stderr)
	}

	// Without --if-missing a duplicate still fails.
	code, _, _, _ = runServerCLI(t, "add",
		"--game", "minimal-game", "--id", "prod-1", "--kind", "dedicated", "--db", db)
	if code != 1 {
		t.Fatalf("plain duplicate add exit = %d, want 1", code)
	}

	// Unknown server kind is rejected as usage/bad input.
	code, _, _, _ = runServerCLI(t, "add",
		"--game", "minimal-game", "--id", "prod-2", "--kind", "bogus", "--db", db)
	if code != 1 {
		t.Fatalf("bad kind exit = %d, want 1", code)
	}
}

func TestServerAddIfMissingConcurrent(t *testing.T) {
	db := filepath.Join(t.TempDir(), "cli.db")
	addGameCLI(t, db)

	type outcome struct {
		code int
		obj  map[string]any
		err  string
	}
	results := make([]outcome, 2)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			code, obj, _, stderr, perr := runServerCLIQuiet("add",
				"--game", "minimal-game", "--id", "prod-1", "--kind", "dedicated",
				"--if-missing", "--db", db)
			if perr != nil {
				stderr += " parse: " + perr.Error()
			}
			results[i] = outcome{code: code, obj: obj, err: stderr}
		}(i)
	}
	close(start)
	wg.Wait()

	createdCount := 0
	var createdKeyID, createdSecret string
	for i, res := range results {
		if res.code != 0 {
			t.Fatalf("goroutine %d exit = %d: %s", i, res.code, res.err)
		}
		if res.obj["created"] == true {
			createdCount++
			createdKeyID = res.obj["key_id"].(string)
			createdSecret = res.obj["secret"].(string)
		} else if _, ok := res.obj["secret"]; ok {
			t.Fatalf("goroutine %d existing result leaked secret: %+v", i, res.obj)
		}
	}
	if createdCount != 1 {
		t.Fatalf("created count = %d, want 1; results = %+v", createdCount, results)
	}
	st, err := store.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	stored, err := st.GetServer(context.Background(), "minimal-game", "prod-1")
	if err != nil {
		t.Fatal(err)
	}
	if stored.KeyID != createdKeyID || stored.KeySecret != createdSecret {
		t.Fatalf("stored key = %+v, created key = %s/%s", stored, createdKeyID, createdSecret)
	}
}

func TestServerRotateKey(t *testing.T) {
	ctx := context.Background()
	db := filepath.Join(t.TempDir(), "cli.db")
	addGameCLI(t, db)
	oldKeyOut := filepath.Join(t.TempDir(), "old.json")
	code, added, _, stderr := runServerCLI(t, "add",
		"--game", "minimal-game", "--id", "prod-1", "--kind", "dedicated",
		"--key-out", oldKeyOut, "--db", db)
	if code != 0 {
		t.Fatalf("add exit = %d: %s", code, stderr)
	}
	oldKeyID := added["key_id"].(string)
	oldSecret := added["secret"].(string)

	// Existing key file with different mode/content; rotate must replace atomically at 0600.
	keyOut := filepath.Join(t.TempDir(), "keys", "new.json")
	if err := os.MkdirAll(filepath.Dir(keyOut), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyOut, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, rotated, rawRotated, stderr := runServerCLI(t, "rotate-key",
		"--game", "minimal-game", "--id", "prod-1", "--key-out", keyOut, "--db", db)
	if code != 0 {
		t.Fatalf("rotate-key exit = %d: %s", code, stderr)
	}
	if rotated["game_id"] != "minimal-game" || rotated["server_id"] != "prod-1" ||
		rotated["kind"] != "dedicated" || rotated["key_file"] != keyOut {
		t.Fatalf("rotate-key output = %+v", rotated)
	}
	newKeyID, _ := rotated["key_id"].(string)
	newSecret, _ := rotated["secret"].(string)
	if newKeyID == "" || newSecret == "" || newKeyID == oldKeyID || newSecret == oldSecret {
		t.Fatalf("rotate-key did not produce a new key: %+v", rotated)
	}
	if strings.Contains(rawRotated, oldSecret) {
		t.Fatalf("rotate-key output contains old secret: %q", rawRotated)
	}
	fileRaw, err := os.ReadFile(keyOut)
	if err != nil {
		t.Fatal(err)
	}
	var keyDoc map[string]string
	if err := json.Unmarshal(fileRaw, &keyDoc); err != nil ||
		keyDoc["key_id"] != newKeyID || keyDoc["secret"] != newSecret {
		t.Fatalf("rotated key file = %s (%v)", fileRaw, err)
	}
	info, err := os.Stat(keyOut)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("rotated key file mode = %o, want 600", info.Mode().Perm())
	}

	// Rotating through a symlink replaces the link, not its target.
	target := filepath.Join(t.TempDir(), "target.json")
	if err := os.WriteFile(target, []byte("sentinel"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "link.json")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	code, rotatedLink, _, stderr := runServerCLI(t, "rotate-key",
		"--game", "minimal-game", "--id", "prod-1", "--key-out", link, "--db", db)
	if code != 0 {
		t.Fatalf("rotate-key symlink exit = %d: %s", code, stderr)
	}
	targetRaw, err := os.ReadFile(target)
	if err != nil || string(targetRaw) != "sentinel" {
		t.Fatalf("symlink target changed: %q (%v)", targetRaw, err)
	}
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("key path is still a symlink after rotate: %v, %v", fi, err)
	}
	linkRaw, err := os.ReadFile(link)
	if err != nil {
		t.Fatal(err)
	}
	var linkDoc map[string]string
	if err := json.Unmarshal(linkRaw, &linkDoc); err != nil ||
		linkDoc["key_id"] != rotatedLink["key_id"] || linkDoc["secret"] != rotatedLink["secret"] {
		t.Fatalf("symlink key file = %s (%v)", linkRaw, err)
	}

	// The latest key is stored; old keys fail lookup.
	st, err := store.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	latestKeyID := linkDoc["key_id"]
	latestSecret := linkDoc["secret"]
	if _, err := st.GetServerByKeyID(ctx, "minimal-game", oldKeyID); !errors.Is(err, store.ErrNotFound) {
		st.Close()
		t.Fatalf("old key lookup after rotate = %v, want ErrNotFound", err)
	}
	if _, err := st.GetServerByKeyID(ctx, "minimal-game", newKeyID); !errors.Is(err, store.ErrNotFound) {
		st.Close()
		t.Fatalf("previous rotated key lookup = %v, want ErrNotFound", err)
	}
	got, err := st.GetServerByKeyID(ctx, "minimal-game", latestKeyID)
	st.Close()
	if err != nil {
		t.Fatalf("new key lookup: %v", err)
	}
	if got.KeySecret != latestSecret || got.KeyID != latestKeyID {
		t.Fatalf("stored server = %+v", got)
	}
}

func TestServerRotateKeyFailureAndUnknown(t *testing.T) {
	ctx := context.Background()
	db := filepath.Join(t.TempDir(), "cli.db")
	addGameCLI(t, db)
	code, added, _, stderr := runServerCLI(t, "add",
		"--game", "minimal-game", "--id", "prod-1", "--kind", "dedicated", "--db", db)
	if code != 0 {
		t.Fatalf("add exit = %d: %s", code, stderr)
	}
	oldKeyID := added["key_id"].(string)
	oldSecret := added["secret"].(string)

	// Make the UPDATE fail after the new key file has been written.
	raw, err := sql.Open("sqlite", "file:"+db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(ctx, `
		CREATE TRIGGER block_rotate BEFORE UPDATE OF key_id ON servers
		BEGIN SELECT RAISE(ABORT, 'blocked'); END`); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	keyOut := filepath.Join(t.TempDir(), "new.json")
	code, obj, rawOut, stderr := runServerCLI(t, "rotate-key",
		"--game", "minimal-game", "--id", "prod-1", "--key-out", keyOut, "--db", db)
	if code != 1 {
		t.Fatalf("failed rotate exit = %d, want 1", code)
	}
	if obj != nil || rawOut != "" {
		t.Fatalf("failed rotate printed JSON: %q", rawOut)
	}
	if !strings.Contains(stderr, "blocked") {
		t.Fatalf("failed rotate stderr = %q", stderr)
	}
	if _, err := os.Stat(keyOut); !os.IsNotExist(err) {
		t.Fatalf("new key file remains after failed store update: %v", err)
	}
	st, err := store.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	got, err := st.GetServerByKeyID(ctx, "minimal-game", oldKeyID)
	if err != nil || got.KeySecret != oldSecret {
		st.Close()
		t.Fatalf("old key after failed rotate = %+v, %v", got, err)
	}
	st.Close()

	// Unknown server exits 1 with a clear message and writes no key file.
	unknownOut := filepath.Join(t.TempDir(), "unknown.json")
	code, obj, rawOut, stderr = runServerCLI(t, "rotate-key",
		"--game", "minimal-game", "--id", "missing", "--key-out", unknownOut, "--db", db)
	if code != 1 || obj != nil || rawOut != "" {
		t.Fatalf("unknown rotate = exit %d obj %+v out %q", code, obj, rawOut)
	}
	if !strings.Contains(stderr, "not found") || !strings.Contains(stderr, "missing") {
		t.Fatalf("unknown rotate stderr = %q", stderr)
	}
	if _, err := os.Stat(unknownOut); !os.IsNotExist(err) {
		t.Fatalf("unknown rotate wrote key file: %v", err)
	}

	// Unknown subcommand exits 2.
	code, _, _, _ = runServerCLI(t, "frobnicate")
	if code != 2 {
		t.Fatalf("unknown server subcommand exit = %d, want 2", code)
	}
}
