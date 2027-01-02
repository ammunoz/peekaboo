package main

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ammunoz/peekaboo/internal/store"
)

func TestCLIReleaseInfo(t *testing.T) {
	ctx := context.Background()
	db := filepath.Join(t.TempDir(), "cli.db")
	st, err := store.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UnixMilli()
	if err := st.UpsertGame(ctx, "minimal-game", "Minimal Game", now); err != nil {
		t.Fatal(err)
	}
	forms := []store.FeedbackFormRow{
		{FormID: "z_form", Version: 2, Hash: "h1", Definition: "{}", FirstSeenAt: now},
		{FormID: "post_match", Version: 1, Hash: "h2", Definition: "{}", FirstSeenAt: now},
		{FormID: "z_form", Version: 1, Hash: "h3", Definition: "{}", FirstSeenAt: now},
	}
	if err := st.RegisterFeedbackForms(ctx, "minimal-game", forms); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	oldVersion := version
	version = "0.3.1"
	t.Cleanup(func() { version = oldVersion })

	var out, errBuf bytes.Buffer
	code := releaseInfoCmd(ctx, []string{"--game", "minimal-game", "--db", db}, &out, &errBuf)
	if code != 0 || errBuf.Len() != 0 {
		t.Fatalf("release-info exit = %d stderr=%q", code, errBuf.String())
	}
	if strings.Count(out.String(), "\n") != 1 {
		t.Fatalf("release-info output is not one line: %q", out.String())
	}
	var got releaseInfoOutput
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("release-info JSON: %v (%q)", err, out.String())
	}
	if got.ServiceVersion != "0.3.1" || len(got.Forms) != 3 ||
		got.Forms[0] != (releaseInfoForm{ID: "post_match", Version: 1}) ||
		got.Forms[1] != (releaseInfoForm{ID: "z_form", Version: 1}) ||
		got.Forms[2] != (releaseInfoForm{ID: "z_form", Version: 2}) {
		t.Fatalf("release-info = %+v", got)
	}
	// --json is accepted and output is unchanged.
	out.Reset()
	if code := releaseInfoCmd(ctx, []string{"--game", "minimal-game", "--json", "--db", db}, &out, &errBuf); code != 0 {
		t.Fatalf("release-info --json exit = %d stderr=%q", code, errBuf.String())
	}
	var again releaseInfoOutput
	if err := json.Unmarshal(out.Bytes(), &again); err != nil || len(again.Forms) != 3 {
		t.Fatalf("release-info --json = %v %+v", err, again)
	}

	// A valid but unregistered game prints an empty array, not null.
	out.Reset()
	code = releaseInfoCmd(ctx, []string{"--game", "other-game", "--db", db}, &out, &errBuf)
	if code != 0 || !strings.Contains(out.String(), `"forms":[]`) {
		t.Fatalf("unknown game = %d out=%q err=%q", code, out.String(), errBuf.String())
	}

	// Usage errors.
	for _, args := range [][]string{{}, {"--game", "Bad_ID"}, {"--game", "minimal-game", "extra"}} {
		errBuf.Reset()
		if code := releaseInfoCmd(ctx, args, &out, &errBuf); code != 2 {
			t.Fatalf("release-info %v exit = %d, want 2", args, code)
		}
	}
	// Missing database.
	errBuf.Reset()
	if code := releaseInfoCmd(ctx, []string{"--game", "minimal-game", "--db", filepath.Join(t.TempDir(), "missing.db")}, &out, &errBuf); code != 1 {
		t.Fatalf("missing db exit = %d, want 1", code)
	}
}
