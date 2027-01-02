package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/ammunoz/peekaboo/internal/ops"
	"github.com/ammunoz/peekaboo/internal/release"
)

type cliFakeRunner struct {
	mu         sync.Mutex
	exists     bool
	running    bool
	release    string
	policy     string
	container  string
	stopFile   string
	broken     map[string]bool
	upErr      error
	healthyErr error
	stopCalls  int
}

func newCLIFakeRunner(stopFile string) *cliFakeRunner {
	return &cliFakeRunner{policy: "unless-stopped", stopFile: stopFile, broken: map[string]bool{}}
}

func (f *cliFakeRunner) Inspect(ctx context.Context) (release.RunningInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.exists {
		return release.RunningInfo{}, nil
	}
	return release.RunningInfo{
		Exists: true, Running: f.running, ReleaseID: f.release,
		RestartPolicy: f.policy, ContainerID: f.container,
	}, nil
}

func (f *cliFakeRunner) SetRestart(ctx context.Context, containerID, policy string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.exists || (containerID != "" && containerID != f.container) {
		return errors.New("no such container")
	}
	f.policy = policy
	return nil
}

func (f *cliFakeRunner) WaitExit(ctx context.Context, containerID string, timeout time.Duration) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.exists || !f.running {
		return true, nil
	}
	if f.stopFile != "" {
		if _, err := os.Lstat(f.stopFile); err == nil {
			f.running = false
			return true, nil
		}
	}
	return false, nil
}

func (f *cliFakeRunner) Stop(ctx context.Context, timeout time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stopCalls++
	if f.exists {
		f.running = false
	}
	return nil
}

func (f *cliFakeRunner) Up(ctx context.Context, releaseID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.upErr != nil {
		return f.upErr
	}
	f.exists = true
	f.running = true
	f.release = releaseID
	f.container = "cid-1"
	f.policy = "unless-stopped"
	return nil
}

func (f *cliFakeRunner) Healthy(ctx context.Context, releaseID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.healthyErr != nil {
		return f.healthyErr
	}
	if !f.exists || !f.running {
		return errors.New("container is not running")
	}
	if f.release != releaseID {
		return fmt.Errorf("container runs %s, expected %s", f.release, releaseID)
	}
	if f.broken[releaseID] {
		return fmt.Errorf("release %s is unhealthy", releaseID)
	}
	return nil
}

type releaseEnv struct {
	t         *testing.T
	base      string
	configDir string
	cfg       *release.Config
	fake      *cliFakeRunner
	runnerDir string
}

func setupReleaseEnv(t *testing.T) *releaseEnv {
	t.Helper()
	base := t.TempDir()
	configDir := filepath.Join(base, "releases.d")
	if err := os.MkdirAll(configDir, 0o755); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(base, "var", "releases", "minimal-game.prod-1")
	runDir := filepath.Join(base, "run")
	statusFile := filepath.Join(runDir, "status.json")
	drainFile := filepath.Join(runDir, "drain")
	stopFile := filepath.Join(runDir, "stop")
	composeDir := filepath.Join(base, "compose")
	text := fmt.Sprintf(`
game_id = "minimal-game"
server_id = "prod-1"
root = %q
keep = 3
web = true

[game]
status_file = %q
status_max_age = "30s"
drain_file = %q
drain_timeout = "1s"
stop_file = %q
stop_timeout = "1s"

[compose]
project = "game-host"
directory = %q
files = ["docker-compose.yml"]
env_file = ".env"
service = "game"
health_timeout = "6s"
`, root, statusFile, drainFile, stopFile, composeDir)
	cfgPath := filepath.Join(configDir, "minimal-game.prod-1.toml")
	if err := os.WriteFile(cfgPath, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := release.ParseConfig([]byte(text))
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	fake := newCLIFakeRunner(stopFile)
	oldFactory := engineFactory
	oldRunDir := releaseRunDir
	oldRoot := triggerRequireRoot
	oldTimeout := triggerTimeout
	oldPoll := triggerPoll
	oldSystemctl := systemctlBin
	oldShutdownDir := release.ShutdownFlagDir
	oldSystemctlPath := release.SystemctlPath
	engineFactory = func(c *release.Config) *release.Engine {
		e := release.NewEngine(c)
		e.Runner = fake
		e.LockTimeout = 80 * time.Millisecond
		e.Log = func(string, ...any) {}
		e.ShutdownWait = time.Millisecond
		e.ShutdownLockTimeout = 20 * time.Millisecond
		return e
	}
	release.ShutdownFlagDir = filepath.Join(base, "run", "peekaboo-release")
	releaseRunDir = filepath.Join(base, "run-ctl", "release")
	triggerRequireRoot = false
	triggerTimeout = 100 * time.Millisecond
	triggerPoll = 5 * time.Millisecond
	t.Cleanup(func() {
		engineFactory = oldFactory
		releaseRunDir = oldRunDir
		triggerRequireRoot = oldRoot
		triggerTimeout = oldTimeout
		triggerPoll = oldPoll
		systemctlBin = oldSystemctl
		release.ShutdownFlagDir = oldShutdownDir
		release.SystemctlPath = oldSystemctlPath
	})
	env := &releaseEnv{t: t, base: base, configDir: configDir, cfg: cfg, fake: fake, runnerDir: releaseRunDir}
	env.setStatus(0, true, "1.0", "build-1")
	return env
}

func (e *releaseEnv) setStatus(active int, draining bool, version, build string) {
	e.t.Helper()
	dir := filepath.Dir(e.cfg.Game.StatusFile)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		e.t.Fatal(err)
	}
	body := fmt.Sprintf(`{"schema":1,"active_matches":%d,"draining":%t,"version":%q,"build_id":%q}`,
		active, draining, version, build)
	if err := os.WriteFile(e.cfg.Game.StatusFile, []byte(body), 0o644); err != nil {
		e.t.Fatal(err)
	}
}

func (e *releaseEnv) pack(commit, metadata, serverBody, webBody string) ([]byte, string) {
	e.t.Helper()
	serverDir := e.t.TempDir()
	if err := os.WriteFile(filepath.Join(serverDir, "game"), []byte(serverBody), 0o755); err != nil {
		e.t.Fatal(err)
	}
	webDir := ""
	if webBody != "" {
		webDir = e.t.TempDir()
		if err := os.WriteFile(filepath.Join(webDir, "index.html"), []byte(webBody), 0o644); err != nil {
			e.t.Fatal(err)
		}
	}
	var buf bytes.Buffer
	if err := release.Pack(release.PackOptions{
		ServerDir: serverDir, WebDir: webDir, Commit: commit, Metadata: metadata, Out: &buf,
	}); err != nil {
		e.t.Fatalf("Pack: %v", err)
	}
	sum := sha256.Sum256(buf.Bytes())
	return buf.Bytes(), hex.EncodeToString(sum[:])
}

func runReleaseCmd(t *testing.T, stdin string, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code := releaseCmd(args, strings.NewReader(stdin), &out, &errOut)
	return code, out.String(), errOut.String()
}

func decodeResult(t *testing.T, stdout string) resultJSON {
	t.Helper()
	trimmed := strings.TrimSpace(stdout)
	if strings.Contains(trimmed, "\n") {
		t.Fatalf("result is not one line: %q", stdout)
	}
	var r resultJSON
	dec := json.NewDecoder(strings.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		t.Fatalf("result JSON: %v (%q)", err, stdout)
	}
	return r
}

func validateResultJSON(t *testing.T, stdout string) {
	t.Helper()
	validateAgainstSchema(t, filepath.Join("..", "..", "contracts", "release-result.schema.json"), []byte(strings.TrimSpace(stdout)))
}

func TestVersionCommand(t *testing.T) {
	oldV, oldC := version, commit
	version, commit = "0.2.0", "abcdef123456"
	t.Cleanup(func() { version, commit = oldV, oldC })
	code, out, errOut := runCLI(t, "version")
	if code != 0 || out != "peekaboo-ctl 0.2.0 (abcdef123456)\n" || errOut != "" {
		t.Fatalf("version = %d %q %q", code, out, errOut)
	}
	code, out, errOut = runCLI(t, "version", "--json")
	if code != 0 || strings.TrimSpace(out) != `{"version":"0.2.0","commit":"abcdef123456"}` || errOut != "" {
		t.Fatalf("version --json = %d %q %q", code, out, errOut)
	}
	if code, _, _ := runCLI(t, "version", "--bogus"); code != 2 {
		t.Fatalf("version bad arg = %d", code)
	}
	// Help lists the release and version commands.
	code, out, _ = runCLI(t, "help")
	if code != 0 || !strings.Contains(out, "release") || !strings.Contains(out, "version") {
		t.Fatalf("help = %d %q", code, out)
	}
}

func TestReleaseStageApplyRollbackDiscardAndHold(t *testing.T) {
	env := setupReleaseEnv(t)
	baseArgs := []string{"--game", "minimal-game", "--server", "prod-1", "--config-dir", env.configDir}

	archive, sha := env.pack("abcdef1234567", "first", "server-first", "<h1>first</h1>")
	args := append([]string{"stage"}, baseArgs...)
	args = append(args, "--sha256", sha)
	code, out, errOut := runReleaseCmd(t, string(archive), args...)
	if code != 0 {
		t.Fatalf("stage = %d out=%s err=%s", code, out, errOut)
	}
	validateResultJSON(t, out)
	first := decodeResult(t, out)
	if first.Result != release.ResultStaged || !first.Changed || first.Release == nil || first.Waiting == nil ||
		first.Release.ID != first.Waiting.ID || first.Release.Commit != "abcdef1234567" {
		t.Fatalf("stage result = %+v", first)
	}
	firstID := first.Release.ID

	// Status is Docker-free and includes the game report.
	code, out, errOut = runReleaseCmd(t, "", append([]string{"status"}, baseArgs...)...)
	if code != 0 || errOut != "" {
		t.Fatalf("status = %d %q %s", code, out, errOut)
	}
	validateResultJSON(t, out)
	st := decodeResult(t, out)
	if st.Result != release.ResultStatus || st.Game == nil || st.Game.Held || st.Game.Running != nil ||
		st.Game.Status == nil || !st.Game.Status.Known || !st.Game.Status.Drained ||
		st.Game.Status.Version != "1.0" || st.Waiting == nil || st.Waiting.ID != firstID {
		t.Fatalf("status result = %+v game=%+v", st, st.Game)
	}

	// Probe reports pending, drained, version and previous from the state.
	code, out, errOut = runReleaseCmd(t, "", append([]string{"probe"}, baseArgs...)...)
	if code != 0 || errOut != "" {
		t.Fatalf("probe = %d %q %s", code, out, errOut)
	}
	var probe ops.Probe
	if err := json.Unmarshal([]byte(out), &probe); err != nil {
		t.Fatalf("probe JSON: %v (%q)", err, out)
	}
	if probe.Pending != true || !probe.Drained || probe.Version != "1.0" || probe.Previous != "" || probe.Unit != "active" {
		t.Fatalf("probe = %+v", probe)
	}

	// Apply the waiting release.
	code, out, errOut = runReleaseCmd(t, "", append([]string{"apply"}, baseArgs...)...)
	if code != 0 {
		t.Fatalf("apply = %d out=%s err=%s", code, out, errOut)
	}
	validateResultJSON(t, out)
	ap := decodeResult(t, out)
	if ap.Result != release.ResultApplied || !ap.Changed || ap.Current == nil || ap.Current.ID != firstID ||
		ap.Waiting != nil || ap.Previous != nil {
		t.Fatalf("apply result = %+v", ap)
	}
	if got, running, _ := env.fake.runningReleaseForTest(); got != firstID || !running {
		t.Fatalf("running after apply = %q %v", got, running)
	}

	// A second release with --apply uses the same connection; previous is set.
	archive2, sha2 := env.pack("1234567890abc", "second", "server-second", "<h1>second</h1>")
	args2 := append([]string{"stage"}, baseArgs...)
	args2 = append(args2, "--sha256", sha2, "--apply")
	code, out, errOut = runReleaseCmd(t, string(archive2), args2...)
	if code != 0 {
		t.Fatalf("stage --apply = %d out=%s err=%s", code, out, errOut)
	}
	validateResultJSON(t, out)
	secondApply := decodeResult(t, out)
	if secondApply.Result != release.ResultApplied || secondApply.Current == nil ||
		secondApply.Current.Commit != "1234567890abc" || secondApply.Previous == nil || secondApply.Previous.ID != firstID ||
		secondApply.Release == nil || secondApply.Release.ID != secondApply.Current.ID {
		t.Fatalf("stage --apply result = %+v", secondApply)
	}

	// Probe now reports the previous release id and no pending release.
	code, out, _ = runReleaseCmd(t, "", append([]string{"probe"}, baseArgs...)...)
	_ = json.Unmarshal([]byte(out), &probe)
	if probe.Pending != nil || probe.Previous != firstID {
		t.Fatalf("probe after second apply = %+v", probe)
	}

	// Rollback switches to first and empties previous.
	code, out, errOut = runReleaseCmd(t, "", append([]string{"rollback"}, baseArgs...)...)
	if code != 0 {
		t.Fatalf("rollback = %d out=%s err=%s", code, out, errOut)
	}
	validateResultJSON(t, out)
	rb := decodeResult(t, out)
	if rb.Result != release.ResultRolledBack || rb.Current == nil || rb.Current.ID != firstID || rb.Previous != nil || rb.Waiting != nil {
		t.Fatalf("rollback result = %+v", rb)
	}

	// A repeat with no previous returns the idempotent rolled_back.
	code, out, _ = runReleaseCmd(t, "", append([]string{"rollback"}, baseArgs...)...)
	repeat := decodeResult(t, out)
	if code != 0 || repeat.Result != release.ResultRolledBack || repeat.Changed {
		t.Fatalf("repeat rollback = %d %+v", code, repeat)
	}

	// Stage a third release and discard it.
	archive3, _ := env.pack("fedcba9876543", "third", "server-third", "<h1>third</h1>")
	code, out, errOut = runReleaseCmd(t, string(archive3), append([]string{"stage"}, baseArgs...)...)
	if code != 0 {
		t.Fatalf("stage third = %d %s", code, errOut)
	}
	third := decodeResult(t, out)
	code, out, errOut = runReleaseCmd(t, "", append([]string{"discard"}, baseArgs...)...)
	if code != 0 {
		t.Fatalf("discard = %d %s", code, errOut)
	}
	validateResultJSON(t, out)
	dc := decodeResult(t, out)
	if dc.Result != release.ResultDiscarded || !dc.Changed || dc.Waiting != nil ||
		dc.Release == nil || dc.Release.ID != third.Release.ID {
		t.Fatalf("discard = %+v", dc)
	}

	// Hold set/clear and apply while held waits with held.
	code, out, errOut = runReleaseCmd(t, "", append([]string{"hold", "set"}, baseArgs...)...)
	if code != 0 {
		t.Fatalf("hold set = %d %s", code, errOut)
	}
	validateResultJSON(t, out)
	hs := decodeResult(t, out)
	if hs.Result != release.ResultIdle || !hs.Changed || hs.Message != "hold set" {
		t.Fatalf("hold set = %+v", hs)
	}
	if _, err := os.Lstat(env.cfg.HoldFile); err != nil {
		t.Fatalf("hold file: %v", err)
	}
	archive4, _ := env.pack("aaaabbbbcccc", "fourth", "server-fourth", "<h1>fourth</h1>")
	if code, _, errOut = runReleaseCmd(t, string(archive4), append([]string{"stage"}, baseArgs...)...); code != 0 {
		t.Fatalf("stage fourth = %d %s", code, errOut)
	}
	code, out, _ = runReleaseCmd(t, "", append([]string{"apply"}, baseArgs...)...)
	validateResultJSON(t, out)
	held := decodeResult(t, out)
	if code != 4 || held.Result != release.ResultWaiting || held.Reason != release.ReasonHeld || held.Changed {
		t.Fatalf("apply held = %d %+v", code, held)
	}
	// Rollback is refused while held (exit 3). Need a previous release for this check.
	code, out, _ = runReleaseCmd(t, "", append([]string{"rollback"}, baseArgs...)...)
	validateResultJSON(t, out)
	ref := decodeResult(t, out)
	if code != 3 || ref.Result != release.ResultRefused || ref.Reason != release.ReasonHeld {
		t.Fatalf("rollback held = %d %+v", code, ref)
	}
	code, out, errOut = runReleaseCmd(t, "", append([]string{"hold", "clear"}, baseArgs...)...)
	if code != 0 {
		t.Fatalf("hold clear = %d %s", code, errOut)
	}
	if hc := decodeResult(t, out); hc.Result != release.ResultIdle || !hc.Changed || hc.Message != "hold cleared" {
		t.Fatalf("hold clear = %+v", hc)
	}
	// Apply with --force and --override-hold succeeds.
	code, out, errOut = runReleaseCmd(t, "", append(append([]string{"apply"}, baseArgs...), "--force", "--override-hold")...)
	if code != 0 {
		t.Fatalf("apply override = %d %s %s", code, out, errOut)
	}

	// Not drained returns waiting/game_running (exit 4).
	env.setStatus(2, false, "1.0", "build-2")
	archive5, _ := env.pack("ddddeeeeffff", "fifth", "server-fifth", "<h1>fifth</h1>")
	if code, _, errOut = runReleaseCmd(t, string(archive5), append([]string{"stage"}, baseArgs...)...); code != 0 {
		t.Fatalf("stage fifth = %d %s", code, errOut)
	}
	code, out, _ = runReleaseCmd(t, "", append([]string{"apply"}, baseArgs...)...)
	validateResultJSON(t, out)
	waiting := decodeResult(t, out)
	if code != 4 || waiting.Result != release.ResultWaiting || waiting.Reason != release.ReasonGameRunning {
		t.Fatalf("apply running = %d %+v", code, waiting)
	}
	env.setStatus(0, true, "1.0", "build-3")
}

func (f *cliFakeRunner) runningReleaseForTest() (string, bool, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.release, f.running, f.policy
}

func TestReleaseRollbackRefusedAndNoPrevious(t *testing.T) {
	env := setupReleaseEnv(t)
	baseArgs := []string{"--game", "minimal-game", "--server", "prod-1", "--config-dir", env.configDir}
	// No releases at all: rollback refused with no_previous.
	code, out, _ := runReleaseCmd(t, "", append([]string{"rollback"}, baseArgs...)...)
	validateResultJSON(t, out)
	ref := decodeResult(t, out)
	if code != 3 || ref.Result != release.ResultRefused || ref.Reason != release.ReasonNoPrevious {
		t.Fatalf("rollback no previous = %d %+v", code, ref)
	}
	// First release applied: still no previous.
	archive, _ := env.pack("abcdef1234567", "first", "server-first", "<h1>first</h1>")
	if code, _, errOut := runReleaseCmd(t, string(archive), append([]string{"stage"}, baseArgs...)...); code != 0 {
		t.Fatalf("stage = %d %s", code, errOut)
	}
	if code, _, errOut := runReleaseCmd(t, "", append([]string{"apply"}, baseArgs...)...); code != 0 {
		t.Fatalf("apply = %d %s", code, errOut)
	}
	code, out, _ = runReleaseCmd(t, "", append([]string{"rollback"}, baseArgs...)...)
	validateResultJSON(t, out)
	ref = decodeResult(t, out)
	if code != 3 || ref.Result != release.ResultRefused || ref.Reason != release.ReasonNoPrevious {
		t.Fatalf("rollback first = %d %+v", code, ref)
	}
}

func TestReleaseRejectedBusyAndErrors(t *testing.T) {
	env := setupReleaseEnv(t)
	baseArgs := []string{"--game", "minimal-game", "--server", "prod-1", "--config-dir", env.configDir}

	// Bad archive: rejected, exit 7, nothing changed.
	code, out, _ := runReleaseCmd(t, "not a tar archive", append([]string{"stage"}, baseArgs...)...)
	validateResultJSON(t, out)
	rej := decodeResult(t, out)
	if code != 7 || rej.Result != release.ResultRejected || rej.Changed {
		t.Fatalf("rejected stage = %d %+v", code, rej)
	}

	// Wrong sha256: rejected.
	archive, _ := env.pack("abcdef1234567", "first", "server-first", "<h1>web</h1>")
	args := append([]string{"stage"}, baseArgs...)
	args = append(args, "--sha256", strings.Repeat("0", 64))
	code, out, _ = runReleaseCmd(t, string(archive), args...)
	if code != 7 || decodeResult(t, out).Result != release.ResultRejected {
		t.Fatalf("bad sha stage = %d %s", code, out)
	}

	// Config error: error result exit 1.
	code, out, _ = runReleaseCmd(t, "", "status", "--game", "minimal-game", "--server", "missing", "--config-dir", env.configDir)
	validateResultJSON(t, out)
	er := decodeResult(t, out)
	if code != 1 || er.Result != release.ResultError || er.Message == "" {
		t.Fatalf("missing config = %d %+v", code, er)
	}

	// Busy lock: apply returns busy exit 8 and fills the result shape.
	if code, out, _ = runReleaseCmd(t, string(archive), append([]string{"stage"}, baseArgs...)...); code != 0 {
		t.Fatalf("stage = %d %s", code, out)
	}
	lock, err := release.TryLock(env.cfg.LockFile)
	if err != nil {
		t.Fatalf("TryLock: %v", err)
	}
	code, out, _ = runReleaseCmd(t, "", append([]string{"apply"}, baseArgs...)...)
	validateResultJSON(t, out)
	busy := decodeResult(t, out)
	if code != 8 || busy.Result != release.ResultBusy || busy.Changed {
		t.Fatalf("busy apply = %d %+v", code, busy)
	}
	// Status takes no lock and still succeeds.
	code, out, _ = runReleaseCmd(t, "", append([]string{"status"}, baseArgs...)...)
	if code != 0 || decodeResult(t, out).Result != release.ResultStatus {
		t.Fatalf("status while busy = %d %s", code, out)
	}
	if err := lock.Release(); err != nil {
		t.Fatal(err)
	}

	// Usage errors exit 2 with no stdout.
	cases := [][]string{
		{"stage", "--game", "minimal-game", "--server", "prod-1", "--bogus", "x"},
		{"stage", "--game", "Bad_ID", "--server", "prod-1"},
		{"apply", "--game", "minimal-game"},
		{"apply", "--game", "minimal-game", "--server", "prod-1", "extra"},
		{"stage", "--game", "minimal-game", "--server", "prod-1", "--sha256", "xyz"},
		{"hold", "bogus", "--game", "minimal-game", "--server", "prod-1"},
		{"trigger", "tick", "--game", "minimal-game", "--server", "prod-1"},
		{"run", "minimal-game.prod-1.bogus"},
		{"run", "minimal-game.prod.1.tick"},
	}
	for _, args := range cases {
		code, out, errOut := runReleaseCmd(t, "", args...)
		if code != 2 || out != "" || errOut == "" {
			t.Fatalf("usage %v = %d out=%q err=%q", args, code, out, errOut)
		}
	}
}

func TestReleaseAdapterOutputParses(t *testing.T) {
	env := setupReleaseEnv(t)
	args := []string{"adapter", "--game", "minimal-game", "--server", "prod-1", "--config-dir", env.configDir}
	code, out, errOut := runReleaseCmd(t, "", args...)
	if code != 0 || errOut != "" {
		t.Fatalf("adapter = %d %q %q", code, out, errOut)
	}
	a, err := ops.ParseAdapter([]byte(out), "minimal-game.prod-1.toml")
	if err != nil {
		t.Fatalf("ParseAdapter generated adapter: %v\n%s", err, out)
	}
	if a.GameID != "minimal-game" || a.ServerID != "prod-1" ||
		a.HoldFile != env.cfg.HoldFile || a.NativeLock != env.cfg.LockFile {
		t.Fatalf("adapter fields = %+v", a)
	}
	if len(a.Probe) < 3 || a.Probe[1] != "release" || a.Probe[2] != "probe" {
		t.Fatalf("adapter probe = %v", a.Probe)
	}
	for _, name := range []string{ops.ActionRestart, ops.ActionApplyPending, ops.ActionRollback, ops.ActionDiscardPending} {
		act, ok := a.Actions[name]
		if !ok {
			t.Fatalf("adapter missing action %s\n%s", name, out)
		}
		if act.Timeout != 30*time.Second {
			t.Fatalf("action %s timeout = %s", name, act.Timeout)
		}
		found := false
		for _, arg := range act.Argv {
			if arg == "trigger" {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("action %s argv = %v", name, act.Argv)
		}
	}
	if !a.HoldCapable() {
		t.Fatal("generated adapter is not hold capable")
	}
}

func TestReleaseConfigParses(t *testing.T) {
	base := t.TempDir()
	text := fmt.Sprintf(`
game_id = "my-game"
server_id = "prod-1"
root = %q
lock_file = %q
hold_file = %q
keep = 3
web = true

[limits]
archive_bytes = 536870912
file_bytes = 268435456
files = 256

[game]
status_file = %q
status_max_age = "10s"
drain_file = %q
drain_timeout = "5s"
stop_file = %q
stop_timeout = "5s"

[compose]
project = "game-host"
directory = %q
files = ["docker-compose.yml"]
env_file = ".env"
service = "game"
health_timeout = "60s"
`, filepath.Join(base, "root"), filepath.Join(base, "root", "lock"), filepath.Join(base, "root", "hold"),
		filepath.Join(base, "run", "status.json"), filepath.Join(base, "run", "drain"), filepath.Join(base, "run", "stop"),
		filepath.Join(base, "compose"))
	cfg, err := release.ParseConfig([]byte(text))
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	if cfg.GameID != "my-game" || cfg.ServerID != "prod-1" || cfg.Keep != 3 || !cfg.Web ||
		cfg.Limits.ArchiveBytes != 536870912 || cfg.Game.StatusMaxAge != 10*time.Second ||
		cfg.Compose.HealthTimeout != 60*time.Second {
		t.Fatalf("config = %+v", cfg)
	}
	// Unknown keys are rejected.
	if _, err := release.ParseConfig([]byte(strings.Replace(text, "keep = 3", "keep = 3\nbogus = true", 1))); err == nil {
		t.Fatal("ParseConfig accepted unknown key")
	}
}

func scriptFile(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "systemctl")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestReleaseTrigger(t *testing.T) {
	env := setupReleaseEnv(t)
	path := filepath.Join(releaseRunDir, "minimal-game.prod-1.apply.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	oldBody := `{"schema":1,"result":"applied","reason":"","changed":true,"release":null,"current":null,"previous":null,"waiting":null,"message":"old","invocation_id":"00000000000000000000000000000000"}` + "\n"
	if err := os.WriteFile(path, []byte(oldBody), 0o644); err != nil {
		t.Fatal(err)
	}

	// Systemctl does nothing: prints started after the poll timeout, exit 0.
	systemctlBin = scriptFile(t, "exit 0\n")
	code, out, errOut := runReleaseCmd(t, "", "trigger", "apply", "--game", "minimal-game", "--server", "prod-1")
	if code != 0 || errOut != "" || strings.TrimSpace(out) != `{"schema":1,"result":"started"}` {
		t.Fatalf("trigger started = %d %q %q", code, out, errOut)
	}
	validateResultJSON(t, out)

	// Systemctl writes a new waiting result: trigger prints it and exits 0 for waiting.
	newBody := `{"schema":1,"result":"waiting","reason":"game_running","changed":false,"release":null,"current":null,"previous":null,"waiting":null,"message":"game is running","invocation_id":"11111111111111111111111111111111"}`
	systemctlBin = scriptFile(t, fmt.Sprintf("printf '%%s\\n' %q > %q\nexit 0\n", newBody, path))
	code, out, errOut = runReleaseCmd(t, "", "trigger", "apply", "--game", "minimal-game", "--server", "prod-1")
	if code != 0 || errOut != "" || strings.TrimSpace(out) != newBody {
		t.Fatalf("trigger waiting = %d %q %q", code, out, errOut)
	}
	validateResultJSON(t, out)

	// Stored refusal exits 3 and prints the stored JSON.
	refused := `{"schema":1,"result":"refused","reason":"no_previous","changed":false,"release":null,"current":null,"previous":null,"waiting":null,"message":"no previous release","invocation_id":"22222222222222222222222222222222"}`
	systemctlBin = scriptFile(t, fmt.Sprintf("printf '%%s\\n' %q > %q\nexit 0\n", refused, path))
	code, out, _ = runReleaseCmd(t, "", "trigger", "apply", "--game", "minimal-game", "--server", "prod-1")
	if code != 3 || strings.TrimSpace(out) != refused {
		t.Fatalf("trigger refused = %d %q", code, out)
	}
	validateResultJSON(t, out)

	// A failing systemctl prints an error result and exits 1.
	systemctlBin = scriptFile(t, "echo 'unit failed' >&2\nexit 1\n")
	code, out, _ = runReleaseCmd(t, "", "trigger", "restart", "--game", "minimal-game", "--server", "prod-1")
	validateResultJSON(t, out)
	trigErr := decodeResult(t, out)
	if code != 1 || trigErr.Result != release.ResultError || !strings.Contains(trigErr.Message, "unit failed") {
		t.Fatalf("trigger systemctl failure = %d %+v", code, trigErr)
	}
	_ = env
}

func TestReleaseRunWritesResultFile(t *testing.T) {
	env := setupReleaseEnv(t)
	runArgs := []string{"run", "minimal-game.prod-1.tick", "--config-dir", env.configDir}
	t.Setenv("INVOCATION_ID", "abcdefabcdefabcdefabcdefabcdefab")
	code, out, errOut := runReleaseCmd(t, "", runArgs...)
	if code != 0 || out != "" || errOut != "" {
		t.Fatalf("run tick = %d %q %q", code, out, errOut)
	}
	path := filepath.Join(releaseRunDir, "minimal-game.prod-1.tick.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("result file: %v", err)
	}
	validateResultJSON(t, string(raw))
	var got resultJSON
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.Result != release.ResultIdle || got.InvocationID != "abcdefabcdefabcdefabcdefabcdefab" || got.Schema != 1 {
		t.Fatalf("run result = %+v", got)
	}
	info, err := os.Lstat(path)
	if err != nil || info.Mode().Perm() != 0o644 {
		t.Fatalf("result file mode = %v err=%v", info.Mode().Perm(), err)
	}
	dirInfo, err := os.Lstat(releaseRunDir)
	if err != nil || !dirInfo.IsDir() || dirInfo.Mode()&os.ModeSymlink != 0 || dirInfo.Mode().Perm() != 0o755 {
		t.Fatalf("result dir = %v err=%v", dirInfo, err)
	}

	// Busy lock from tick exits 8 and still writes the result file.
	lock, err := release.TryLock(env.cfg.LockFile)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("INVOCATION_ID", "12345678901234567890123456789012")
	code, _, _ = runReleaseCmd(t, "", runArgs...)
	if err := lock.Release(); err != nil {
		t.Fatal(err)
	}
	if code != 8 {
		t.Fatalf("run tick busy = %d, want 8", code)
	}
	raw, _ = os.ReadFile(path)
	if r := decodeResult(t, string(raw)); r.Result != release.ResultBusy || r.InvocationID != "12345678901234567890123456789012" {
		t.Fatalf("run busy result = %+v", r)
	}

	// A config error still writes an error result and exits 1.
	badArgs := []string{"run", "minimal-game.missing.tick", "--config-dir", env.configDir}
	t.Setenv("INVOCATION_ID", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	code, _, _ = runReleaseCmd(t, "", badArgs...)
	if code != 1 {
		t.Fatalf("run config error = %d", code)
	}
	raw, err = os.ReadFile(filepath.Join(releaseRunDir, "minimal-game.missing.tick.json"))
	if err != nil {
		t.Fatal(err)
	}
	if r := decodeResult(t, string(raw)); r.Result != release.ResultError {
		t.Fatalf("run error result = %+v", r)
	}

	// Invalid instance is a usage error and writes no file.
	code, _, _ = runReleaseCmd(t, "", "run", "minimal-game.prod-1.nope")
	if code != 2 {
		t.Fatalf("run invalid verb = %d", code)
	}
}

func TestReleaseRunBootAndShutdownVerbs(t *testing.T) {
	env := setupReleaseEnv(t)
	baseArgs := []string{"--game", "minimal-game", "--server", "prod-1", "--config-dir", env.configDir}

	// First deploy a release so shutdown has a running game to stop.
	archive, _ := env.pack("abcdef1234567", "first", "server-first", "<h1>first</h1>")
	if code, _, errOut := runReleaseCmd(t, string(archive), append([]string{"stage"}, baseArgs...)...); code != 0 {
		t.Fatalf("stage = %d %s", code, errOut)
	}
	if code, out, errOut := runReleaseCmd(t, "", append([]string{"apply"}, baseArgs...)...); code != 0 {
		t.Fatalf("apply = %d %s %s", code, out, errOut)
	}
	flagPath := release.ShutdownFlagPath(env.cfg)

	// shutdown is a no-op unless systemctl reports exactly "stopping".
	release.SystemctlPath = scriptFile(t, "printf 'running\n'\nexit 0\n")
	stops := env.fake.stopCalls
	code, out, errOut := runReleaseCmd(t, "", "run", "minimal-game.prod-1.shutdown", "--config-dir", env.configDir)
	if code != 0 || out != "" || errOut != "" {
		t.Fatalf("run shutdown running = %d %q %q", code, out, errOut)
	}
	if env.fake.stopCalls != stops {
		t.Fatalf("shutdown while running called Stop")
	}
	if _, err := os.Lstat(flagPath); !os.IsNotExist(err) {
		t.Fatalf("shutdown while running wrote flag: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(releaseRunDir, "minimal-game.prod-1.shutdown.json"))
	if err != nil {
		t.Fatalf("shutdown result file: %v", err)
	}
	validateResultJSON(t, string(raw))
	if r := decodeResult(t, string(raw)); r.Result != release.ResultIdle || r.Changed {
		t.Fatalf("shutdown no-op result = %+v", r)
	}

	// With systemctl stating "stopping" (even with its non-zero exit status) the
	// flag is written and the container is stopped.
	release.SystemctlPath = scriptFile(t, "printf 'stopping\n'\nexit 1\n")
	code, _, errOut = runReleaseCmd(t, "", "run", "minimal-game.prod-1.shutdown", "--config-dir", env.configDir)
	if code != 0 || errOut != "" {
		t.Fatalf("run shutdown stopping = %d %q", code, errOut)
	}
	if env.fake.stopCalls != stops+1 {
		t.Fatalf("shutdown stop calls = %d, want %d", env.fake.stopCalls, stops+1)
	}
	if _, err := os.Lstat(flagPath); err != nil {
		t.Fatalf("shutdown flag missing: %v", err)
	}
	raw, err = os.ReadFile(filepath.Join(releaseRunDir, "minimal-game.prod-1.shutdown.json"))
	if err != nil {
		t.Fatalf("shutdown result file: %v", err)
	}
	validateResultJSON(t, string(raw))
	if r := decodeResult(t, string(raw)); r.Result != release.ResultIdle || !r.Changed {
		t.Fatalf("shutdown result = %+v", r)
	}
	if _, running, _ := env.fake.runningReleaseForTest(); running {
		t.Fatalf("game still running after shutdown")
	}

	// boot removes the flag and writes its result file without running recovery.
	code, _, errOut = runReleaseCmd(t, "", "run", "minimal-game.prod-1.boot", "--config-dir", env.configDir)
	if code != 0 || errOut != "" {
		t.Fatalf("run boot = %d %q", code, errOut)
	}
	if _, err := os.Lstat(flagPath); !os.IsNotExist(err) {
		t.Fatalf("boot left flag: %v", err)
	}
	raw, err = os.ReadFile(filepath.Join(releaseRunDir, "minimal-game.prod-1.boot.json"))
	if err != nil {
		t.Fatalf("boot result file: %v", err)
	}
	validateResultJSON(t, string(raw))
	if r := decodeResult(t, string(raw)); r.Result != release.ResultIdle || !r.Changed {
		t.Fatalf("boot result = %+v", r)
	}
	// boot with no flag is a no-op.
	code, _, _ = runReleaseCmd(t, "", "run", "minimal-game.prod-1.boot", "--config-dir", env.configDir)
	if code != 0 {
		t.Fatalf("second boot = %d", code)
	}
	raw, _ = os.ReadFile(filepath.Join(releaseRunDir, "minimal-game.prod-1.boot.json"))
	if r := decodeResult(t, string(raw)); r.Result != release.ResultIdle || r.Changed {
		t.Fatalf("second boot result = %+v", r)
	}

	// boot and shutdown are run verbs, not trigger verbs.
	if code, _, _ := runReleaseCmd(t, "", "trigger", "boot", "--game", "minimal-game", "--server", "prod-1"); code != 2 {
		t.Fatalf("trigger boot = %d, want 2", code)
	}
	if code, _, _ := runReleaseCmd(t, "", "trigger", "shutdown", "--game", "minimal-game", "--server", "prod-1"); code != 2 {
		t.Fatalf("trigger shutdown = %d, want 2", code)
	}
}

func TestReleasePackCLI(t *testing.T) {
	serverDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(serverDir, "game"), []byte("server"), 0o755); err != nil {
		t.Fatal(err)
	}
	webDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(webDir, "index.html"), []byte("<h1>web</h1>"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Pack to stdout (binary) with no extra text.
	var out, errOut bytes.Buffer
	code := releaseCmd([]string{"pack", "--server", serverDir, "--web", webDir, "--commit", "abcdef1234567", "--metadata", "meta"},
		strings.NewReader(""), &out, &errOut)
	if code != 0 || errOut.Len() != 0 || out.Len() == 0 {
		t.Fatalf("pack stdout = %d out=%d err=%q", code, out.Len(), errOut.String())
	}
	// Pack to --out file, then stage it with --file.
	outPath := filepath.Join(t.TempDir(), "release.tar")
	var buf bytes.Buffer
	code = releaseCmd([]string{"pack", "--server", serverDir, "--web", webDir, "--commit", "abcdef1234567", "--out", outPath},
		strings.NewReader(""), &buf, &errOut)
	if code != 0 || buf.Len() != 0 || errOut.Len() != 0 {
		t.Fatalf("pack file = %d out=%q err=%q", code, buf.String(), errOut.String())
	}
	info, err := os.Stat(outPath)
	if err != nil || info.Mode().Perm() != 0o644 {
		t.Fatalf("packed file = %v err=%v", info, err)
	}
	env := setupReleaseEnv(t)
	code, stageOut, stageErr := runReleaseCmd(t, "", "stage", "--game", "minimal-game", "--server", "prod-1",
		"--config-dir", env.configDir, "--file", outPath)
	if code != 0 {
		t.Fatalf("stage from file = %d %s %s", code, stageOut, stageErr)
	}
	validateResultJSON(t, stageOut)
	if r := decodeResult(t, stageOut); r.Result != release.ResultStaged {
		t.Fatalf("stage from file = %+v", r)
	}
	// Usage errors.
	if code, _, _ := runReleaseCmd(t, "", "pack"); code != 2 {
		t.Fatalf("pack missing server = %d", code)
	}
	if code, _, _ := runReleaseCmd(t, "", "pack", "--server", serverDir, "--bogus", "x"); code != 2 {
		t.Fatalf("pack bad flag = %d", code)
	}
}

// --- Small JSON Schema validator for the release result contract ---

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
		// oneOf already checked branch constraints; continue checking sibling keywords.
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

func TestReleaseResultContractAllShapes(t *testing.T) {
	schemaPath := filepath.Join("..", "..", "contracts", "release-result.schema.json")
	ref := &release.ReleaseRef{ID: "20261230T120000Z-0123456789ab", Commit: "abcdef1234567", Metadata: "meta", StagedAt: "2026-12-30T12:00:00Z"}
	results := []string{
		release.ResultStaged, release.ResultApplied, release.ResultRolledBack, release.ResultRestarted,
		release.ResultDiscarded, release.ResultIdle, release.ResultStatus, release.ResultStarted,
		release.ResultStopped, release.ResultError, release.ResultRefused, release.ResultWaiting, release.ResultFailedRolledBack,
		release.ResultRollbackFailed, release.ResultRejected, release.ResultBusy,
	}
	for _, res := range results {
		r := release.Result{
			Result: res, Reason: release.ReasonGameRunning, Message: "message",
			Changed: boolPtr(true), Release: ref, Current: ref, Previous: ref, Waiting: ref,
		}
		data, err := json.Marshal(wireResult(r))
		if err != nil {
			t.Fatal(err)
		}
		validateAgainstSchema(t, schemaPath, data)
	}
	// Stopped result with reason stopped and top-level/game stopped fields.
	stoppedResult := release.Result{
		Result: release.ResultWaiting, Reason: release.ReasonStopped, Message: "stop is recorded",
		Changed: boolPtr(false), Stopped: true,
		Game: &release.GameReport{Stopped: true, StoppedError: "stopped check failed"},
	}
	stoppedData, _ := json.Marshal(wireResult(stoppedResult))
	validateAgainstSchema(t, schemaPath, stoppedData)
	stoppedOK := release.Result{Result: release.ResultStopped, Stopped: true, Changed: boolPtr(true)}
	stoppedOKData, _ := json.Marshal(wireResult(stoppedOK))
	validateAgainstSchema(t, schemaPath, stoppedOKData)
	// Error result with null references and no game.
	data, _ := json.Marshal(wireResult(errorResult("boom")))
	validateAgainstSchema(t, schemaPath, data)
	// Status result with the game report.
	status := release.Result{
		Result: release.ResultStatus, Changed: boolPtr(false), Current: ref,
		Game: &release.GameReport{
			Held: false,
			Status: &release.StatusReport{
				Known: true, Drained: true, Draining: false, ActiveMatches: 0, Version: "1.0", BuildID: "b1",
			},
		},
	}
	data, _ = json.Marshal(wireResult(status))
	validateAgainstSchema(t, schemaPath, data)
	// Per-invocation result file written by release run.
	runWire := wireResult(status)
	runWire.InvocationID = "abcdefabcdefabcdefabcdefabcdefab"
	data, _ = json.Marshal(runWire)
	validateAgainstSchema(t, schemaPath, data)
	// Trigger timeout line.
	validateAgainstSchema(t, schemaPath, []byte(`{"schema":1,"result":"started"}`))
	// The validator must reject broken output.
	bad := []byte(`{"schema":1,"result":"bogus"}`)
	rawSchema, err := os.ReadFile(schemaPath)
	if err != nil {
		t.Fatal(err)
	}
	var schemaMap map[string]any
	_ = json.Unmarshal(rawSchema, &schemaMap)
	var val any
	_ = json.Unmarshal(bad, &val)
	var errs []string
	validateSchemaValue(schemaMap, val, schemaMap, "$", &errs)
	if len(errs) == 0 {
		t.Fatal("schema validator accepted invalid result")
	}
}

func TestReleaseStopStartJSONAndExitCodes(t *testing.T) {
	env := setupReleaseEnv(t)
	baseArgs := []string{"--game", "minimal-game", "--server", "prod-1", "--config-dir", env.configDir}

	archive, _ := env.pack("abcdef1234567", "first", "server-first", "<h1>first</h1>")
	if code, _, errOut := runReleaseCmd(t, string(archive), append([]string{"stage"}, baseArgs...)...); code != 0 {
		t.Fatalf("stage = %d %s", code, errOut)
	}
	code, out, errOut := runReleaseCmd(t, "", append([]string{"apply"}, baseArgs...)...)
	if code != 0 {
		t.Fatalf("apply = %d %s %s", code, out, errOut)
	}
	first := decodeResult(t, out).Current

	// Stop writes the flag, stops the game and reports stopped.
	code, out, errOut = runReleaseCmd(t, "", append([]string{"stop"}, baseArgs...)...)
	if code != 0 || errOut != "" {
		t.Fatalf("stop = %d out=%s err=%s", code, out, errOut)
	}
	validateResultJSON(t, out)
	stopRes := decodeResult(t, out)
	if stopRes.Result != release.ResultStopped || !stopRes.Stopped || !stopRes.Changed ||
		stopRes.Reason != "" || stopRes.Current == nil || stopRes.Current.ID != first.ID {
		t.Fatalf("stop result = %+v", stopRes)
	}
	if _, err := os.Lstat(env.cfg.StoppedFile); err != nil {
		t.Fatalf("stopped file: %v", err)
	}
	if _, running, _ := env.fake.runningReleaseForTest(); running {
		t.Fatalf("game running after stop")
	}

	// Status shows the deliberate stop.
	code, out, errOut = runReleaseCmd(t, "", append([]string{"status"}, baseArgs...)...)
	if code != 0 || errOut != "" {
		t.Fatalf("status = %d out=%s err=%s", code, out, errOut)
	}
	validateResultJSON(t, out)
	status := decodeResult(t, out)
	if status.Result != release.ResultStatus || !status.Stopped ||
		status.Game == nil || !status.Game.Stopped || status.Game.StoppedError != "" {
		t.Fatalf("status result = %+v game=%+v", status, status.Game)
	}

	// Probe detail mentions the deliberate stop.
	code, out, errOut = runReleaseCmd(t, "", append([]string{"probe"}, baseArgs...)...)
	if code != 0 || errOut != "" {
		t.Fatalf("probe = %d %q %q", code, out, errOut)
	}
	var probe ops.Probe
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &probe); err != nil {
		t.Fatalf("probe JSON: %v", err)
	}
	if !strings.Contains(probe.Detail, "deliberate stop") {
		t.Fatalf("probe detail = %q", probe.Detail)
	}

	// A waiting release waits with reason stopped, even with --force.
	archive2, _ := env.pack("fedcba9876543", "second", "server-second", "<h1>second</h1>")
	if code, _, errOut := runReleaseCmd(t, string(archive2), append([]string{"stage"}, baseArgs...)...); code != 0 {
		t.Fatalf("stage second = %d %s", code, errOut)
	}
	for _, args := range [][]string{
		append([]string{"apply"}, baseArgs...),
		append(append([]string{"apply"}, baseArgs...), "--force", "--override-hold"),
	} {
		code, out, _ = runReleaseCmd(t, "", args...)
		validateResultJSON(t, out)
		waiting := decodeResult(t, out)
		if code != 4 || waiting.Result != release.ResultWaiting || waiting.Reason != release.ReasonStopped ||
			!waiting.Stopped || waiting.Changed {
			t.Fatalf("stopped apply %v = %d %+v", args, code, waiting)
		}
	}
	// Rollback and restart are refused with reason stopped (exit 3).
	for _, verb := range []string{"rollback", "restart"} {
		code, out, _ = runReleaseCmd(t, "", append([]string{verb}, baseArgs...)...)
		validateResultJSON(t, out)
		refused := decodeResult(t, out)
		if code != 3 || refused.Result != release.ResultRefused || refused.Reason != release.ReasonStopped ||
			!refused.Stopped || refused.Changed {
			t.Fatalf("%s while stopped = %d %+v", verb, code, refused)
		}
	}

	// Start clears the flag and applies the waiting release.
	code, out, errOut = runReleaseCmd(t, "", append([]string{"start"}, baseArgs...)...)
	if code != 0 || errOut != "" {
		t.Fatalf("start = %d out=%s err=%s", code, out, errOut)
	}
	validateResultJSON(t, out)
	started := decodeResult(t, out)
	if started.Result != release.ResultApplied || started.Stopped || !started.Changed ||
		started.Current == nil || started.Current.ID == first.ID ||
		started.Previous == nil || started.Previous.ID != first.ID {
		t.Fatalf("start result = %+v", started)
	}
	if _, err := os.Lstat(env.cfg.StoppedFile); err == nil {
		t.Fatalf("stopped file remains after start")
	}
	if id, running, _ := env.fake.runningReleaseForTest(); !running || id != started.Current.ID {
		t.Fatalf("running after start = %s %v", id, running)
	}

	// Stop again and start without a waiting release brings current back.
	if code, out, errOut = runReleaseCmd(t, "", append([]string{"stop"}, baseArgs...)...); code != 0 {
		t.Fatalf("second stop = %d %s %s", code, out, errOut)
	}
	code, out, errOut = runReleaseCmd(t, "", append([]string{"start"}, baseArgs...)...)
	if code != 0 || errOut != "" {
		t.Fatalf("second start = %d out=%s err=%s", code, out, errOut)
	}
	validateResultJSON(t, out)
	restarted := decodeResult(t, out)
	if restarted.Result != release.ResultRestarted || restarted.Stopped || !restarted.Changed ||
		restarted.Current == nil || restarted.Current.ID != started.Current.ID {
		t.Fatalf("restart via start = %+v", restarted)
	}

	// Idempotent start and stop exit 0 with changed false.
	code, out, _ = runReleaseCmd(t, "", append([]string{"start"}, baseArgs...)...)
	validateResultJSON(t, out)
	if again := decodeResult(t, out); code != 0 || again.Result != release.ResultRestarted || again.Changed || again.Stopped {
		t.Fatalf("second start again = %d %+v", code, again)
	}
	if code, out, _ = runReleaseCmd(t, "", append([]string{"stop"}, baseArgs...)...); code != 0 {
		t.Fatalf("stop before idempotent stop = %d", code)
	}
	code, out, _ = runReleaseCmd(t, "", append([]string{"stop"}, baseArgs...)...)
	validateResultJSON(t, out)
	if again := decodeResult(t, out); code != 0 || again.Result != release.ResultStopped || again.Changed || !again.Stopped {
		t.Fatalf("second stop again = %d %+v", code, again)
	}
}
