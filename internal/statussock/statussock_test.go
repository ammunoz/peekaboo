package statussock_test

import (
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ammunoz/peekaboo/internal/hub"
	"github.com/ammunoz/peekaboo/internal/statussock"
)

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newFakeClock(ms int64) *fakeClock {
	return &fakeClock{t: time.UnixMilli(ms)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(ms int64) {
	c.mu.Lock()
	c.t = c.t.Add(time.Duration(ms) * time.Millisecond)
	c.mu.Unlock()
}

func testDBPath(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "peekaboo.db")
}

func startServer(t *testing.T, db string, h *hub.Hub) *statussock.Server {
	t.Helper()
	srv, err := statussock.Listen(db, h)
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	if srv == nil {
		t.Fatal("Listen returned nil server")
	}
	t.Cleanup(func() { _ = srv.Close() })
	return srv
}

func TestConnectedHelloHeartbeatAndHealth(t *testing.T) {
	db := testDBPath(t)
	clock := newFakeClock(1_000_000)
	h := hub.New(hub.WithClock(clock.Now))
	srv := startServer(t, db, h)

	if fi, err := os.Stat(srv.Path()); err != nil {
		t.Fatal(err)
	} else if fi.Mode().Perm() != 0o600 {
		t.Fatalf("socket mode = %o, want 600", fi.Mode().Perm())
	}

	h.Connect("my-game", "prod-1", "run-1", "dedicated")
	h.SetBuild("my-game", "prod-1", hub.BuildInfo{
		AppVersion: "1.2.3", BuildID: "abc123", Engine: "godot",
	}, "0.4.0", "deadbeef")
	h.SetInstance("my-game", "prod-1", "inst-1", 1234, clock.Now().UnixMilli())
	// Connected and hello received, but not declared yet: starting.
	r, err := statussock.Query(db, "my-game", "prod-1")
	if err != nil {
		t.Fatal(err)
	}
	if !r.Known || !r.Connected || !r.HelloReceived || r.Health != hub.HealthStarting {
		t.Fatalf("before declarations reply = %+v", r)
	}

	h.SetDeclared("my-game", "prod-1", "sha256:x", "sha256:y", nil)
	h.Heartbeat("my-game", "prod-1", 1)
	r, err = statussock.Query(db, "my-game", "prod-1")
	if err != nil {
		t.Fatal(err)
	}
	if !r.Known || !r.Connected || !r.HelloReceived || r.Health != hub.HealthOK {
		t.Fatalf("fresh heartbeat reply = %+v", r)
	}
	if r.GameVersion != "1.2.3" || r.BuildID != "abc123" ||
		r.AddonVersion != "0.4.0" || r.AddonCommit != "deadbeef" {
		t.Fatalf("build fields = %+v", r)
	}
	if r.ConnectedAt == 0 || r.LastSeen == 0 {
		t.Fatalf("timestamps = %+v", r)
	}

	clock.Advance(hub.DegradedAfterMS + 1)
	r, err = statussock.Query(db, "my-game", "prod-1")
	if err != nil {
		t.Fatal(err)
	}
	if r.Health != hub.HealthDegraded {
		t.Fatalf("health after degraded age = %q", r.Health)
	}

	clock.Advance(hub.UnresponsiveAfterMS)
	r, err = statussock.Query(db, "my-game", "prod-1")
	if err != nil {
		t.Fatal(err)
	}
	// A half-open connection stays Connected until the heartbeat goes stale.
	if !r.Connected || r.Health != hub.HealthUnresponsive {
		t.Fatalf("unresponsive reply = %+v", r)
	}
}

func TestConnectedBeforeHello(t *testing.T) {
	db := testDBPath(t)
	h := hub.New()
	startServer(t, db, h)
	h.Connect("my-game", "prod-1", "run-1", "dedicated")
	r, err := statussock.Query(db, "my-game", "prod-1")
	if err != nil {
		t.Fatal(err)
	}
	if !r.Known || !r.Connected || r.HelloReceived {
		t.Fatalf("reply = %+v, want known connected without hello", r)
	}
	if r.Health != hub.HealthStarting {
		t.Fatalf("health = %q, want starting", r.Health)
	}
	if r.BuildID != "" || r.GameVersion != "" {
		t.Fatalf("build fields before hello = %+v", r)
	}
}

func TestDisconnectedKeepsBuildButNotConnected(t *testing.T) {
	db := testDBPath(t)
	clock := newFakeClock(2_000_000)
	h := hub.New(hub.WithClock(clock.Now))
	startServer(t, db, h)
	h.Connect("my-game", "prod-1", "run-1", "dedicated")
	h.SetBuild("my-game", "prod-1", hub.BuildInfo{AppVersion: "1.2.3", BuildID: "abc123"}, "0.4.0", "deadbeef")
	h.SetInstance("my-game", "prod-1", "inst-1", 0, clock.Now().UnixMilli())
	h.SetDeclared("my-game", "prod-1", "sha256:x", "sha256:y", nil)
	h.Heartbeat("my-game", "prod-1", 1)
	if err := h.Disconnect("my-game", "prod-1", true, "stopped"); err != nil {
		t.Fatal(err)
	}
	r, err := statussock.Query(db, "my-game", "prod-1")
	if err != nil {
		t.Fatal(err)
	}
	if !r.Known || r.Connected {
		t.Fatalf("disconnected reply = %+v, want known not connected", r)
	}
	if r.BuildID != "abc123" || r.GameVersion != "1.2.3" ||
		r.AddonVersion != "0.4.0" || r.AddonCommit != "deadbeef" {
		t.Fatalf("last build not kept: %+v", r)
	}
	if !r.HelloReceived {
		t.Fatalf("hello_received = false after disconnect: %+v", r)
	}
}

func TestUnknownServer(t *testing.T) {
	db := testDBPath(t)
	startServer(t, db, hub.New())
	r, err := statussock.Query(db, "my-game", "prod-1")
	if err != nil {
		t.Fatal(err)
	}
	if r.Known || r.Connected || r.HelloReceived || r.Health != "" || r.BuildID != "" {
		t.Fatalf("unknown reply = %+v", r)
	}
}

func TestStaleSocketReplaced(t *testing.T) {
	db := testDBPath(t)
	path := statussock.Path(db)
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	ln.SetUnlinkOnClose(false)
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(path); err != nil || fi.Mode()&os.ModeSocket == 0 {
		t.Fatalf("stale socket not present: %v %v", fi, err)
	}
	srv, err := statussock.Listen(db, hub.New())
	if err != nil {
		t.Fatalf("Listen over stale socket: %v", err)
	}
	defer srv.Close()
	if _, err := statussock.Query(db, "my-game", "prod-1"); err != nil {
		t.Fatalf("Query after replacing stale socket: %v", err)
	}
}

func TestNonSocketPathDisabledWithoutError(t *testing.T) {
	db := testDBPath(t)
	path := statussock.Path(db)
	if err := os.WriteFile(path, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	srv, err := statussock.Listen(db, hub.New())
	if err != nil {
		t.Fatalf("Listen on non-socket: %v", err)
	}
	if srv != nil {
		t.Fatal("Listen on non-socket returned a server")
	}
	raw, err := os.ReadFile(path)
	if err != nil || string(raw) != "keep" {
		t.Fatalf("non-socket file changed: %q (%v)", raw, err)
	}
}

func TestBadAndOversizeRequestsRejected(t *testing.T) {
	db := testDBPath(t)
	srv := startServer(t, db, hub.New())

	rawRequest := func(body string) []byte {
		t.Helper()
		conn, err := net.Dial("unix", srv.Path())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
		if _, err := io.WriteString(conn, body); err != nil {
			t.Fatal(err)
		}
		if cw, ok := conn.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		}
		raw, _ := io.ReadAll(conn)
		return raw
	}
	if got := rawRequest("{not json"); len(got) != 0 {
		t.Fatalf("bad JSON reply = %q", got)
	}
	if got := rawRequest(`{"schema":2,"game_id":"my-game","server_id":"prod-1"}`); len(got) != 0 {
		t.Fatalf("bad schema reply = %q", got)
	}
	if got := rawRequest(`{"schema":1,"game_id":"my-game","server_id":"` + strings.Repeat("a", 5000) + `"}`); len(got) != 0 {
		t.Fatalf("oversize reply = %q", got)
	}
}

func TestPathTooLong(t *testing.T) {
	long := filepath.Join(t.TempDir(), strings.Repeat("a", 100))
	if _, err := statussock.Listen(long, hub.New()); !errors.Is(err, statussock.ErrPathTooLong) {
		t.Fatalf("Listen long path err = %v, want ErrPathTooLong", err)
	}
	if _, err := statussock.Query(long, "my-game", "prod-1"); !errors.Is(err, statussock.ErrPathTooLong) {
		t.Fatalf("Query long path err = %v, want ErrPathTooLong", err)
	}
}

func TestConcurrentRequests(t *testing.T) {
	db := testDBPath(t)
	clock := newFakeClock(3_000_000)
	h := hub.New(hub.WithClock(clock.Now))
	startServer(t, db, h)
	h.Connect("my-game", "prod-1", "run-1", "dedicated")
	h.SetBuild("my-game", "prod-1", hub.BuildInfo{AppVersion: "1.0", BuildID: "b1"}, "0.1", "abc")
	h.SetInstance("my-game", "prod-1", "inst-1", 0, clock.Now().UnixMilli())

	const n = 24
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := statussock.Query(db, "my-game", "prod-1")
			if err != nil {
				errs <- err
				return
			}
			if !r.Known || r.BuildID != "b1" {
				errs <- errors.New("unexpected reply")
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}
