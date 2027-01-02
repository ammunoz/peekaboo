package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	_ "modernc.org/sqlite"

	"github.com/ammunoz/peekaboo/internal/hub"
	"github.com/ammunoz/peekaboo/internal/statussock"
	"github.com/ammunoz/peekaboo/internal/store"
)

func runStatusRawCtx(ctx context.Context, args ...string) (int, string, string) {
	var out, errBuf bytes.Buffer
	code := serverCmd(ctx, append([]string{"status"}, args...), &out, &errBuf)
	return code, out.String(), errBuf.String()
}

func runStatusRaw(args ...string) (int, string, string) {
	return runStatusRawCtx(context.Background(), args...)
}

func parseStatusJSON(t *testing.T, args []string, raw string) map[string]any {
	t.Helper()
	var obj map[string]any
	if err := json.Unmarshal([]byte(raw), &obj); err != nil {
		t.Fatalf("server status %v stdout is not one JSON object: %v: %q", args, err, raw)
	}
	return obj
}

func runStatusJSONCtx(t *testing.T, ctx context.Context, args ...string) (int, map[string]any, string, string) {
	t.Helper()
	code, raw, stderr := runStatusRawCtx(ctx, args...)
	return code, parseStatusJSON(t, args, raw), raw, stderr
}

func runStatusJSON(t *testing.T, args ...string) (int, map[string]any, string, string) {
	t.Helper()
	return runStatusJSONCtx(t, context.Background(), args...)
}

func fastStatusPoll(t *testing.T) {
	t.Helper()
	old := serverStatusPollInterval.Swap(int64(5 * time.Millisecond))
	t.Cleanup(func() { serverStatusPollInterval.Store(old) })
}

func connectStatusServer(h *hub.Hub, clock *statusClock, build string) {
	h.Connect("minimal-game", "prod-1", "run-1", "dedicated")
	h.SetBuild("minimal-game", "prod-1", hub.BuildInfo{
		AppVersion: "1.2.3", BuildID: build, Engine: "godot",
	}, "0.4.0", "deadbeef")
	h.SetInstance("minimal-game", "prod-1", "inst-1", 100, clock.Now().UnixMilli())
	h.SetDeclared("minimal-game", "prod-1", "sha256:x", "sha256:y", nil)
	h.Heartbeat("minimal-game", "prod-1", 1)
}

type statusRun struct {
	code   int
	raw    string
	stderr string
}

func startStatusRaw(ctx context.Context, args ...string) <-chan statusRun {
	ch := make(chan statusRun, 1)
	go func() {
		code, raw, stderr := runStatusRawCtx(ctx, args...)
		ch <- statusRun{code: code, raw: raw, stderr: stderr}
	}()
	return ch
}

func awaitStatus(t *testing.T, ch <-chan statusRun) statusRun {
	t.Helper()
	select {
	case r := <-ch:
		return r
	case <-time.After(5 * time.Second):
		t.Fatal("server status did not return")
		return statusRun{}
	}
}

func addStatusServerRow(t *testing.T, db, game, id string) {
	t.Helper()
	st, err := store.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	if err := st.CreateServer(ctx, &store.Server{
		GameID: game, ServerID: id, Kind: "dedicated",
		KeyID: "k_1", KeySecret: "secret", CreatedAt: 1,
	}); err != nil {
		t.Fatal(err)
	}
}

func setStatusServerSeen(t *testing.T, db, game, id string, at int64) {
	t.Helper()
	st, err := store.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.TouchServer(context.Background(), game, id, at); err != nil {
		t.Fatal(err)
	}
}

func assertStatusFields(t *testing.T, obj map[string]any) {
	t.Helper()
	for _, key := range []string{
		"status", "connected", "registered", "health", "game_version",
		"build_id", "addon_version", "addon_commit", "last_seen_at", "message",
	} {
		if _, ok := obj[key]; !ok {
			t.Fatalf("JSON output missing %q: %+v", key, obj)
		}
	}
	if len(obj) != 10 {
		t.Fatalf("JSON output has %d fields, want 10: %+v", len(obj), obj)
	}
}

func TestServerStatusConnectedAndSchema(t *testing.T) {
	db := filepath.Join(t.TempDir(), "peekaboo.db")
	addGameCLI(t, db)
	addStatusServerRow(t, db, "minimal-game", "prod-1")

	clock := newStatusClock(1_000_000)
	h := hub.New(hub.WithClock(clock.Now))
	srv, err := statussock.Listen(db, h)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	h.Connect("minimal-game", "prod-1", "run-1", "dedicated")
	h.SetBuild("minimal-game", "prod-1", hub.BuildInfo{
		AppVersion: "1.2.3", BuildID: "abc123", Engine: "godot",
	}, "0.4.0", "deadbeef")
	h.SetInstance("minimal-game", "prod-1", "inst-1", 100, clock.Now().UnixMilli())
	h.SetDeclared("minimal-game", "prod-1", "sha256:x", "sha256:y", nil)
	h.Heartbeat("minimal-game", "prod-1", 1)

	code, obj, raw, stderr := runStatusJSON(t, "--game", "minimal-game", "--id", "prod-1", "--json", "--db", db)
	if code != 0 {
		t.Fatalf("connected status exit = %d, want 0: stderr=%q out=%q", code, stderr, raw)
	}
	if stderr != "" {
		t.Fatalf("connected status stderr = %q", stderr)
	}
	assertStatusFields(t, obj)
	validateAgainstSchema(t, filepath.Join("..", "..", "contracts", "server-status.schema.json"), []byte(strings.TrimSpace(raw)))
	want := map[string]any{
		"status": "connected", "connected": true, "registered": true,
		"health": "ok", "game_version": "1.2.3", "build_id": "abc123",
		"addon_version": "0.4.0", "addon_commit": "deadbeef",
		"message": "",
	}
	for k, v := range want {
		if fmt.Sprint(obj[k]) != fmt.Sprint(v) {
			t.Fatalf("%s = %#v, want %#v (full: %+v)", k, obj[k], v, obj)
		}
	}
	if obj["last_seen_at"] == nil || obj["last_seen_at"].(float64) != float64(clock.Now().UnixMilli()) {
		t.Fatalf("last_seen_at = %#v, want %d", obj["last_seen_at"], clock.Now().UnixMilli())
	}

	// --flag=value form and plain output.
	code, plain, stderr := runStatusRaw("--game=minimal-game", "--id=prod-1", "--db="+db)
	if code != 0 {
		t.Fatalf("plain status exit = %d: %s", code, stderr)
	}
	if !strings.Contains(plain, "connected: build_id abc123 health ok") {
		t.Fatalf("plain output = %q", plain)
	}
}

func TestServerStatusNotConnectedVariants(t *testing.T) {
	clock := newStatusClock(2_000_000)
	h := hub.New(hub.WithClock(clock.Now))
	db := filepath.Join(t.TempDir(), "peekaboo.db")
	addGameCLI(t, db)
	addStatusServerRow(t, db, "minimal-game", "prod-1")
	setStatusServerSeen(t, db, "minimal-game", "prod-1", 1000)
	srv, err := statussock.Listen(db, h)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	// Registered, hero not yet received.
	h.Connect("minimal-game", "prod-1", "run-1", "dedicated")
	code, obj, raw, _ := runStatusJSON(t, "--game", "minimal-game", "--id", "prod-1", "--json", "--db", db)
	if code != 3 {
		t.Fatalf("no hello exit = %d, want 3: %s", code, raw)
	}
	assertStatusFields(t, obj)
	validateAgainstSchema(t, filepath.Join("..", "..", "contracts", "server-status.schema.json"), []byte(strings.TrimSpace(raw)))
	if obj["status"] != "not_connected" || obj["connected"] != false || obj["registered"] != true ||
		obj["health"] != "starting" || obj["message"] != "no hello yet" ||
		obj["game_version"] != nil || obj["build_id"] != nil || obj["addon_version"] != nil || obj["addon_commit"] != nil {
		t.Fatalf("no hello output = %+v", obj)
	}

	// Hello received, declared, then disconnected: keep last build, not connected.
	h.SetBuild("minimal-game", "prod-1", hub.BuildInfo{AppVersion: "1.2.3", BuildID: "abc123"}, "0.4.0", "deadbeef")
	h.SetInstance("minimal-game", "prod-1", "inst-1", 100, clock.Now().UnixMilli())
	h.SetDeclared("minimal-game", "prod-1", "sha256:x", "sha256:y", nil)
	h.Heartbeat("minimal-game", "prod-1", 1)
	if err := h.Disconnect("minimal-game", "prod-1", true, "stopped"); err != nil {
		t.Fatal(err)
	}
	code, obj, raw, _ = runStatusJSON(t, "--game", "minimal-game", "--id", "prod-1", "--json", "--db", db)
	if code != 3 {
		t.Fatalf("disconnected exit = %d, want 3: %s", code, raw)
	}
	assertStatusFields(t, obj)
	validateAgainstSchema(t, filepath.Join("..", "..", "contracts", "server-status.schema.json"), []byte(strings.TrimSpace(raw)))
	if obj["status"] != "not_connected" || obj["connected"] != false || obj["registered"] != true ||
		obj["build_id"] != "abc123" || obj["message"] != "not connected" {
		t.Fatalf("disconnected output = %+v", obj)
	}

	// Unresponsive after heartbeat goes stale.
	h.Connect("minimal-game", "prod-1", "run-2", "dedicated")
	h.SetBuild("minimal-game", "prod-1", hub.BuildInfo{AppVersion: "1.2.3", BuildID: "abc123"}, "0.4.0", "deadbeef")
	h.SetInstance("minimal-game", "prod-1", "inst-2", 100, clock.Now().UnixMilli())
	h.SetDeclared("minimal-game", "prod-1", "sha256:x", "sha256:y", nil)
	h.Heartbeat("minimal-game", "prod-1", 1)
	clock.Advance(hub.UnresponsiveAfterMS + 1)
	code, obj, _, _ = runStatusJSON(t, "--game", "minimal-game", "--id", "prod-1", "--json", "--db", db)
	if code != 3 || obj["status"] != "not_connected" || obj["connected"] != false ||
		obj["health"] != "unresponsive" || obj["message"] != "unresponsive" {
		t.Fatalf("unresponsive: code=%d obj=%+v", code, obj)
	}

	// Still unresponsive with the last known build preserved.
	code, obj, _, _ = runStatusJSON(t, "--game", "minimal-game", "--id", "prod-1", "--json", "--db", db)
	if code != 3 || obj["status"] != "not_connected" || obj["build_id"] != "abc123" {
		t.Fatalf("unresponsive build fields: code=%d obj=%+v", code, obj)
	}

	// Unregistered server exits 3 with registered false.
	code, obj, raw, _ = runStatusJSON(t, "--game", "minimal-game", "--id", "missing-1", "--json", "--db", db)
	if code != 3 {
		t.Fatalf("unregistered exit = %d, want 3: %s", code, raw)
	}
	assertStatusFields(t, obj)
	validateAgainstSchema(t, filepath.Join("..", "..", "contracts", "server-status.schema.json"), []byte(strings.TrimSpace(raw)))
	if obj["status"] != "not_connected" || obj["registered"] != false || obj["connected"] != false ||
		obj["message"] != "server is not registered" || obj["build_id"] != nil {
		t.Fatalf("unregistered output = %+v", obj)
	}

	code, plain, _ := runStatusRaw("--game", "minimal-game", "--id", "missing-1", "--db", db)
	if code != 3 || !strings.Contains(plain, "not connected: server is not registered") {
		t.Fatalf("unregistered plain: code=%d out=%q", code, plain)
	}
}

func TestServerStatusServiceNotRunning(t *testing.T) {
	db := filepath.Join(t.TempDir(), "peekaboo.db")
	addGameCLI(t, db)
	addStatusServerRow(t, db, "minimal-game", "prod-1")

	setStatusServerSeen(t, db, "minimal-game", "prod-1", 4242)
	code, obj, raw, _ := runStatusJSON(t, "--game", "minimal-game", "--id", "prod-1", "--json", "--db", db)
	if code != 4 {
		t.Fatalf("no socket exit = %d, want 4: %s", code, raw)
	}
	assertStatusFields(t, obj)
	if obj["last_seen_at"] == nil || obj["last_seen_at"].(float64) != 4242 {
		t.Fatalf("last_seen_at = %#v, want 4242 from the database", obj["last_seen_at"])
	}
	validateAgainstSchema(t, filepath.Join("..", "..", "contracts", "server-status.schema.json"), []byte(strings.TrimSpace(raw)))
	if obj["status"] != "service_not_running" || obj["connected"] != false || obj["registered"] != true ||
		obj["message"] != "service is not running" || obj["build_id"] != nil || obj["health"] != "" {
		t.Fatalf("no socket output = %+v", obj)
	}
	code, plain, _ := runStatusRaw("--game", "minimal-game", "--id", "prod-1", "--db", db)
	if code != 4 || strings.TrimSpace(plain) != "service not running" {
		t.Fatalf("no socket plain: code=%d out=%q", code, plain)
	}
}

func TestServerStatusErrors(t *testing.T) {
	// Missing database.
	missingDB := filepath.Join(t.TempDir(), "missing.db")
	code, obj, raw, _ := runStatusJSON(t, "--game", "minimal-game", "--id", "prod-1", "--json", "--db", missingDB)
	if code != 1 || obj["status"] != "error" || obj["connected"] != false || obj["registered"] != false {
		t.Fatalf("missing db: code=%d out=%s obj=%+v", code, raw, obj)
	}
	assertStatusFields(t, obj)
	validateAgainstSchema(t, filepath.Join("..", "..", "contracts", "server-status.schema.json"), []byte(strings.TrimSpace(raw)))

	// Schema mismatch.
	db := filepath.Join(t.TempDir(), "peekaboo.db")
	addGameCLI(t, db)
	addStatusServerRow(t, db, "minimal-game", "prod-1")
	rawDB, err := sql.Open("sqlite", "file:"+db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rawDB.ExecContext(context.Background(), "PRAGMA user_version = 999"); err != nil {
		t.Fatal(err)
	}
	if err := rawDB.Close(); err != nil {
		t.Fatal(err)
	}
	code, obj, raw, _ = runStatusJSON(t, "--game", "minimal-game", "--id", "prod-1", "--json", "--db", db)
	if code != 1 || obj["status"] != "error" || obj["connected"] != false || obj["build_id"] != nil {
		t.Fatalf("schema mismatch: code=%d out=%s obj=%+v", code, raw, obj)
	}
	assertStatusFields(t, obj)
	validateAgainstSchema(t, filepath.Join("..", "..", "contracts", "server-status.schema.json"), []byte(strings.TrimSpace(raw)))

	// Bad reply from the status socket.
	db = filepath.Join(t.TempDir(), "peekaboo.db")
	addGameCLI(t, db)
	addStatusServerRow(t, db, "minimal-game", "prod-1")
	path := statussock.Path(db)
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		_, _ = conn.Write([]byte("not json"))
		_ = conn.Close()
	}()
	code, obj, raw, _ = runStatusJSON(t, "--game", "minimal-game", "--id", "prod-1", "--json", "--db", db)
	if code != 1 || obj["status"] != "error" || obj["connected"] != false || obj["registered"] != true {
		t.Fatalf("bad reply: code=%d out=%s obj=%+v", code, raw, obj)
	}
	assertStatusFields(t, obj)
	validateAgainstSchema(t, filepath.Join("..", "..", "contracts", "server-status.schema.json"), []byte(strings.TrimSpace(raw)))
}

func TestServerStatusUsageErrors(t *testing.T) {
	cases := [][]string{
		{},
		{"--game", "minimal-game"},
		{"--id", "prod-1"},
		{"--game", "minimal-game", "--id", "prod-1", "--bogus"},
		{"--game", "minimal-game", "--id", "prod-1", "extra"},
		{"--game", "minimal-game", "--id", "prod-1", "--json", "--unknown=1"},
		{"--game", "minimal-game", "--id"},
		{"--game", "minimal-game", "--id", "prod-1", "--wait"},
		{"--game", "minimal-game", "--id", "prod-1", "--wait="},
		{"--game", "minimal-game", "--id", "prod-1", "--wait", ""},
		{"--game", "minimal-game", "--id", "prod-1", "--wait", "abc"},
		{"--game", "minimal-game", "--id", "prod-1", "--wait", "0s"},
		{"--game", "minimal-game", "--id", "prod-1", "--wait=0"},
		{"--game", "minimal-game", "--id", "prod-1", "--wait=-1s"},
		{"--game", "minimal-game", "--id", "prod-1", "--wait", "-1s"},
		{"--game", "minimal-game", "--id", "prod-1", "--build-id"},
		{"--game", "minimal-game", "--id", "prod-1", "--build-id="},
		{"--game", "minimal-game", "--id", "prod-1", "--build-id", ""},
		{"--game", "minimal-game", "--id", "prod-1", "--build-id", "   "},
		{"--game", "minimal-game", "--id", "prod-1", "--wait", "1s", "--build-id"},
	}
	for _, args := range cases {
		code, raw, stderr := runStatusRaw(args...)
		if code != 2 {
			t.Fatalf("usage %v exit = %d, want 2 (out=%q err=%q)", args, code, raw, stderr)
		}
		if raw != "" {
			t.Fatalf("usage %v printed stdout %q", args, raw)
		}
		if !strings.Contains(stderr, "usage: peekaboo server status") {
			t.Fatalf("usage %v stderr = %q", args, stderr)
		}
	}
}

func TestServerStatusWaitSucceedsAfterPolls(t *testing.T) {
	fastStatusPoll(t)
	db := filepath.Join(t.TempDir(), "peekaboo.db")
	addGameCLI(t, db)
	addStatusServerRow(t, db, "minimal-game", "prod-1")
	clock := newStatusClock(3_000_000)
	h := hub.New(hub.WithClock(clock.Now))
	srv, err := statussock.Listen(db, h)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	args := []string{
		"--game", "minimal-game", "--id", "prod-1", "--json",
		"--wait", "5s", "--build-id", "abc123", "--db", db,
	}
	done := startStatusRaw(context.Background(), args...)
	time.Sleep(30 * time.Millisecond)
	connectStatusServer(h, clock, "abc123")

	r := awaitStatus(t, done)
	if r.code != 0 {
		t.Fatalf("wait exit = %d, want 0: out=%q err=%q", r.code, r.raw, r.stderr)
	}
	if r.stderr != "" {
		t.Fatalf("wait stderr = %q", r.stderr)
	}
	obj := parseStatusJSON(t, args, r.raw)
	assertStatusFields(t, obj)
	validateAgainstSchema(t, filepath.Join("..", "..", "contracts", "server-status.schema.json"), []byte(strings.TrimSpace(r.raw)))
	if obj["status"] != "connected" || obj["connected"] != true || obj["build_id"] != "abc123" ||
		obj["health"] != "ok" || obj["message"] != "" {
		t.Fatalf("wait success output = %+v", obj)
	}
}

func TestServerStatusWaitWrongBuildTimeout(t *testing.T) {
	fastStatusPoll(t)
	db := filepath.Join(t.TempDir(), "peekaboo.db")
	addGameCLI(t, db)
	addStatusServerRow(t, db, "minimal-game", "prod-1")
	clock := newStatusClock(4_000_000)
	h := hub.New(hub.WithClock(clock.Now))
	srv, err := statussock.Listen(db, h)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	connectStatusServer(h, clock, "old-build")

	args := []string{
		"--game", "minimal-game", "--id", "prod-1", "--json",
		"--wait", "80ms", "--build-id", "new-build", "--db", db,
	}
	code, obj, raw, stderr := runStatusJSON(t, args...)
	if code != 3 {
		t.Fatalf("wrong build wait exit = %d, want 3: out=%q err=%q", code, raw, stderr)
	}
	if stderr != "" {
		t.Fatalf("wrong build wait stderr = %q", stderr)
	}
	assertStatusFields(t, obj)
	validateAgainstSchema(t, filepath.Join("..", "..", "contracts", "server-status.schema.json"), []byte(strings.TrimSpace(raw)))
	if obj["status"] != "connected" || obj["connected"] != true || obj["registered"] != true ||
		obj["build_id"] != "old-build" || obj["health"] != "ok" {
		t.Fatalf("wrong build wait output = %+v", obj)
	}
	msg, _ := obj["message"].(string)
	if !strings.Contains(msg, "old-build") || !strings.Contains(msg, "new-build") {
		t.Fatalf("wrong build wait message = %q", msg)
	}
}

func TestServerStatusWaitServiceDownThenConnected(t *testing.T) {
	fastStatusPoll(t)
	db := filepath.Join(t.TempDir(), "peekaboo.db")
	addGameCLI(t, db)
	addStatusServerRow(t, db, "minimal-game", "prod-1")

	args := []string{
		"--game", "minimal-game", "--id", "prod-1", "--json",
		"--wait", "5s", "--build-id", "abc123", "--db", db,
	}
	done := startStatusRaw(context.Background(), args...)
	time.Sleep(30 * time.Millisecond)

	clock := newStatusClock(5_000_000)
	h := hub.New(hub.WithClock(clock.Now))
	connectStatusServer(h, clock, "abc123")
	srv, err := statussock.Listen(db, h)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	r := awaitStatus(t, done)
	if r.code != 0 {
		t.Fatalf("service down then connected exit = %d, want 0: out=%q err=%q", r.code, r.raw, r.stderr)
	}
	obj := parseStatusJSON(t, args, r.raw)
	assertStatusFields(t, obj)
	validateAgainstSchema(t, filepath.Join("..", "..", "contracts", "server-status.schema.json"), []byte(strings.TrimSpace(r.raw)))
	if obj["status"] != "connected" || obj["connected"] != true || obj["build_id"] != "abc123" {
		t.Fatalf("service down then connected output = %+v", obj)
	}
}

func TestServerStatusWaitServiceDownTimeout(t *testing.T) {
	fastStatusPoll(t)
	db := filepath.Join(t.TempDir(), "peekaboo.db")
	addGameCLI(t, db)
	addStatusServerRow(t, db, "minimal-game", "prod-1")

	code, obj, raw, stderr := runStatusJSON(t, "--game", "minimal-game", "--id", "prod-1", "--json", "--wait", "80ms", "--db", db)
	if code != 4 {
		t.Fatalf("service down timeout exit = %d, want 4: out=%q err=%q", code, raw, stderr)
	}
	assertStatusFields(t, obj)
	validateAgainstSchema(t, filepath.Join("..", "..", "contracts", "server-status.schema.json"), []byte(strings.TrimSpace(raw)))
	if obj["status"] != "service_not_running" || obj["connected"] != false || obj["registered"] != true ||
		obj["message"] != "service is not running" {
		t.Fatalf("service down timeout output = %+v", obj)
	}
}

func TestServerStatusWaitTimeoutNotConnected(t *testing.T) {
	fastStatusPoll(t)
	db := filepath.Join(t.TempDir(), "peekaboo.db")
	addGameCLI(t, db)
	addStatusServerRow(t, db, "minimal-game", "prod-1")
	clock := newStatusClock(6_000_000)
	h := hub.New(hub.WithClock(clock.Now))
	srv, err := statussock.Listen(db, h)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	// Never connected: not connected, exit 3.
	code, obj, raw, _ := runStatusJSON(t, "--game", "minimal-game", "--id", "prod-1", "--json", "--wait", "80ms", "--build-id", "abc123", "--db", db)
	if code != 3 {
		t.Fatalf("never connected timeout exit = %d, want 3: out=%q", code, raw)
	}
	assertStatusFields(t, obj)
	validateAgainstSchema(t, filepath.Join("..", "..", "contracts", "server-status.schema.json"), []byte(strings.TrimSpace(raw)))
	if obj["status"] != "not_connected" || obj["connected"] != false || obj["build_id"] != nil ||
		obj["message"] != "not connected" {
		t.Fatalf("never connected timeout output = %+v", obj)
	}

	// Last known build matches, but the server is disconnected: --build-id only
	// matches a live connection's reply, so it must time out with exit 3.
	connectStatusServer(h, clock, "abc123")
	if err := h.Disconnect("minimal-game", "prod-1", true, "stopped"); err != nil {
		t.Fatal(err)
	}
	code, obj, raw, _ = runStatusJSON(t, "--game", "minimal-game", "--id", "prod-1", "--json", "--wait", "80ms", "--build-id", "abc123", "--db", db)
	if code != 3 {
		t.Fatalf("disconnected matching build exit = %d, want 3: out=%q", code, raw)
	}
	assertStatusFields(t, obj)
	validateAgainstSchema(t, filepath.Join("..", "..", "contracts", "server-status.schema.json"), []byte(strings.TrimSpace(raw)))
	if obj["status"] != "not_connected" || obj["connected"] != false || obj["build_id"] != "abc123" ||
		obj["message"] != "not connected" {
		t.Fatalf("disconnected matching build output = %+v", obj)
	}
}

func TestServerStatusOneShotBuildIDFilter(t *testing.T) {
	db := filepath.Join(t.TempDir(), "peekaboo.db")
	addGameCLI(t, db)
	addStatusServerRow(t, db, "minimal-game", "prod-1")
	clock := newStatusClock(7_000_000)
	h := hub.New(hub.WithClock(clock.Now))
	srv, err := statussock.Listen(db, h)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	connectStatusServer(h, clock, "old-build")

	code, obj, raw, stderr := runStatusJSON(t, "--game", "minimal-game", "--id", "prod-1", "--json", "--build-id", "new-build", "--db", db)
	if code != 3 {
		t.Fatalf("one-shot wrong build exit = %d, want 3: out=%q err=%q", code, raw, stderr)
	}
	assertStatusFields(t, obj)
	validateAgainstSchema(t, filepath.Join("..", "..", "contracts", "server-status.schema.json"), []byte(strings.TrimSpace(raw)))
	if obj["status"] != "connected" || obj["connected"] != true || obj["registered"] != true ||
		obj["build_id"] != "old-build" || obj["health"] != "ok" {
		t.Fatalf("one-shot wrong build output = %+v", obj)
	}
	msg, _ := obj["message"].(string)
	if !strings.Contains(msg, "old-build") || !strings.Contains(msg, "new-build") {
		t.Fatalf("one-shot wrong build message = %q", msg)
	}

	code, plain, stderr := runStatusRaw("--game", "minimal-game", "--id", "prod-1", "--build-id", "new-build", "--db", db)
	if code != 3 || !strings.Contains(plain, "connected: build_id old-build health ok") ||
		!strings.Contains(plain, "does not match") || stderr != "" {
		t.Fatalf("one-shot wrong build plain: code=%d out=%q err=%q", code, plain, stderr)
	}

	code, obj, raw, _ = runStatusJSON(t, "--game", "minimal-game", "--id", "prod-1", "--json", "--build-id", "old-build", "--db", db)
	if code != 0 || obj["status"] != "connected" || obj["connected"] != true ||
		obj["build_id"] != "old-build" || obj["message"] != "" {
		t.Fatalf("one-shot matching build: code=%d out=%q obj=%+v", code, raw, obj)
	}
}

func TestServerStatusWaitCancelledPrintsNoJSON(t *testing.T) {
	fastStatusPoll(t)
	db := filepath.Join(t.TempDir(), "peekaboo.db")
	addGameCLI(t, db)
	addStatusServerRow(t, db, "minimal-game", "prod-1")
	clock := newStatusClock(8_000_000)
	h := hub.New(hub.WithClock(clock.Now))
	srv, err := statussock.Listen(db, h)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	done := startStatusRaw(ctx, "--game", "minimal-game", "--id", "prod-1", "--json", "--wait", "5s", "--db", db)
	time.Sleep(30 * time.Millisecond)
	cancel()
	r := awaitStatus(t, done)
	if r.code != 1 {
		t.Fatalf("cancelled wait exit = %d, want 1: out=%q err=%q", r.code, r.raw, r.stderr)
	}
	if r.raw != "" {
		t.Fatalf("cancelled wait printed stdout %q", r.raw)
	}

	already, cancelAlready := context.WithCancel(context.Background())
	cancelAlready()
	code, raw, _ := runStatusRawCtx(already, "--game", "minimal-game", "--id", "prod-1", "--json", "--wait", "5s", "--db", db)
	if code != 1 || raw != "" {
		t.Fatalf("pre-cancelled wait: code=%d out=%q", code, raw)
	}
}

func TestServeStartsAndStopsStatusSocket(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "peekaboo.db")
	cfg := filepath.Join(dir, "peekaboo.toml")
	body := fmt.Sprintf(`dev = true
roles_file = ""
[listen]
admin = "127.0.0.1:0"
agent = "127.0.0.1:0"
ingest = "127.0.0.1:0"
[db]
path = %q
`, db)
	if err := os.WriteFile(cfg, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var stderr bytes.Buffer
	done := make(chan int, 1)
	go func() {
		done <- serveCmd(ctx, []string{
			"--config", cfg, "--no-ui", "--helper-socket", "",
			"--adapters-dir", filepath.Join(dir, "adapters"),
		}, &stderr)
	}()

	stopAndLog := func() string {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
		}
		return stderr.String()
	}
	sock := statussock.Path(db)
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(sock); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("status socket %s did not appear: %s", sock, stopAndLog())
		}
		time.Sleep(20 * time.Millisecond)
	}
	// The hub is empty, but the socket must answer a real query.
	reply, err := statussock.Query(db, "minimal-game", "prod-1")
	if err != nil {
		t.Fatalf("query running server: %v: %s", err, stopAndLog())
	}
	if reply.Known {
		t.Fatalf("empty hub reply = %+v", reply)
	}
	cancel()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("serve exit = %d: %s", code, stderr.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("serve did not stop after context cancel")
	}
	if _, err := os.Stat(sock); !os.IsNotExist(err) {
		t.Fatalf("status socket remains after stop: %v", err)
	}
}

type statusClock struct {
	now time.Time
}

func newStatusClock(ms int64) *statusClock {
	return &statusClock{now: time.UnixMilli(ms)}
}

func (c *statusClock) Now() time.Time { return c.now }

func (c *statusClock) Advance(ms int64) {
	c.now = c.now.Add(time.Duration(ms) * time.Millisecond)
}

func validateAgainstSchema(t *testing.T, schemaPath string, data []byte) {
	t.Helper()
	rawSchema, err := os.ReadFile(schemaPath)
	if err != nil {
		t.Fatalf("read schema: %v", err)
	}
	var schema map[string]any
	if err := json.Unmarshal(rawSchema, &schema); err != nil {
		t.Fatalf("decode schema: %v", err)
	}
	var value any
	if err := json.Unmarshal(data, &value); err != nil {
		t.Fatalf("decode value for schema: %v (%q)", err, string(data))
	}
	root := schema
	var errs []string
	validateSchemaValue(schema, value, root, "$", &errs)
	if len(errs) > 0 {
		t.Fatalf("JSON does not match %s:\n%s\nvalue: %s", schemaPath, strings.Join(errs, "\n"), string(data))
	}
}

func validateSchemaValue(schema any, value any, root map[string]any, path string, errs *[]string) {
	m, ok := schema.(map[string]any)
	if !ok {
		if b, isBool := schema.(bool); isBool && !b {
			*errs = append(*errs, path+": schema false")
		}
		return
	}
	if ref, ok := m["$ref"].(string); ok {
		if !strings.HasPrefix(ref, "#/") {
			*errs = append(*errs, path+": unsupported ref "+ref)
			return
		}
		target := root
		for _, part := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
			target, ok = target[part].(map[string]any)
			if !ok {
				*errs = append(*errs, path+": unresolved ref "+ref)
				return
			}
		}
		validateSchemaValue(target, value, root, path, errs)
		return
	}
	if one, ok := m["oneOf"].([]any); ok {
		matches := 0
		for _, sub := range one {
			var subErrs []string
			validateSchemaValue(sub, value, root, path, &subErrs)
			if len(subErrs) == 0 {
				matches++
			}
		}
		if matches != 1 {
			*errs = append(*errs, fmt.Sprintf("%s: matched %d oneOf branches, want 1", path, matches))
		}
	}
	if typ, ok := m["type"]; ok {
		if !matchesSchemaType(typ, value) {
			*errs = append(*errs, fmt.Sprintf("%s: type %v does not allow %T", path, typ, value))
			return
		}
	}
	if c, ok := m["const"]; ok {
		if !reflect.DeepEqual(c, value) {
			*errs = append(*errs, fmt.Sprintf("%s: value %v is not const %v", path, value, c))
		}
	}
	if enum, ok := m["enum"].([]any); ok {
		found := false
		for _, item := range enum {
			if reflect.DeepEqual(item, value) {
				found = true
				break
			}
		}
		if !found {
			*errs = append(*errs, fmt.Sprintf("%s: value %v not in enum", path, value))
		}
	}
	if s, ok := value.(string); ok {
		if p, ok := m["pattern"].(string); ok {
			re, err := regexp.Compile(p)
			if err != nil {
				*errs = append(*errs, path+": bad schema pattern")
			} else if !re.MatchString(s) {
				*errs = append(*errs, fmt.Sprintf("%s: %q does not match %s", path, s, p))
			}
		}
		if maxLen, ok := m["maxLength"].(float64); ok && utf8.RuneCountInString(s) > int(maxLen) {
			*errs = append(*errs, fmt.Sprintf("%s: string too long", path))
		}
	}
	if n, ok := value.(float64); ok {
		if min, ok := m["minimum"].(float64); ok && n < min {
			*errs = append(*errs, fmt.Sprintf("%s: %v below minimum %v", path, n, min))
		}
	}
	if obj, ok := value.(map[string]any); ok {
		if req, ok := m["required"].([]any); ok {
			for _, key := range req {
				if _, present := obj[key.(string)]; !present {
					*errs = append(*errs, fmt.Sprintf("%s: missing required property %q", path, key))
				}
			}
		}
		props, _ := m["properties"].(map[string]any)
		for key, child := range obj {
			if propSchema, ok := props[key]; ok {
				validateSchemaValue(propSchema, child, root, path+"."+key, errs)
				continue
			}
			switch addl := m["additionalProperties"].(type) {
			case bool:
				if !addl {
					*errs = append(*errs, fmt.Sprintf("%s: unexpected property %q", path, key))
				}
			case map[string]any:
				validateSchemaValue(addl, child, root, path+"."+key, errs)
			}
		}
	}
	if arr, ok := value.([]any); ok {
		if items, ok := m["items"]; ok {
			for i, item := range arr {
				validateSchemaValue(items, item, root, fmt.Sprintf("%s[%d]", path, i), errs)
			}
		}
	}
}

func matchesSchemaType(typ any, value any) bool {
	check := func(t string) bool {
		switch t {
		case "object":
			_, ok := value.(map[string]any)
			return ok
		case "array":
			_, ok := value.([]any)
			return ok
		case "string":
			_, ok := value.(string)
			return ok
		case "boolean":
			_, ok := value.(bool)
			return ok
		case "integer":
			n, ok := value.(float64)
			return ok && n == float64(int64(n))
		case "number":
			_, ok := value.(float64)
			return ok
		case "null":
			return value == nil
		}
		return false
	}
	switch v := typ.(type) {
	case string:
		return check(v)
	case []any:
		for _, item := range v {
			if s, ok := item.(string); ok && check(s) {
				return true
			}
		}
		return false
	}
	return false
}
