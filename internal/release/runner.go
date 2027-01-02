package release

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/ammunoz/peekaboo/internal/ops"
)

const (
	defaultDockerPath       = "/usr/bin/docker"
	runnerInspectTimeout    = 10 * time.Second
	runnerUpGrace           = 15 * time.Second
	runnerStopGrace         = 10 * time.Second
	runnerHealthSettle      = 5 * time.Second
	runnerHealthPoll        = 250 * time.Millisecond
	runnerWaitPoll          = 100 * time.Millisecond
	runnerWaitFinalTimeout  = 2 * time.Second
	runnerInspectJSONFormat = `{"id":{{json .Id}},"status":{{json .State.Status}},"restarting":{{json .State.Restarting}},"paused":{{json .State.Paused}},"dead":{{json .State.Dead}},"restart_count":{{json .RestartCount}},"restart_name":{{json .HostConfig.RestartPolicy.Name}},"restart_max":{{json .HostConfig.RestartPolicy.MaximumRetryCount}},"health":{{if index .State "Health"}}{{json (index .State "Health").Status}}{{else}}null{{end}},"mounts":[{{range $i, $m := .Mounts}}{{if $i}},{{end}}{"source":{{json $m.Source}},"destination":{{json $m.Destination}}}{{end}}]}`
)

// RunningInfo describes the Compose service's container.
type RunningInfo struct {
	Exists        bool
	Running       bool
	ReleaseID     string
	RestartPolicy string
	ContainerID   string
	RestartCount  int
}

// Runner controls and inspects the Compose service for a release config.
type Runner interface {
	Inspect(ctx context.Context) (RunningInfo, error)
	SetRestart(ctx context.Context, containerID, policy string) error
	WaitExit(ctx context.Context, containerID string, timeout time.Duration) (bool, error)
	Stop(ctx context.Context, timeout time.Duration) error
	Up(ctx context.Context, releaseID string) error
	Healthy(ctx context.Context, releaseID string) error
}

var errHealthStarting = errors.New("container health check is still starting")

type runnerExecFunc func(ctx context.Context, argv []string, timeout time.Duration) (ops.ExecResult, error)

type composeRunner struct {
	cfg    *Config
	paths  Paths
	docker string
	exec   runnerExecFunc
	// settle is how long Healthy requires the restart count to stay unchanged.
	settle time.Duration
	poll   time.Duration
}

// NewComposeRunner returns the Docker Compose implementation of Runner.
func NewComposeRunner(cfg *Config) Runner {
	r := &composeRunner{
		cfg:    cfg,
		docker: dockerOnFixedPath(),
		exec:   defaultRunnerExec,
		settle: runnerHealthSettle,
		poll:   runnerHealthPoll,
	}
	if cfg != nil {
		r.paths = NewPaths(cfg.Root)
	}
	return r
}

func defaultRunnerExec(ctx context.Context, argv []string, timeout time.Duration) (ops.ExecResult, error) {
	if err := ctx.Err(); err != nil {
		return ops.ExecResult{}, err
	}
	if deadline, ok := ctx.Deadline(); ok {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return ops.ExecResult{}, context.DeadlineExceeded
		}
		if timeout <= 0 || remaining < timeout {
			timeout = remaining
		}
	}
	// RunArgv takes no context. Return as soon as ctx ends so a cancelled run
	// is not held up; the child is still bounded by timeout.
	type outcome struct {
		res ops.ExecResult
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		res, err := ops.RunArgv(argv, timeout, ops.MaxOutputBytes, 0)
		done <- outcome{res, err}
	}()
	select {
	case <-ctx.Done():
		return ops.ExecResult{}, ctx.Err()
	case out := <-done:
		if ctxErr := ctx.Err(); ctxErr != nil {
			return out.res, ctxErr
		}
		return out.res, out.err
	}
}

func dockerOnFixedPath() string {
	pathEnv := ""
	for _, entry := range ops.FixedEnv {
		if strings.HasPrefix(entry, "PATH=") {
			pathEnv = strings.TrimPrefix(entry, "PATH=")
			break
		}
	}
	for _, dir := range filepath.SplitList(pathEnv) {
		if dir == "" {
			continue
		}
		candidate := filepath.Join(dir, "docker")
		info, err := os.Stat(candidate)
		if err != nil || info.IsDir() || info.Mode().Perm()&0o111 == 0 {
			continue
		}
		return candidate
	}
	return defaultDockerPath
}

var errRunnerConfig = errors.New("release runner: nil config")

func (r *composeRunner) composeArgv() []string {
	envFile := r.cfg.Compose.EnvFile
	if !filepath.IsAbs(envFile) {
		envFile = filepath.Join(r.cfg.Compose.Directory, envFile)
	}
	argv := []string{
		r.docker, "compose",
		"-p", r.cfg.Compose.Project,
		"--env-file", envFile,
	}
	if _, err := os.Stat(r.paths.EnvFile()); err == nil {
		argv = append(argv, "--env-file", r.paths.EnvFile())
	} else {
		// Compose resolves every variable in the file even for ps and stop.
		// Keep a fallback ID for templates that still require one before the
		// first release; Up never gets here because it refuses without release.env.
		argv = append([]string{"/usr/bin/env", "GAME_RELEASE_ID=none"}, argv...)
	}
	for _, f := range r.cfg.Compose.Files {
		if !filepath.IsAbs(f) {
			f = filepath.Join(r.cfg.Compose.Directory, f)
		}
		argv = append(argv, "-f", f)
	}
	return argv
}

func (r *composeRunner) run(ctx context.Context, argv []string, timeout time.Duration) (ops.ExecResult, error) {
	res, err := r.exec(ctx, argv, timeout)
	if err != nil {
		return res, fmt.Errorf("run %s: %w", commandLabel(argv), err)
	}
	if res.TimedOut {
		return res, fmt.Errorf("%s timed out", commandLabel(argv))
	}
	if res.Truncated {
		return res, fmt.Errorf("%s output exceeds %d bytes", commandLabel(argv), ops.MaxOutputBytes)
	}
	if res.ExitCode != 0 {
		msg := strings.TrimSpace(res.Stderr)
		if msg != "" {
			return res, fmt.Errorf("%s exited with code %d: %s", commandLabel(argv), res.ExitCode, msg)
		}
		return res, fmt.Errorf("%s exited with code %d", commandLabel(argv), res.ExitCode)
	}
	return res, nil
}

func commandLabel(argv []string) string {
	if len(argv) == 0 {
		return "command"
	}
	if argv[0] == "/usr/bin/env" && len(argv) > 2 {
		argv = argv[2:]
	}
	if filepath.Base(argv[0]) == "docker" && len(argv) > 1 {
		return "docker " + argv[1]
	}
	return filepath.Base(argv[0])
}

func (r *composeRunner) serviceContainerIDs(ctx context.Context, timeout time.Duration) ([]string, error) {
	argv := append(r.composeArgv(), "ps", "-a", "-q", r.cfg.Compose.Service)
	res, err := r.run(ctx, argv, timeout)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, line := range strings.Split(res.Stdout, "\n") {
		id := strings.TrimSpace(line)
		if id != "" {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

type inspectMount struct {
	Source      string `json:"source"`
	Destination string `json:"destination"`
}

type inspectOutput struct {
	ID           string         `json:"id"`
	Status       string         `json:"status"`
	Restarting   bool           `json:"restarting"`
	Paused       bool           `json:"paused"`
	Dead         bool           `json:"dead"`
	RestartCount int            `json:"restart_count"`
	RestartName  string         `json:"restart_name"`
	RestartMax   int            `json:"restart_max"`
	Health       *string        `json:"health"`
	Mounts       []inspectMount `json:"mounts"`
}

type containerDetail struct {
	info   RunningInfo
	status string
	health *string
}

func (r *composeRunner) inspectContainer(ctx context.Context, id string, timeout time.Duration) (containerDetail, error) {
	argv := []string{r.docker, "inspect", "--format", runnerInspectJSONFormat, id}
	res, err := r.run(ctx, argv, timeout)
	if err != nil {
		return containerDetail{}, err
	}
	out := strings.TrimSpace(res.Stdout)
	if out == "" {
		return containerDetail{}, errors.New("docker inspect returned empty output")
	}
	var raw inspectOutput
	if err := json.Unmarshal([]byte(out), &raw); err != nil {
		return containerDetail{}, fmt.Errorf("docker inspect output is not valid JSON: %w", err)
	}
	if raw.Paused {
		raw.Status = "paused"
	}
	// A paused container still holds live sessions, so it counts as running.
	running := (raw.Status == "running" || raw.Status == "paused") && !raw.Restarting && !raw.Dead
	info := RunningInfo{
		Exists:        true,
		Running:       running,
		ReleaseID:     r.releaseIDFromMounts(raw.Mounts),
		RestartPolicy: formatRestartPolicy(raw.RestartName, raw.RestartMax),
		ContainerID:   raw.ID,
		RestartCount:  raw.RestartCount,
	}
	if info.ContainerID == "" {
		info.ContainerID = id
	}
	return containerDetail{info: info, status: raw.Status, health: raw.Health}, nil
}

func (r *composeRunner) releaseIDFromMounts(mounts []inspectMount) string {
	releases := filepath.Clean(r.paths.Releases()) + string(filepath.Separator)
	for _, m := range mounts {
		src := filepath.Clean(m.Source)
		if !strings.HasPrefix(src, releases) {
			continue
		}
		rest := strings.TrimPrefix(src, releases)
		suffix := string(filepath.Separator) + "server"
		if !strings.HasSuffix(rest, suffix) {
			continue
		}
		id := strings.TrimSuffix(rest, suffix)
		if strings.ContainsAny(id, `/\`) || !ValidReleaseID(id) {
			continue
		}
		return id
	}
	return ""
}

func formatRestartPolicy(name string, maxRetry int) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return "no"
	}
	if name == "on-failure" && maxRetry > 0 {
		return "on-failure:" + strconv.Itoa(maxRetry)
	}
	return name
}

// Inspect returns the state of the service's container.
func (r *composeRunner) Inspect(ctx context.Context) (RunningInfo, error) {
	if r.cfg == nil {
		return RunningInfo{}, errRunnerConfig
	}
	ids, err := r.serviceContainerIDs(ctx, runnerInspectTimeout)
	if err != nil {
		return RunningInfo{}, err
	}
	if len(ids) == 0 {
		return RunningInfo{}, nil
	}
	if len(ids) > 1 {
		return RunningInfo{}, fmt.Errorf("compose service %s has %d containers", r.cfg.Compose.Service, len(ids))
	}
	d, err := r.inspectContainer(ctx, ids[0], runnerInspectTimeout)
	if err != nil {
		return RunningInfo{}, err
	}
	return d.info, nil
}

// SetRestart updates the container's restart policy.
func (r *composeRunner) SetRestart(ctx context.Context, containerID, policy string) error {
	if strings.TrimSpace(containerID) == "" {
		return errors.New("docker update: empty container id")
	}
	if strings.TrimSpace(policy) == "" {
		return errors.New("docker update: empty restart policy")
	}
	argv := []string{r.docker, "update", "--restart", policy, containerID}
	_, err := r.run(ctx, argv, runnerInspectTimeout)
	return err
}

// WaitExit reports whether the container exited within timeout.
func (r *composeRunner) WaitExit(ctx context.Context, containerID string, timeout time.Duration) (bool, error) {
	if strings.TrimSpace(containerID) == "" {
		return false, errors.New("docker inspect: empty container id")
	}
	deadline := time.Now().Add(timeout)
	first := true
	for {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		rem := time.Until(deadline)
		if !first && rem <= 0 {
			return false, nil
		}
		callTimeout := runnerInspectTimeout
		if rem > 0 && rem < callTimeout {
			callTimeout = rem
		}
		if first && callTimeout <= 0 {
			callTimeout = runnerWaitFinalTimeout
		}
		d, err := r.inspectContainer(ctx, containerID, callTimeout)
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return false, ctxErr
			}
			if !first && time.Now().After(deadline) {
				return false, nil
			}
			return false, err
		}
		switch d.status {
		case "exited", "dead", "created":
			return true, nil
		}
		first = false
		rem = time.Until(deadline)
		if rem <= 0 {
			return false, nil
		}
		wait := r.poll
		if wait <= 0 {
			wait = runnerWaitPoll
		}
		if rem < wait {
			wait = rem
		}
		if err := sleepContext(ctx, wait); err != nil {
			return false, err
		}
	}
}

// Stop stops the service.
func (r *composeRunner) Stop(ctx context.Context, timeout time.Duration) error {
	if r.cfg == nil {
		return errRunnerConfig
	}
	argv := append(r.composeArgv(), "stop", "--timeout", strconv.Itoa(ceilSeconds(timeout)), r.cfg.Compose.Service)
	_, err := r.run(ctx, argv, timeout+runnerStopGrace)
	return err
}

// Up starts the service from releaseID.
func (r *composeRunner) Up(ctx context.Context, releaseID string) error {
	if r.cfg == nil {
		return errRunnerConfig
	}
	if !ValidReleaseID(releaseID) {
		return fmt.Errorf("release.env: invalid release id %q", releaseID)
	}
	envID, err := ReadEnvReleaseID(r.paths)
	if err != nil {
		return err
	}
	if envID == "" {
		return errors.New("release.env does not name a release")
	}
	if envID != releaseID {
		return fmt.Errorf("release.env names %s, expected %s", envID, releaseID)
	}
	argv := append(r.composeArgv(),
		"up", "-d", "--no-deps", "--no-build", "--pull", "never",
		"--force-recreate", "--wait",
		"--wait-timeout", strconv.Itoa(ceilSeconds(r.cfg.Compose.HealthTimeout)),
		r.cfg.Compose.Service,
	)
	_, err = r.run(ctx, argv, r.cfg.Compose.HealthTimeout+runnerUpGrace)
	return err
}

// Healthy checks that the service runs releaseID and stays restarted-free for
// the settle window, then runs the optional health command.
func (r *composeRunner) Healthy(ctx context.Context, releaseID string) error {
	if r.cfg == nil {
		return errRunnerConfig
	}
	if !ValidReleaseID(releaseID) {
		return fmt.Errorf("health: invalid release id %q", releaseID)
	}
	if r.cfg.Compose.HealthTimeout <= 0 {
		return errors.New("health: health_timeout must be positive")
	}
	deadline := time.Now().Add(r.cfg.Compose.HealthTimeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}

	poll := r.poll
	if poll <= 0 {
		poll = runnerHealthPoll
	}
	var d containerDetail
	for {
		var err error
		if d, err = r.inspectServiceBefore(ctx, deadline); err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				return fmt.Errorf("health check timed out: %w", err)
			}
			return err
		}
		err = r.checkHealthyDetail(d, releaseID)
		if err == nil {
			break
		}
		if !errors.Is(err, errHealthStarting) {
			return err
		}
		if time.Until(deadline) <= poll {
			return fmt.Errorf("health check timed out: %w", err)
		}
		if err := sleepContext(ctx, poll); err != nil {
			return err
		}
	}
	baseline := d.info.RestartCount
	start := time.Now()
	settle := r.settle
	if settle < 0 {
		settle = 0
	}

	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		elapsed := time.Since(start)
		if elapsed >= settle {
			break
		}
		wait := settle - elapsed
		if wait > poll {
			wait = poll
		}
		rem := time.Until(deadline)
		if rem <= 0 {
			return errors.New("health check timed out")
		}
		if wait > rem {
			wait = rem
		}
		if err := sleepContext(ctx, wait); err != nil {
			return err
		}
		d, err := r.inspectServiceBefore(ctx, deadline)
		if err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				return fmt.Errorf("health check timed out: %w", err)
			}
			return err
		}
		if err := r.checkHealthyDetail(d, releaseID); err != nil {
			return err
		}
		if d.info.RestartCount != baseline {
			return fmt.Errorf("container restarted during health check (%d -> %d)", baseline, d.info.RestartCount)
		}
	}

	if len(r.cfg.Compose.Health) > 0 {
		rem := time.Until(deadline)
		if rem <= 0 {
			return errors.New("health check timed out")
		}
		argv := append([]string(nil), r.cfg.Compose.Health...)
		res, err := r.exec(ctx, argv, rem)
		if err != nil {
			return fmt.Errorf("health command: %w", err)
		}
		if res.TimedOut {
			return errors.New("health command timed out")
		}
		if res.Truncated {
			return fmt.Errorf("health command output exceeds %d bytes", ops.MaxOutputBytes)
		}
		if res.ExitCode != 0 {
			return fmt.Errorf("health command exited with code %d", res.ExitCode)
		}
	}
	return nil
}

func (r *composeRunner) inspectServiceBefore(ctx context.Context, deadline time.Time) (containerDetail, error) {
	rem := time.Until(deadline)
	if rem <= 0 {
		if err := ctx.Err(); err != nil {
			return containerDetail{}, err
		}
		return containerDetail{}, context.DeadlineExceeded
	}
	timeout := runnerInspectTimeout
	if rem < timeout {
		timeout = rem
	}
	ids, err := r.serviceContainerIDs(ctx, timeout)
	if err != nil {
		return containerDetail{}, err
	}
	if len(ids) == 0 {
		return containerDetail{info: RunningInfo{Exists: false}}, nil
	}
	if len(ids) > 1 {
		return containerDetail{}, fmt.Errorf("compose service %s has %d containers", r.cfg.Compose.Service, len(ids))
	}
	rem = time.Until(deadline)
	if rem <= 0 {
		if err := ctx.Err(); err != nil {
			return containerDetail{}, err
		}
		return containerDetail{}, context.DeadlineExceeded
	}
	timeout = runnerInspectTimeout
	if rem < timeout {
		timeout = rem
	}
	return r.inspectContainer(ctx, ids[0], timeout)
}

func (r *composeRunner) checkHealthyDetail(d containerDetail, releaseID string) error {
	if !d.info.Exists {
		return errors.New("container does not exist")
	}
	if !d.info.Running || d.status != "running" {
		status := d.status
		if status == "" {
			status = "not running"
		}
		return fmt.Errorf("container is not running (state %s)", status)
	}
	if d.info.ReleaseID != releaseID {
		return fmt.Errorf("container runs release %q, expected %q", d.info.ReleaseID, releaseID)
	}
	if d.health != nil && *d.health != "healthy" && *d.health != "none" {
		status := *d.health
		if status == "starting" {
			return errHealthStarting
		}
		if status == "" {
			status = "unknown"
		}
		return fmt.Errorf("container health is %q", status)
	}
	return nil
}

func ceilSeconds(d time.Duration) int {
	if d <= 0 {
		return 0
	}
	secs := int((d + time.Second - 1) / time.Second)
	if secs < 1 {
		secs = 1
	}
	return secs
}

func sleepContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
