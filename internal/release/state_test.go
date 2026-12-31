package release

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	idA = "20261230T120000Z-0123456789ab"
	idB = "20261230T130000Z-ba9876543210"
	idC = "20261230T140000Z-abcdef012345"
)

func TestReleaseIDValidation(t *testing.T) {
	valid := []string{
		idA,
		"20260101T000000Z-000000000000",
		"99991231T235959Z-ffffffffffff",
	}
	for _, id := range valid {
		if !ValidReleaseID(id) {
			t.Errorf("ValidReleaseID(%q) = false, want true", id)
		}
	}
	invalid := []string{
		"",
		"20261230T120000Z-0123456789a",
		"20261230T120000Z-0123456789abc",
		"20261230T120000Z-0123456789AB",
		"20261230t120000Z-0123456789ab",
		"2026123T120000Z-0123456789ab",
		"20261330T120000Z-0123456789ab",
		"20261230T250000Z-0123456789ab",
		"../20261230T120000Z-0123456789ab",
		"20261230T120000Z-0123456789ab/x",
		" 20261230T120000Z-0123456789ab",
		"20261230T120000Z-0123456789ab\n",
		"release/20261230T120000Z-0123456789ab",
	}
	for _, id := range invalid {
		if ValidReleaseID(id) {
			t.Errorf("ValidReleaseID(%q) = true, want false", id)
		}
	}
}

func TestNewReleaseID(t *testing.T) {
	now := time.Date(2026, 12, 30, 13, 45, 9, 123, time.FixedZone("x", 2*60*60))
	sha := strings.Repeat("AB", 32)
	id, err := NewReleaseID(now, sha)
	if err != nil {
		t.Fatalf("NewReleaseID = %v", err)
	}
	want := "20261230T114509Z-abababababab"
	if id != want {
		t.Fatalf("NewReleaseID = %q, want %q", id, want)
	}
	if !ValidReleaseID(id) {
		t.Fatalf("generated id %q invalid", id)
	}
	bad := []string{"", "abc", strings.Repeat("g", 64), strings.Repeat("a", 63), strings.Repeat("a", 65)}
	for _, s := range bad {
		if _, err := NewReleaseID(now, s); err == nil {
			t.Errorf("NewReleaseID(sha=%d chars) succeeded, want error", len(s))
		}
	}
}

func TestStateRoundTrip(t *testing.T) {
	p := NewPaths(t.TempDir())
	st, err := LoadState(p)
	if err != nil {
		t.Fatalf("LoadState(missing) = %v", err)
	}
	if st.Schema != 1 || st.Current != nil || st.Previous != nil || st.Waiting != nil || st.Transaction != nil || st.LastResult != nil {
		t.Fatalf("empty state = %+v", st)
	}

	refA := &ReleaseRef{ID: idA, Commit: "abc123", Metadata: "first", StagedAt: "2026-12-30T12:00:00Z"}
	refB := &ReleaseRef{ID: idB, Commit: "def456", Metadata: "second", StagedAt: "2026-12-30T13:00:00Z"}
	want := &State{
		Schema:   1,
		Current:  refA,
		Previous: refB,
		Waiting:  &ReleaseRef{ID: idC, Commit: "unknown", Metadata: "", StagedAt: "2026-12-30T14:00:00Z"},
		Transaction: &Transaction{
			Kind:          "apply",
			From:          refA,
			To:            refB,
			RestartPolicy: "unless-stopped",
			Attempts:      2,
			Force:         true,
		},
		LastResult: &LastResult{
			Result:     "applied",
			Reason:     "ok",
			Release:    refB,
			FinishedAt: "2026-12-30T13:01:00Z",
			Message:    "done",
		},
	}
	if err := SaveState(p, want); err != nil {
		t.Fatalf("SaveState = %v", err)
	}
	info, err := os.Stat(p.State())
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o644 {
		t.Fatalf("state mode = %o, want 644", info.Mode().Perm())
	}
	got, err := LoadState(p)
	if err != nil {
		t.Fatalf("LoadState = %v", err)
	}
	if got.Transaction == nil || got.Transaction.From == nil || got.Transaction.From.ID != idA ||
		got.Transaction.To == nil || got.Transaction.To.ID != idB ||
		got.Transaction.Kind != "apply" || got.Transaction.RestartPolicy != "unless-stopped" ||
		got.Transaction.Attempts != 2 || !got.Transaction.Force {
		t.Fatalf("transaction = %+v", got.Transaction)
	}
	if got.Current.ID != idA || got.Current.Commit != "abc123" || got.Current.Metadata != "first" || got.Current.StagedAt != "2026-12-30T12:00:00Z" {
		t.Fatalf("current = %+v", got.Current)
	}
	if got.Previous.ID != idB || got.Waiting.ID != idC {
		t.Fatalf("previous/waiting = %+v/%+v", got.Previous, got.Waiting)
	}
	if got.LastResult == nil || got.LastResult.Result != "applied" || got.LastResult.Release.ID != idB || got.LastResult.Message != "done" {
		t.Fatalf("last_result = %+v", got.LastResult)
	}

	// Transaction From/To must be full release refs, not bare ids.
	raw, err := os.ReadFile(p.State())
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	txn := decoded["transaction"].(map[string]any)
	if _, ok := txn["from"].(map[string]any); !ok {
		t.Fatalf("transaction.from = %#v, want object", txn["from"])
	}
	if _, ok := txn["to"].(map[string]any); !ok {
		t.Fatalf("transaction.to = %#v, want object", txn["to"])
	}

	emptyTxn := &State{Schema: 1, Transaction: &Transaction{
		Kind: "apply", To: &ReleaseRef{ID: "20260102T030405Z-0123456789ab"},
	}}
	if err := SaveState(p, emptyTxn); err != nil {
		t.Fatalf("SaveState(empty txn) = %v", err)
	}
	raw, err = os.ReadFile(p.State())
	if err != nil {
		t.Fatal(err)
	}
	decoded = nil
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	txn = decoded["transaction"].(map[string]any)
	if v, ok := txn["from"]; !ok || v != nil {
		t.Fatalf("transaction.from = %#v (present=%v), want null", v, ok)
	}
	got, err = LoadState(p)
	if err != nil {
		t.Fatalf("LoadState(empty txn) = %v", err)
	}
	if got.Transaction.From != nil || got.Transaction.To == nil {
		t.Fatalf("empty txn refs = %+v", got.Transaction)
	}
}

func TestStateCorruptionAndInvalid(t *testing.T) {
	tests := []struct {
		name string
		data string
	}{
		{"corrupt json", `{"schema":1,`},
		{"empty file", ``},
		{"not object", `[]`},
		{"null", `null`},
		{"unknown schema", `{"schema":2,"current":null,"previous":null,"waiting":null,"transaction":null,"last_result":null}`},
		{"missing schema", `{"current":null}`},
		{"invalid current id", `{"schema":1,"current":{"id":"bad"}}`},
		{"invalid previous id", `{"schema":1,"previous":{"id":"bad"}}`},
		{"invalid waiting id", `{"schema":1,"waiting":{"id":"bad"}}`},
		{"invalid transaction from", `{"schema":1,"transaction":{"kind":"apply","from":{"id":"bad"},"to":null,"restart_policy":"","attempts":1}}`},
		{"invalid transaction to", `{"schema":1,"transaction":{"kind":"apply","from":null,"to":{"id":"bad"},"restart_policy":"","attempts":1}}`},
		{"invalid last result release", `{"schema":1,"last_result":{"result":"applied","release":{"id":"bad"},"finished_at":""}}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := NewPaths(t.TempDir())
			if err := os.WriteFile(p.State(), []byte(tc.data), 0o644); err != nil {
				t.Fatal(err)
			}
			if st, err := LoadState(p); err == nil {
				t.Fatalf("LoadState unexpectedly succeeded: %+v", st)
			}
		})
	}
}

func TestSaveStateRejectsInvalidWithoutOverwriting(t *testing.T) {
	p := NewPaths(t.TempDir())
	valid := &State{Schema: 1, Current: &ReleaseRef{ID: idA}}
	if err := SaveState(p, valid); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(p.State())
	if err != nil {
		t.Fatal(err)
	}
	bad := []*State{
		{Schema: 2},
		{Schema: 1, Current: &ReleaseRef{ID: "bad"}},
		{Schema: 1, Transaction: &Transaction{Kind: "apply", From: &ReleaseRef{ID: "bad"}}},
		{Schema: 1, LastResult: &LastResult{Result: "x", Release: &ReleaseRef{ID: "bad"}}},
	}
	for _, st := range bad {
		if err := SaveState(p, st); err == nil {
			t.Errorf("SaveState(%+v) succeeded, want error", st)
		}
	}
	after, err := os.ReadFile(p.State())
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("failed SaveState modified state file")
	}
}

func TestSaveStateCreatesMissingRootError(t *testing.T) {
	p := NewPaths(filepath.Join(t.TempDir(), "missing"))
	if err := SaveState(p, &State{Schema: 1}); err == nil {
		t.Fatal("SaveState into missing directory should fail")
	}
}

func TestStateRejectsBadTransaction(t *testing.T) {
	ref := &ReleaseRef{ID: "20260102T030405Z-0123456789ab"}
	for name, tx := range map[string]*Transaction{
		"kind":     {Kind: "other", To: ref},
		"target":   {Kind: "apply"},
		"attempts": {Kind: "apply", To: ref, Attempts: -1},
	} {
		if err := validateState(&State{Schema: StateSchema, Transaction: tx}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
