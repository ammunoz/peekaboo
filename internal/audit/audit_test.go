package audit_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/ammunoz/peekaboo/internal/audit"
	"github.com/ammunoz/peekaboo/internal/store"
)

func TestBuildDefaultsAndParams(t *testing.T) {
	w := audit.New(nil).WithClock(func() time.Time { return time.UnixMilli(123456) })
	got, err := w.Build(audit.Entry{
		Action:    "feedback.review",
		GameID:    "g",
		Target:    "7",
		Params:    map[string]any{"form": "post_match", "version": 2, "reviewed": true},
		Remote:    "127.0.0.1",
		RequestID: "rq_test",
	})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if got.Actor != "anonymous" || got.Role != "none" {
		t.Fatalf("defaults = actor %q role %q", got.Actor, got.Role)
	}
	if got.At != 123456 {
		t.Fatalf("At = %d, want 123456", got.At)
	}
	if got.Action != "feedback.review" || got.GameID != "g" || got.Target != "7" {
		t.Fatalf("entry = %+v", got)
	}
	var params map[string]any
	if err := json.Unmarshal([]byte(got.Params), &params); err != nil {
		t.Fatalf("params %q: %v", got.Params, err)
	}
	if params["form"] != "post_match" || params["version"] != float64(2) || params["reviewed"] != true {
		t.Fatalf("params = %v", params)
	}
	if params[audit.ParamRemote] != "127.0.0.1" || params[audit.ParamRequestID] != "rq_test" {
		t.Fatalf("reserved params = %v", params)
	}

	// Explicit values are kept, and nil params become {}.
	got, err = w.Build(audit.Entry{
		At: 999, Actor: "alice", Role: "owner", Action: "a", Result: "denied",
	})
	if err != nil {
		t.Fatalf("Build explicit: %v", err)
	}
	if got.At != 999 || got.Actor != "alice" || got.Role != "owner" || got.Result != "denied" || got.Params != "{}" {
		t.Fatalf("explicit entry = %+v", got)
	}
}

func TestBuildValidation(t *testing.T) {
	w := audit.New(nil)
	if _, err := w.Build(audit.Entry{Action: "a", Result: "banana"}); err == nil {
		t.Fatal("Build accepted invalid result")
	}
	if _, err := w.Build(audit.Entry{Action: "a", Params: map[string]any{"bad": make(chan int)}}); err == nil {
		t.Fatal("Build accepted unmarshalable params")
	}
}

func TestWriteInsertsBuiltEntry(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "peekaboo.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()
	w := audit.New(st).WithClock(func() time.Time { return time.UnixMilli(5000) })
	if err := w.Write(context.Background(), audit.Entry{
		Actor: "alice", Role: "owner", Action: "test.write", GameID: "g",
		Params: map[string]any{"k": "v"},
	}); err != nil {
		t.Fatalf("Write: %v", err)
	}
	rows, err := st.ListAuditRows(context.Background(), store.AuditFilter{GameID: "g", Limit: 10})
	if err != nil {
		t.Fatalf("ListAuditRows: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("audit rows = %d, want 1", len(rows))
	}
	if rows[0].Action != "test.write" || rows[0].At != 5000 || rows[0].Result != "ok" {
		t.Fatalf("row = %+v", rows[0])
	}
	w2 := audit.New(nil)
	if err := w2.Write(context.Background(), audit.Entry{Action: "a"}); err != nil {
		t.Fatalf("Write nil store: %v", err)
	}
}
