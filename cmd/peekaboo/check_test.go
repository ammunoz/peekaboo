package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	_ "modernc.org/sqlite"

	"github.com/ammunoz/peekaboo/internal/backup"
	"github.com/ammunoz/peekaboo/internal/manifest"
	"github.com/ammunoz/peekaboo/internal/store"
)

func exampleManifestPath() string {
	return filepath.Join("..", "..", "examples", "minimal-game", "peekaboo.json")
}

func runCheck(t *testing.T, db, stdin string, extra ...string) (int, map[string]any, string, string) {
	t.Helper()
	args := []string{"check", "--game", "minimal-game", "--db", db, "--json"}
	args = append(args, extra...)
	var out, errBuf bytes.Buffer
	code := manifestCmdWithStdin(context.Background(), args, strings.NewReader(stdin), &out, &errBuf)
	var obj map[string]any
	if strings.TrimSpace(out.String()) != "" {
		dec := json.NewDecoder(bytes.NewReader(out.Bytes()))
		if err := dec.Decode(&obj); err != nil {
			t.Fatalf("check stdout is not JSON: %v: %q", err, out.String())
		}
		if dec.More() {
			t.Fatalf("check printed more than one JSON value: %q", out.String())
		}
	}
	return code, obj, out.String(), errBuf.String()
}

func addGameCLI(t *testing.T, db string) {
	t.Helper()
	var out, errBuf bytes.Buffer
	if code := gameCmd(context.Background(), []string{"add", "--id", "minimal-game", "--name", "Minimal Game", "--db", db}, &out, &errBuf); code != 0 {
		t.Fatalf("game add exit = %d: %s", code, errBuf.String())
	}
}

func addManifestCLI(t *testing.T, db, file string) string {
	t.Helper()
	var out, errBuf bytes.Buffer
	if code := manifestCmd(context.Background(), []string{"add", "--game", "minimal-game", "--db", db, file}, &out, &errBuf); code != 0 {
		t.Fatalf("manifest add exit = %d: %s", code, errBuf.String())
	}
	var res map[string]any
	if err := json.Unmarshal(out.Bytes(), &res); err != nil {
		t.Fatalf("manifest add output: %v (%q)", err, out.String())
	}
	return res["hash"].(string)
}

func modifiedManifestFile(t *testing.T, mutate func(map[string]any)) string {
	t.Helper()
	raw, err := os.ReadFile(exampleManifestPath())
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	mutate(m)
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

func entryStatus(t *testing.T, obj map[string]any, key, id string, version any) string {
	t.Helper()
	list, ok := obj[key].([]any)
	if !ok {
		t.Fatalf("%s = %#v, want array", key, obj[key])
	}
	for _, item := range list {
		m := item.(map[string]any)
		if m["id"] == id {
			if key == "forms" {
				if m["version"] != version {
					continue
				}
			} else if m["rules_version"] != version {
				continue
			}
			return m["status"].(string)
		}
	}
	t.Fatalf("%s entry id=%q version=%v not found in %#v", key, id, version, list)
	return ""
}

func TestVersionJSON(t *testing.T) {
	oldVersion, oldCommit := version, commit
	version, commit = "0.2.0", "abc123def456"
	t.Cleanup(func() { version, commit = oldVersion, oldCommit })
	var out, errBuf bytes.Buffer
	if code := versionCmd([]string{"--json"}, &out, &errBuf); code != 0 {
		t.Fatalf("version --json exit = %d: %s", code, errBuf.String())
	}
	var got struct {
		Version         string `json:"version"`
		Commit          string `json:"commit"`
		DatabaseVersion int    `json:"database_version"`
	}
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("version --json output: %v (%q)", err, out.String())
	}
	if got.Version != "0.2.0" || got.Commit != "abc123def456" || got.DatabaseVersion != store.MaxMigrationVersion() {
		t.Fatalf("version --json = %+v, want version/commit/database_version=%d", got, store.MaxMigrationVersion())
	}
}

func TestManifestCheckReadyMissingAndUnknownGame(t *testing.T) {
	db := filepath.Join(t.TempDir(), "cli.db")
	addGameCLI(t, db)

	// Game exists but nothing is registered yet: all forms and activities missing.
	code, obj, _, _ := runCheck(t, db, "", exampleManifestPath())
	if code != 3 || obj["status"] != "missing" || obj["game_registered"] != true {
		t.Fatalf("unregistered check = code %d obj %+v", code, obj)
	}
	if entryStatus(t, obj, "forms", "post_match", float64(1)) != "missing" ||
		entryStatus(t, obj, "activities", "gather", "gather-1") != "missing" {
		t.Fatalf("unregistered statuses = %+v", obj)
	}

	hash := addManifestCLI(t, db, exampleManifestPath())
	code, obj, _, _ = runCheck(t, db, "", exampleManifestPath())
	if code != 0 || obj["status"] != "ready" || obj["game_registered"] != true ||
		obj["manifest_hash"] != hash || obj["message"] != "" {
		t.Fatalf("ready check = code %d obj %+v", code, obj)
	}
	if entryStatus(t, obj, "forms", "post_match", float64(1)) != "ok" ||
		entryStatus(t, obj, "activities", "gather", "gather-1") != "ok" {
		t.Fatalf("ready statuses = %+v", obj)
	}

	// Unknown game: exit 3, game_registered false, every entry missing.
	unknownDB := filepath.Join(t.TempDir(), "unknown.db")
	S, err := store.Open(unknownDB)
	if err != nil {
		t.Fatal(err)
	}
	S.Close()
	code, obj, _, _ = runCheck(t, unknownDB, "", exampleManifestPath())
	if code != 3 || obj["status"] != "missing" || obj["game_registered"] != false {
		t.Fatalf("unknown game check = code %d obj %+v", code, obj)
	}
	for _, key := range []string{"forms", "activities"} {
		list := obj[key].([]any)
		if len(list) == 0 {
			t.Fatalf("%s empty for unknown game", key)
		}
		for _, item := range list {
			if item.(map[string]any)["status"] != "missing" {
				t.Fatalf("unknown game %s status = %#v", key, item)
			}
		}
	}

	// A newer form version and activity rules_version are missing.
	futureFile := modifiedManifestFile(t, func(m map[string]any) {
		forms := m["feedback"].([]any)
		f := forms[0].(map[string]any)
		f["version"] = 2
		acts := m["activities"].([]any)
		a := acts[0].(map[string]any)
		a["rules_version"] = "gather-2"
	})
	code, obj, _, _ = runCheck(t, db, "", futureFile)
	if code != 3 || obj["status"] != "missing" ||
		entryStatus(t, obj, "forms", "post_match", float64(2)) != "missing" ||
		entryStatus(t, obj, "activities", "gather", "gather-2") != "missing" {
		t.Fatalf("future version check = code %d obj %+v", code, obj)
	}
}

func TestManifestCheckConflictsWinOverMissing(t *testing.T) {
	db := filepath.Join(t.TempDir(), "cli.db")
	addGameCLI(t, db)
	addManifestCLI(t, db, exampleManifestPath())

	// Same form id/version with a different definition, plus a missing form version.
	conflictFile := modifiedManifestFile(t, func(m map[string]any) {
		forms := m["feedback"].([]any)
		f := forms[0].(map[string]any)
		f["label"] = "Changed label"
		forms = append(forms, map[string]any{
			"id": "post_match", "version": 2, "label": "New",
			"questions": []any{map[string]any{"key": "fun", "type": "int", "min": 1, "max": 5}},
		})
		m["feedback"] = forms
	})
	code, obj, _, _ := runCheck(t, db, "", conflictFile)
	if code != 4 || obj["status"] != "conflict" {
		t.Fatalf("form conflict check = code %d obj %+v", code, obj)
	}
	if entryStatus(t, obj, "forms", "post_match", float64(1)) != "conflict" ||
		entryStatus(t, obj, "forms", "post_match", float64(2)) != "missing" {
		t.Fatalf("form conflict statuses = %+v", obj)
	}

	// Same activity rules_version with a different definition.
	activityConflict := modifiedManifestFile(t, func(m map[string]any) {
		acts := m["activities"].([]any)
		a := acts[0].(map[string]any)
		a["label"] = "Gather differently"
	})
	code, obj, _, _ = runCheck(t, db, "", activityConflict)
	if code != 4 || obj["status"] != "conflict" {
		t.Fatalf("activity conflict check = code %d obj %+v", code, obj)
	}
	if entryStatus(t, obj, "activities", "gather", "gather-1") != "conflict" {
		t.Fatalf("activity conflict statuses = %+v", obj)
	}
}

func TestManifestCheckErrorsAndUsage(t *testing.T) {
	ctx := context.Background()
	db := filepath.Join(t.TempDir(), "cli.db")
	addGameCLI(t, db)

	// Invalid manifest with --json still prints one JSON object and exits 1.
	badFile := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(badFile, []byte(`{"manifest_version":1,"game_id":"minimal-game"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	code, obj, _, _ := runCheck(t, db, "", badFile)
	if code != 1 || obj["status"] != "error" || obj["message"] == "" {
		t.Fatalf("invalid manifest check = code %d obj %+v", code, obj)
	}

	// Manifest game_id must match --game.
	code, obj, _, _ = runCheck(t, db, "", exampleManifestPath(), "--game", "other-game")
	if code != 1 || obj["status"] != "error" || !strings.Contains(obj["message"].(string), "does not match") {
		t.Fatalf("game mismatch check = code %d obj %+v", code, obj)
	}

	// Missing database is an error and is not created.
	missingDB := filepath.Join(t.TempDir(), "absent", "peekaboo.db")
	code, obj, _, _ = runCheck(t, missingDB, "", exampleManifestPath())
	if code != 1 || obj["status"] != "error" {
		t.Fatalf("missing db check = code %d obj %+v", code, obj)
	}
	if _, err := os.Stat(filepath.Dir(missingDB)); !os.IsNotExist(err) {
		t.Fatalf("check created missing database directory: %v", err)
	}

	// Old schema database: exit 1 and the file is unchanged.
	oldDB := filepath.Join(t.TempDir(), "old.db")
	S, err := store.Open(oldDB)
	if err != nil {
		t.Fatal(err)
	}
	S.Close()
	raw, err := sql.Open("sqlite", "file:"+oldDB)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec("PRAGMA user_version = 1"); err != nil {
		t.Fatal(err)
	}
	raw.Close()
	before, err := os.ReadFile(oldDB)
	if err != nil {
		t.Fatal(err)
	}
	code, obj, _, _ = runCheck(t, oldDB, "", exampleManifestPath())
	if code != 1 || obj["status"] != "error" {
		t.Fatalf("old schema check = code %d obj %+v", code, obj)
	}
	after, err := os.ReadFile(oldDB)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("old-schema database bytes changed during check")
	}

	// Unreadable database is an error.
	if os.Geteuid() != 0 {
		unreadable := filepath.Join(t.TempDir(), "unreadable.db")
		if err := os.WriteFile(unreadable, []byte("not a database"), 0o000); err != nil {
			t.Fatal(err)
		}
		code, obj, _, _ = runCheck(t, unreadable, "", exampleManifestPath())
		if code != 1 || obj["status"] != "error" {
			t.Fatalf("unreadable db check = code %d obj %+v", code, obj)
		}
	}

	// Wrong usage and unknown subcommand exit 2.
	usageCases := [][]string{
		{},
		{"frobnicate"},
		{"check"},
		{"check", "--game", "minimal-game"},
		{"check", "--db", db, exampleManifestPath()},
		{"check", "--game", "minimal-game", "--db", db, exampleManifestPath(), "extra"},
		{"check", "--game", "minimal-game", "--db", db, "--bogus", "x", exampleManifestPath()},
	}
	for _, args := range usageCases {
		var out, errBuf bytes.Buffer
		code := manifestCmdWithStdin(ctx, args, strings.NewReader(""), &out, &errBuf)
		if code != 2 {
			t.Errorf("manifest %v exit = %d, want 2 (stderr %q)", args, code, errBuf.String())
		}
	}

	// Oversized stdin is rejected with exit 1.
	code, obj, _, _ = runCheck(t, db, strings.Repeat(" ", manifest.MaxSize+1), "-")
	if code != 1 || obj["status"] != "error" {
		t.Fatalf("oversized stdin check = code %d obj %+v", code, obj)
	}
}

func TestManifestCheckStdinAndAddStdin(t *testing.T) {
	ctx := context.Background()
	db := filepath.Join(t.TempDir(), "cli.db")
	addGameCLI(t, db)
	raw, err := os.ReadFile(exampleManifestPath())
	if err != nil {
		t.Fatal(err)
	}

	code, obj, _, _ := runCheck(t, db, string(raw), "-")
	if code != 3 || obj["status"] != "missing" {
		t.Fatalf("stdin check before add = code %d obj %+v", code, obj)
	}

	// manifest add also accepts - for stdin.
	var out, errBuf bytes.Buffer
	code = manifestCmdWithStdin(ctx, []string{"add", "--game", "minimal-game", "--db", db, "-"}, bytes.NewReader(raw), &out, &errBuf)
	if code != 0 {
		t.Fatalf("manifest add stdin exit = %d: %s", code, errBuf.String())
	}
	var added map[string]any
	if err := json.Unmarshal(out.Bytes(), &added); err != nil || !strings.HasPrefix(added["hash"].(string), "sha256:") {
		t.Fatalf("manifest add stdin output = %q (%v)", out.String(), err)
	}

	code, obj, _, _ = runCheck(t, db, string(raw), "-")
	if code != 0 || obj["status"] != "ready" {
		t.Fatalf("stdin check after add = code %d obj %+v", code, obj)
	}
}

func TestManifestCheckDoesNotChangeDatabase(t *testing.T) {
	db := filepath.Join(t.TempDir(), "cli.db")
	addGameCLI(t, db)
	addManifestCLI(t, db, exampleManifestPath())
	before, err := os.ReadFile(db)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(db)
	filesBefore, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}

	code, obj, _, _ := runCheck(t, db, "", exampleManifestPath())
	if code != 0 || obj["status"] != "ready" {
		t.Fatalf("check = code %d obj %+v", code, obj)
	}

	after, err := os.ReadFile(db)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("database file bytes changed during check")
	}
	filesAfter, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(filesAfter) != len(filesBefore) {
		t.Fatalf("check changed database directory entries: before=%v after=%v", filesBefore, filesAfter)
	}
}

func TestManifestCheckWhileServeHoldsDatabase(t *testing.T) {
	ctx := context.Background()
	db := filepath.Join(t.TempDir(), "cli.db")
	addGameCLI(t, db)
	addManifestCLI(t, db, exampleManifestPath())

	// Serve holds the database lock and an open WAL writer.
	lock, err := backup.AcquireLock(db)
	if err != nil {
		t.Fatalf("acquire serve lock: %v", err)
	}
	defer lock.Release()
	st, err := store.Open(db)
	if err != nil {
		t.Fatalf("open writer: %v", err)
	}
	defer st.Close()
	if err := st.UpsertGame(ctx, "minimal-game", "Renamed while open", 2000); err != nil {
		t.Fatalf("write while open: %v", err)
	}

	code, obj, _, errText := runCheck(t, db, "", exampleManifestPath())
	if code != 0 || obj["status"] != "ready" {
		t.Fatalf("check while serve holds db = code %d obj %+v stderr %q", code, obj, errText)
	}
}

func TestManifestCheckTextOutput(t *testing.T) {
	ctx := context.Background()
	db := filepath.Join(t.TempDir(), "cli.db")
	addGameCLI(t, db)
	var out, errBuf bytes.Buffer
	code := manifestCmdWithStdin(ctx, []string{"check", "--game", "minimal-game", "--db", db, exampleManifestPath()}, strings.NewReader(""), &out, &errBuf)
	if code != 3 || !strings.HasPrefix(out.String(), "missing: ") {
		t.Fatalf("text output = code %d %q", code, out.String())
	}
	addManifestCLI(t, db, exampleManifestPath())
	out.Reset()
	code = manifestCmdWithStdin(ctx, []string{"check", "--game", "minimal-game", "--db", db, exampleManifestPath()}, strings.NewReader(""), &out, &errBuf)
	if code != 0 || !strings.HasPrefix(out.String(), "ready: game minimal-game manifest ") {
		t.Fatalf("text output = code %d %q", code, out.String())
	}
}

func TestManifestCheckValueFlagDoesNotEatNextFlag(t *testing.T) {
	var out, errBuf bytes.Buffer
	code := manifestCmdWithStdin(context.Background(), []string{"check", "--game", "--json", "file.json"}, strings.NewReader(""), &out, &errBuf)
	if code != 2 || out.Len() != 0 {
		t.Fatalf("code %d stdout %q", code, out.String())
	}
	code = manifestCmdWithStdin(context.Background(), []string{"check", "--game", "bad game", "--json", "file.json"}, strings.NewReader(""), &out, &errBuf)
	if code != 2 || out.Len() != 0 {
		t.Fatalf("invalid game: code %d stdout %q", code, out.String())
	}
}
