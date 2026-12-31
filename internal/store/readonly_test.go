package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestOpenReadOnlyReadsWithoutChangingFile(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "peekaboo.db")

	w, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := w.UpsertGame(ctx, "example-game", "Example", 100); err != nil {
		t.Fatalf("UpsertGame: %v", err)
	}
	def, hash, err := feedbackDefinitionForTest()
	if err != nil {
		t.Fatal(err)
	}
	if err := w.RegisterFeedbackForms(ctx, "example-game", []FeedbackFormRow{{
		FormID: "f1", Version: 1, Hash: hash, Definition: def, FirstSeenAt: 100,
	}}); err != nil {
		t.Fatalf("RegisterFeedbackForms: %v", err)
	}
	if _, err := w.PutActivityRule(ctx, "example-game", "gather", "v1", "hash-1"); err != nil {
		t.Fatalf("PutActivityRule: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	filesBefore, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}

	ro, err := OpenReadOnly(path)
	if err != nil {
		t.Fatalf("OpenReadOnly: %v", err)
	}
	g, err := ro.GetGame(ctx, "example-game")
	if err != nil || g.DisplayName != "Example" {
		t.Fatalf("GetGame = %+v, %v", g, err)
	}
	forms, err := ro.ListFeedbackForms(ctx, "example-game")
	if err != nil || len(forms) != 1 || forms[0].FormID != "f1" {
		t.Fatalf("ListFeedbackForms = %+v, %v", forms, err)
	}
	rules, err := ro.GetActivityRules(ctx, "example-game")
	if err != nil || rules["gather@v1"] != "hash-1" {
		t.Fatalf("GetActivityRules = %+v, %v", rules, err)
	}
	if err := ro.UpsertGame(ctx, "other-game", "Other", 200); err == nil {
		t.Fatal("write through OpenReadOnly succeeded")
	}
	if err := ro.Close(); err != nil {
		t.Fatalf("read-only Close: %v", err)
	}

	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("database file bytes changed by OpenReadOnly")
	}
	filesAfter, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(filesAfter) != len(filesBefore) {
		t.Fatalf("directory entries changed: before=%v after=%v", filesBefore, filesAfter)
	}
	if matches, _ := filepath.Glob(path + "*.bak*"); len(matches) != 0 {
		t.Fatalf("unexpected snapshot: %v", matches)
	}
}

func TestOpenReadOnlyWhileWriterHoldsDatabase(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "peekaboo.db")
	w, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer w.Close()
	if err := w.UpsertGame(ctx, "example-game", "Example", 100); err != nil {
		t.Fatalf("UpsertGame: %v", err)
	}
	if _, err := os.Stat(path + "-wal"); err != nil {
		t.Fatalf("expected -wal while writer is open: %v", err)
	}

	ro, err := OpenReadOnly(path)
	if err != nil {
		t.Fatalf("OpenReadOnly while writer open: %v", err)
	}
	defer ro.Close()
	g, err := ro.GetGame(ctx, "example-game")
	if err != nil || g.DisplayName != "Example" {
		t.Fatalf("GetGame while writer open = %+v, %v", g, err)
	}
}

func TestOpenReadOnlyRejectsMissingAndWrongSchemaWithoutWriting(t *testing.T) {
	dir := t.TempDir()
	missingDir := filepath.Join(dir, "absent")
	if _, err := OpenReadOnly(filepath.Join(missingDir, "peekaboo.db")); err == nil {
		t.Fatal("OpenReadOnly(missing) succeeded")
	}
	if _, err := os.Stat(missingDir); !os.IsNotExist(err) {
		t.Fatalf("OpenReadOnly created parent directory: %v", err)
	}

	path := filepath.Join(dir, "peekaboo.db")
	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if _, err := s.writer.Exec(fmt.Sprintf("PRAGMA user_version = %d", MaxMigrationVersion()-1)); err != nil {
		t.Fatalf("set old user_version: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := OpenReadOnly(path); err == nil {
		t.Fatal("OpenReadOnly(old schema) succeeded")
	} else if errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected missing-file error: %v", err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("old-schema database file changed after OpenReadOnly error")
	}
	if matches, _ := filepath.Glob(path + "*.bak*"); len(matches) != 0 {
		t.Fatalf("OpenReadOnly created snapshot: %v", matches)
	}

	raw, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(fmt.Sprintf("PRAGMA user_version = %d", MaxMigrationVersion()+1)); err != nil {
		t.Fatalf("set newer user_version: %v", err)
	}
	raw.Close()
	if _, err := OpenReadOnly(path); err == nil {
		t.Fatal("OpenReadOnly(newer schema) succeeded")
	}
}

func feedbackDefinitionForTest() (definition, hash string, err error) {
	return `{"id":"f1","version":1,"questions":[]}`, "sha256:test", nil
}
