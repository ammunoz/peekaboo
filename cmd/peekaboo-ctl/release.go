package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/ammunoz/peekaboo/internal/ops"
	"github.com/ammunoz/peekaboo/internal/release"
)

// Hooks for tests: production uses the real engine, systemd and result folder.
var (
	engineFactory = release.NewEngine
	releaseRunDir = "/run/peekaboo-ctl/release"
	systemctlBin  = "/usr/bin/systemctl"

	triggerRequireRoot = true
	triggerTimeout     = 25 * time.Second
	triggerPoll        = 100 * time.Millisecond
)

var runVerbs = map[string]bool{
	"tick":          true,
	"apply":         true,
	"apply-force":   true,
	"rollback":      true,
	"restart":       true,
	"restart-force": true,
	"discard":       true,
	"hold-set":      true,
	"hold-clear":    true,
	"boot":          true,
	"shutdown":      true,
}

var triggerVerbs = map[string]bool{
	"apply":         true,
	"apply-force":   true,
	"rollback":      true,
	"restart":       true,
	"restart-force": true,
	"discard":       true,
	"hold-set":      true,
	"hold-clear":    true,
}

func releaseUsage(w io.Writer) {
	fmt.Fprint(w, `usage: peekaboo-ctl release <verb> [flags]

verbs:
  stage --game G --server S [--file FILE] [--sha256 HEX] [--apply]
  apply --game G --server S [--force] [--override-hold]
  rollback --game G --server S [--if-drained] [--override-hold]
  restart --game G --server S [--force]
  discard --game G --server S
  stop --game G --server S
  start --game G --server S
  hold set|clear --game G --server S
  status --game G --server S
  probe --game G --server S
  adapter --game G --server S
  trigger VERB --game G --server S
  pack [--server DIR] [--web DIR] [--commit C] [--metadata M]
       [--requires-addon-version V] [--requires-form ID:VERSION]... [--out FILE]
  run <game>.<server>.<verb>

common flags: --game G --server S --json --config-dir DIR
default config dir: `+release.DefaultConfigDir+`
`)
}

func boolPtr(v bool) *bool { return &v }

func versionCmd(args []string, stdout, stderr io.Writer) int {
	jsonOut := false
	switch len(args) {
	case 0:
	case 1:
		if args[0] != "--json" && args[0] != "-json" {
			fmt.Fprintf(stderr, "peekaboo-ctl version: unknown argument %q\n", args[0])
			return 2
		}
		jsonOut = true
	default:
		fmt.Fprintln(stderr, "usage: peekaboo-ctl version [--json]")
		return 2
	}
	if jsonOut {
		if err := writeJSONLine(stdout, struct {
			Version string `json:"version"`
			Commit  string `json:"commit"`
		}{Version: version, Commit: commit}); err != nil {
			fmt.Fprintf(stderr, "peekaboo-ctl version: %v\n", err)
			return 1
		}
		return 0
	}
	fmt.Fprintf(stdout, "peekaboo-ctl %s (%s)\n", version, commit)
	return 0
}

type releaseFlags struct {
	vals  map[string][]string
	bools map[string]bool
	pos   []string
}

func (f *releaseFlags) value(name string) string {
	vals := f.vals[name]
	if len(vals) == 0 {
		return ""
	}
	return vals[len(vals)-1]
}

func (f *releaseFlags) flag(name string) bool { return f.bools[name] }

func parseReleaseArgs(args []string, valueFlags, boolFlags map[string]bool) (*releaseFlags, error) {
	f := &releaseFlags{vals: map[string][]string{}, bools: map[string]bool{}}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			f.pos = append(f.pos, args[i+1:]...)
			break
		}
		if strings.HasPrefix(a, "--") {
			name := a[2:]
			val := ""
			hasVal := false
			if eq := strings.IndexByte(name, '='); eq >= 0 {
				val = name[eq+1:]
				name = name[:eq]
				hasVal = true
			}
			if boolFlags[name] {
				if hasVal {
					v, err := strconv.ParseBool(val)
					if err != nil {
						return nil, fmt.Errorf("flag --%s: invalid boolean %q", name, val)
					}
					f.bools[name] = v
				} else {
					f.bools[name] = true
				}
				continue
			}
			if !valueFlags[name] {
				return nil, fmt.Errorf("unknown flag --%s", name)
			}
			if !hasVal {
				if i+1 >= len(args) {
					return nil, fmt.Errorf("flag --%s requires a value", name)
				}
				next := args[i+1]
				if strings.HasPrefix(next, "-") && next != "-" {
					return nil, fmt.Errorf("flag --%s requires a value", name)
				}
				i++
				val = next
			}
			f.vals[name] = append(f.vals[name], val)
			continue
		}
		if strings.HasPrefix(a, "-") && a != "-" {
			return nil, fmt.Errorf("unknown flag %s", a)
		}
		f.pos = append(f.pos, a)
	}
	return f, nil
}

func mergeFlagSet(extra map[string]bool) map[string]bool {
	out := map[string]bool{}
	for k := range extra {
		out[k] = true
	}
	return out
}

func parseVerbFlags(verb string, args []string, extraVals, extraBools map[string]bool, stderr io.Writer) (*releaseFlags, string, string, int, bool) {
	vals := mergeFlagSet(extraVals)
	vals["game"] = true
	vals["server"] = true
	vals["config-dir"] = true
	bools := mergeFlagSet(extraBools)
	bools["json"] = true
	f, err := parseReleaseArgs(args, vals, bools)
	if err != nil {
		fmt.Fprintf(stderr, "peekaboo-ctl release %s: %v\n", verb, err)
		return nil, "", "", 2, false
	}
	if len(f.pos) > 0 {
		fmt.Fprintf(stderr, "peekaboo-ctl release %s: unexpected positional argument %q\n", verb, f.pos[0])
		return nil, "", "", 2, false
	}
	game := f.value("game")
	server := f.value("server")
	if game == "" || server == "" {
		fmt.Fprintf(stderr, "peekaboo-ctl release %s: --game and --server are required\n", verb)
		return nil, "", "", 2, false
	}
	if !ops.ValidGameID(game) {
		fmt.Fprintf(stderr, "peekaboo-ctl release %s: invalid --game %q\n", verb, game)
		return nil, "", "", 2, false
	}
	if !ops.ValidServerID(server) {
		fmt.Fprintf(stderr, "peekaboo-ctl release %s: invalid --server %q\n", verb, server)
		return nil, "", "", 2, false
	}
	return f, game, server, 0, true
}

func configDirFrom(f *releaseFlags) string {
	if dir := f.value("config-dir"); dir != "" {
		return dir
	}
	return release.DefaultConfigDir
}

// resultJSON is the schema 1 wire shape of a release command result.
type resultJSON struct {
	Schema       int                 `json:"schema"`
	Result       string              `json:"result"`
	Reason       string              `json:"reason"`
	Changed      bool                `json:"changed"`
	Release      *release.ReleaseRef `json:"release"`
	Current      *release.ReleaseRef `json:"current"`
	Previous     *release.ReleaseRef `json:"previous"`
	Waiting      *release.ReleaseRef `json:"waiting"`
	Message      string              `json:"message"`
	Stopped      bool                `json:"stopped,omitempty"`
	Game         *release.GameReport `json:"game,omitempty"`
	Warnings     []release.Warning   `json:"warnings,omitempty"`
	InvocationID string              `json:"invocation_id,omitempty"`
}

func wireResult(r release.Result) resultJSON {
	changed := false
	if r.Changed != nil {
		changed = *r.Changed
	}
	return resultJSON{
		Schema:   1,
		Result:   r.Result,
		Reason:   r.Reason,
		Changed:  changed,
		Release:  r.Release,
		Current:  r.Current,
		Previous: r.Previous,
		Waiting:  r.Waiting,
		Message:  r.Message,
		Stopped:  r.Stopped,
		Game:     r.Game,
		Warnings: r.Warnings,
	}
}

func errorResult(msg string) release.Result {
	return release.Result{Result: release.ResultError, Message: msg, Changed: boolPtr(false)}
}

func writeJSONLine(w io.Writer, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	_, err = w.Write(data)
	return err
}

func emitResult(w io.Writer, r release.Result) int {
	if err := writeJSONLine(w, wireResult(r)); err != nil {
		return 1
	}
	return r.ExitCode()
}

func classifyStageError(err error) release.Result {
	switch {
	case errors.Is(err, release.ErrRejected):
		return release.Result{Result: release.ResultRejected, Message: err.Error(), Changed: boolPtr(false)}
	case errors.Is(err, release.ErrBusy):
		return release.Result{Result: release.ResultBusy, Message: err.Error(), Changed: boolPtr(false)}
	default:
		return errorResult(err.Error())
	}
}

func releaseCmd(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		releaseUsage(stderr)
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	switch args[0] {
	case "stage":
		return releaseStageCmd(ctx, args[1:], stdin, stdout, stderr)
	case "apply":
		return releaseEngineCmd(ctx, "apply", args[1:], map[string]bool{}, map[string]bool{"force": true, "override-hold": true}, stdout, stderr,
			func(e *release.Engine, f *releaseFlags) release.Result {
				return e.Apply(ctx, release.ApplyOptions{Force: f.flag("force"), OverrideHold: f.flag("override-hold")})
			})
	case "rollback":
		return releaseEngineCmd(ctx, "rollback", args[1:], map[string]bool{}, map[string]bool{"if-drained": true, "override-hold": true}, stdout, stderr,
			func(e *release.Engine, f *releaseFlags) release.Result {
				return e.Rollback(ctx, release.RollbackOptions{IfDrained: f.flag("if-drained"), OverrideHold: f.flag("override-hold")})
			})
	case "restart":
		return releaseEngineCmd(ctx, "restart", args[1:], map[string]bool{}, map[string]bool{"force": true}, stdout, stderr,
			func(e *release.Engine, f *releaseFlags) release.Result {
				return e.Restart(ctx, release.RestartOptions{Force: f.flag("force")})
			})
	case "discard":
		return releaseEngineCmd(ctx, "discard", args[1:], nil, nil, stdout, stderr,
			func(e *release.Engine, f *releaseFlags) release.Result {
				return e.Discard(ctx)
			})
	case "stop":
		return releaseEngineCmd(ctx, "stop", args[1:], nil, nil, stdout, stderr,
			func(e *release.Engine, f *releaseFlags) release.Result {
				return e.SetStopped(ctx, true)
			})
	case "start":
		return releaseEngineCmd(ctx, "start", args[1:], nil, nil, stdout, stderr,
			func(e *release.Engine, f *releaseFlags) release.Result {
				return e.SetStopped(ctx, false)
			})
	case "hold":
		return releaseHoldCmd(ctx, args[1:], stdout, stderr)
	case "status":
		return releaseEngineCmd(ctx, "status", args[1:], nil, nil, stdout, stderr,
			func(e *release.Engine, f *releaseFlags) release.Result {
				return e.Status(ctx)
			})
	case "probe":
		return releaseProbeCmd(ctx, args[1:], stdout, stderr)
	case "adapter":
		return releaseAdapterCmd(args[1:], stdout, stderr)
	case "trigger":
		return releaseTriggerCmd(args[1:], stdout, stderr)
	case "pack":
		return releasePackCmd(args[1:], stdout, stderr)
	case "run":
		return releaseRunCmd(ctx, args[1:], stdout, stderr)
	case "help", "-h", "--help":
		releaseUsage(stdout)
		return 0
	default:
		fmt.Fprintf(stderr, "peekaboo-ctl release: unknown subcommand %q\n", args[0])
		releaseUsage(stderr)
		return 2
	}
}

func releaseEngineCmd(ctx context.Context, verb string, args []string, extraVals, extraBools map[string]bool, stdout, stderr io.Writer, fn func(*release.Engine, *releaseFlags) release.Result) int {
	f, game, server, code, ok := parseVerbFlags(verb, args, extraVals, extraBools, stderr)
	if !ok {
		return code
	}
	cfg, err := release.LoadConfig(configDirFrom(f), game, server)
	if err != nil {
		return emitResult(stdout, errorResult(err.Error()))
	}
	res := fn(engineFactory(cfg), f)
	return emitResult(stdout, res)
}

func stageWarnings(ctx context.Context, cfg *release.Config, id string) []release.Warning {
	manifest, err := release.LoadReleaseManifest(cfg, id)
	if err != nil {
		msg := "could not read release manifest: " + err.Error()
		return []release.Warning{
			{Code: release.WarningCouldNotCheckAddon, Message: msg},
			{Code: release.WarningCouldNotCheckForms, Message: msg},
		}
	}
	if manifest.Requires == nil {
		return nil
	}
	return release.CheckWarnings(ctx, cfg, manifest.Requires)
}

func releaseStageCmd(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	f, game, server, code, ok := parseVerbFlags("stage", args,
		map[string]bool{"sha256": true, "file": true},
		map[string]bool{"apply": true}, stderr)
	if !ok {
		return code
	}
	sha := strings.TrimSpace(f.value("sha256"))
	if sha != "" {
		if len(sha) != 64 {
			fmt.Fprintln(stderr, "peekaboo-ctl release stage: --sha256 must be 64 hex characters")
			return 2
		}
		if _, err := hex.DecodeString(sha); err != nil {
			fmt.Fprintln(stderr, "peekaboo-ctl release stage: --sha256 must be 64 hex characters")
			return 2
		}
		sha = strings.ToLower(sha)
	}
	cfg, err := release.LoadConfig(configDirFrom(f), game, server)
	if err != nil {
		return emitResult(stdout, errorResult(err.Error()))
	}
	var in io.Reader = stdin
	if file := f.value("file"); file != "" && file != "-" {
		fh, err := os.Open(file)
		if err != nil {
			return emitResult(stdout, errorResult(fmt.Sprintf("open archive: %v", err)))
		}
		defer fh.Close()
		in = fh
	}
	ref, err := release.Stage(ctx, cfg, in, release.StageOptions{SHA256: sha})
	if err != nil {
		return emitResult(stdout, classifyStageError(err))
	}
	warnings := stageWarnings(ctx, cfg, ref.ID)
	if f.flag("apply") {
		ar := engineFactory(cfg).Apply(ctx, release.ApplyOptions{})
		if ar.Release == nil {
			ar.Release = ref
		}
		ar.Warnings = warnings
		return emitResult(stdout, ar)
	}
	res := release.Result{Result: release.ResultStaged, Message: "release staged", Changed: boolPtr(true), Release: ref, Warnings: warnings}
	if st, lerr := release.LoadState(release.NewPaths(cfg.Root)); lerr == nil {
		res.Current = st.Current
		res.Previous = st.Previous
		res.Waiting = st.Waiting
	} else {
		res.Waiting = ref
	}
	return emitResult(stdout, res)
}

func releaseHoldCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: peekaboo-ctl release hold set|clear --game G --server S")
		return 2
	}
	sub := args[0]
	if sub != "set" && sub != "clear" {
		fmt.Fprintf(stderr, "peekaboo-ctl release hold: unknown subcommand %q\n", sub)
		return 2
	}
	f, game, server, code, ok := parseVerbFlags("hold "+sub, args[1:], nil, nil, stderr)
	if !ok {
		return code
	}
	cfg, err := release.LoadConfig(configDirFrom(f), game, server)
	if err != nil {
		return emitResult(stdout, errorResult(err.Error()))
	}
	res := engineFactory(cfg).SetHold(ctx, sub == "set")
	return emitResult(stdout, res)
}

func releaseProbeCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	f, game, server, code, ok := parseVerbFlags("probe", args, nil, nil, stderr)
	if !ok {
		return code
	}
	cfg, err := release.LoadConfig(configDirFrom(f), game, server)
	if err != nil {
		return emitResult(stdout, errorResult(err.Error()))
	}
	p := buildProbe(cfg, time.Now())
	if err := writeJSONLine(stdout, p); err != nil {
		return 1
	}
	return 0
}

func buildProbe(cfg *release.Config, now time.Time) ops.Probe {
	p := ops.Probe{Unit: "unknown"}
	var details []string
	status := release.ReadGameStatus(cfg, now)
	if status.Known {
		p.Unit = "active"
		p.Version = status.Version
		p.Drained = status.Drained
		draining := status.Draining
		p.Draining = &draining
	} else if status.Reason != "" {
		details = append(details, "status: "+status.Reason)
	}
	st, err := release.LoadState(release.NewPaths(cfg.Root))
	if err != nil {
		details = append(details, "state: "+err.Error())
	} else {
		if st.Waiting != nil {
			p.Pending = true
		}
		if st.Previous != nil {
			p.Previous = st.Previous.ID
		}
		if st.LastResult != nil {
			details = append(details, formatLastResult(st.LastResult))
		}
	}
	stopped, serr := release.StoppedState(cfg)
	if serr != nil {
		details = append(details, "stopped: "+serr.Error())
	} else if stopped {
		details = append(details, "game is stopped on purpose (deliberate stop; release start clears it)")
	}
	p.Detail = strings.Join(details, "; ")
	return p
}

func formatLastResult(lr *release.LastResult) string {
	var b strings.Builder
	b.WriteString("last result: ")
	b.WriteString(lr.Result)
	if lr.Reason != "" {
		b.WriteString(" (" + lr.Reason + ")")
	}
	if lr.Release != nil && lr.Release.ID != "" {
		b.WriteString(" release " + lr.Release.ID)
	}
	if lr.FinishedAt != "" {
		b.WriteString(" at " + lr.FinishedAt)
	}
	if lr.Message != "" {
		b.WriteString(": " + lr.Message)
	}
	return b.String()
}

func releaseAdapterCmd(args []string, stdout, stderr io.Writer) int {
	f, game, server, code, ok := parseVerbFlags("adapter", args, nil, nil, stderr)
	if !ok {
		return code
	}
	cfg, err := release.LoadConfig(configDirFrom(f), game, server)
	if err != nil {
		fmt.Fprintf(stderr, "peekaboo-ctl release adapter: %v\n", err)
		return 1
	}
	text := adapterTOML(cfg, configDirFrom(f), executablePath())
	if _, err := io.WriteString(stdout, text); err != nil {
		fmt.Fprintf(stderr, "peekaboo-ctl release adapter: %v\n", err)
		return 1
	}
	return 0
}

func executablePath() string {
	if exe, err := os.Executable(); err == nil {
		if resolved, err := filepath.EvalSymlinks(exe); err == nil {
			exe = resolved
		}
		if info, err := os.Stat(exe); err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0 {
			return exe
		}
	}
	return "/usr/local/bin/peekaboo-ctl"
}

// tomlString quotes s as a TOML basic string, escaping only sequences TOML
// defines so control characters cannot produce invalid TOML.
func tomlString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '\b':
			b.WriteString(`\b`)
		case '\t':
			b.WriteString(`\t`)
		case '\n':
			b.WriteString(`\n`)
		case '\f':
			b.WriteString(`\f`)
		case '\r':
			b.WriteString(`\r`)
		default:
			if r < 0x20 || r == 0x7f {
				fmt.Fprintf(&b, `\u%04x`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

func quoteList(items []string) string {
	parts := make([]string, len(items))
	for i, s := range items {
		parts[i] = tomlString(s)
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

func adapterTOML(cfg *release.Config, configDir, ctl string) string {
	probe := []string{ctl, "release", "probe", "--game", cfg.GameID, "--server", cfg.ServerID}
	if configDir != release.DefaultConfigDir {
		probe = append(probe, "--config-dir", configDir)
	}
	trigger := func(verb string) []string {
		return []string{ctl, "release", "trigger", verb, "--game", cfg.GameID, "--server", cfg.ServerID}
	}
	writableSet := map[string]bool{cfg.Root: true}
	for _, p := range []string{cfg.HoldFile, cfg.LockFile, cfg.StoppedFile} {
		if p != "" {
			writableSet[filepath.Dir(p)] = true
		}
	}
	var writable []string
	for p := range writableSet {
		writable = append(writable, p)
	}
	sort.Strings(writable)

	var b strings.Builder
	b.WriteString("[adapter]\n")
	fmt.Fprintf(&b, "game_id = %s\n", tomlString(cfg.GameID))
	fmt.Fprintf(&b, "server_id = %s\n", tomlString(cfg.ServerID))
	fmt.Fprintf(&b, "probe = %s\n", quoteList(probe))
	fmt.Fprintf(&b, "hold_file = %s\n", tomlString(cfg.HoldFile))
	fmt.Fprintf(&b, "native_lock = %s\n", tomlString(cfg.LockFile))
	fmt.Fprintf(&b, "writable_paths = %s\n", quoteList(writable))
	for _, a := range []struct {
		name string
		verb string
	}{
		{"restart", "restart"},
		{"apply_pending", "apply"},
		{"rollback", "rollback"},
		{"discard_pending", "discard"},
	} {
		fmt.Fprintf(&b, "\n[actions.%s]\n", a.name)
		fmt.Fprintf(&b, "argv = %s\n", quoteList(trigger(a.verb)))
		b.WriteString("timeout = \"30s\"\n")
	}
	return b.String()
}

func releasePackCmd(args []string, stdout, stderr io.Writer) int {
	f, err := parseReleaseArgs(args,
		map[string]bool{"server": true, "web": true, "commit": true, "metadata": true, "out": true,
			"requires-addon-version": true, "requires-form": true},
		map[string]bool{})
	if err != nil {
		fmt.Fprintf(stderr, "peekaboo-ctl release pack: %v\n", err)
		return 2
	}
	if len(f.pos) > 0 {
		fmt.Fprintf(stderr, "peekaboo-ctl release pack: unexpected positional argument %q\n", f.pos[0])
		return 2
	}
	serverDir := f.value("server")
	if serverDir == "" {
		fmt.Fprintln(stderr, "peekaboo-ctl release pack: --server is required")
		return 2
	}
	var requires *release.Requires
	requireAddon := f.value("requires-addon-version")
	requireForms := f.vals["requires-form"]
	if requireAddon != "" || len(requireForms) > 0 {
		if requireAddon == "" {
			fmt.Fprintln(stderr, "peekaboo-ctl release pack: --requires-form requires --requires-addon-version")
			return 2
		}
		if len(f.vals["requires-addon-version"]) > 1 {
			fmt.Fprintln(stderr, "peekaboo-ctl release pack: --requires-addon-version may be given only once")
			return 2
		}
		requires = &release.Requires{AddonVersion: requireAddon, Forms: make([]release.RequireForm, 0, len(requireForms))}
		for _, raw := range requireForms {
			id, verRaw, ok := strings.Cut(raw, ":")
			if !ok || id == "" || verRaw == "" || strings.Contains(verRaw, ":") || strings.Trim(verRaw, "0123456789") != "" {
				fmt.Fprintf(stderr, "peekaboo-ctl release pack: --requires-form %q must be ID:VERSION\n", raw)
				return 2
			}
			ver, err := strconv.Atoi(verRaw)
			if err != nil {
				fmt.Fprintf(stderr, "peekaboo-ctl release pack: --requires-form %q: invalid version\n", raw)
				return 2
			}
			requires.Forms = append(requires.Forms, release.RequireForm{ID: id, Version: ver})
		}
		if err := release.ValidateRequires(requires); err != nil {
			fmt.Fprintf(stderr, "peekaboo-ctl release pack: requires: %v\n", err)
			return 2
		}
	}
	opts := release.PackOptions{
		ServerDir: serverDir,
		WebDir:    f.value("web"),
		Commit:    f.value("commit"),
		Metadata:  f.value("metadata"),
		Requires:  requires,
	}
	out := f.value("out")
	if out == "" {
		opts.Out = stdout
		if err := release.Pack(opts); err != nil {
			fmt.Fprintf(stderr, "peekaboo-ctl release pack: %v\n", err)
			return 1
		}
		return 0
	}
	dir := filepath.Dir(out)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(out)+".tmp-*")
	if err != nil {
		fmt.Fprintf(stderr, "peekaboo-ctl release pack: %v\n", err)
		return 1
	}
	tmpName := tmp.Name()
	done := false
	defer func() {
		if !done {
			_ = tmp.Close()
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0o644); err != nil {
		fmt.Fprintf(stderr, "peekaboo-ctl release pack: %v\n", err)
		return 1
	}
	opts.Out = tmp
	if err := release.Pack(opts); err != nil {
		fmt.Fprintf(stderr, "peekaboo-ctl release pack: %v\n", err)
		return 1
	}
	if err := tmp.Sync(); err != nil {
		fmt.Fprintf(stderr, "peekaboo-ctl release pack: %v\n", err)
		return 1
	}
	if err := tmp.Close(); err != nil {
		fmt.Fprintf(stderr, "peekaboo-ctl release pack: %v\n", err)
		return 1
	}
	if err := os.Rename(tmpName, out); err != nil {
		fmt.Fprintf(stderr, "peekaboo-ctl release pack: %v\n", err)
		return 1
	}
	done = true
	return 0
}

func ensureResultDir(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("result directory %s is a symlink", dir)
	}
	if !info.IsDir() {
		return fmt.Errorf("result path %s is not a directory", dir)
	}
	if os.Geteuid() == 0 {
		if st, ok := info.Sys().(*syscall.Stat_t); ok && st.Uid != 0 {
			return fmt.Errorf("result directory %s is owned by uid %d, want root", dir, st.Uid)
		}
	}
	if info.Mode().Perm() != 0o755 {
		if err := os.Chmod(dir, 0o755); err != nil {
			return err
		}
	}
	return nil
}

func writeResultFile(dir, path string, data []byte) error {
	if err := ensureResultDir(dir); err != nil {
		return err
	}
	var suffix [8]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return err
	}
	tmp := filepath.Join(dir, "."+filepath.Base(path)+".tmp-"+hex.EncodeToString(suffix[:]))
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0o644)
	if err != nil {
		return err
	}
	ok := false
	defer func() {
		if !ok {
			_ = f.Close()
			_ = os.Remove(tmp)
		}
	}()
	if err := f.Chmod(0o644); err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	ok = true
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

func readResultFile(path string) ([]byte, bool, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC|syscall.O_NONBLOCK, 0)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, false, nil
		}
		if errors.Is(err, syscall.ELOOP) {
			return nil, false, fmt.Errorf("result file %s is a symlink", path)
		}
		return nil, false, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, false, err
	}
	if !info.Mode().IsRegular() {
		return nil, false, fmt.Errorf("result file %s is not a regular file", path)
	}
	const maxResultBytes = 1 << 20
	if info.Size() > maxResultBytes {
		return nil, false, fmt.Errorf("result file %s exceeds 1 MiB", path)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxResultBytes+1))
	if err != nil {
		return nil, false, err
	}
	if len(data) > maxResultBytes {
		return nil, false, fmt.Errorf("result file %s exceeds 1 MiB", path)
	}
	return data, true, nil
}

func resultInvocation(data []byte) string {
	var meta struct {
		InvocationID string `json:"invocation_id"`
	}
	if err := json.Unmarshal(data, &meta); err != nil {
		return ""
	}
	return meta.InvocationID
}

func resultPathFor(game, server, verb string) string {
	return filepath.Join(releaseRunDir, game+"."+server+"."+verb+".json")
}

func releaseRunCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	f, err := parseReleaseArgs(args, map[string]bool{"config-dir": true}, map[string]bool{"json": true})
	if err != nil {
		fmt.Fprintf(stderr, "peekaboo-ctl release run: %v\n", err)
		return 2
	}
	if len(f.pos) != 1 {
		fmt.Fprintln(stderr, "usage: peekaboo-ctl release run <game>.<server>.<verb> [--config-dir DIR]")
		return 2
	}
	parts := strings.Split(f.pos[0], ".")
	if len(parts) != 3 || !ops.ValidGameID(parts[0]) || !ops.ValidServerID(parts[1]) || !runVerbs[parts[2]] {
		fmt.Fprintf(stderr, "peekaboo-ctl release run: invalid instance %q\n", f.pos[0])
		return 2
	}
	game, server, verb := parts[0], parts[1], parts[2]
	cfg, err := release.LoadConfig(configDirFrom(f), game, server)
	var res release.Result
	if err != nil {
		res = errorResult(err.Error())
	} else {
		e := engineFactory(cfg)
		switch verb {
		case "tick":
			res = e.Tick(ctx)
		case "apply":
			res = e.Apply(ctx, release.ApplyOptions{})
		case "apply-force":
			res = e.Apply(ctx, release.ApplyOptions{Force: true})
		case "rollback":
			res = e.Rollback(ctx, release.RollbackOptions{})
		case "restart":
			res = e.Restart(ctx, release.RestartOptions{})
		case "restart-force":
			res = e.Restart(ctx, release.RestartOptions{Force: true})
		case "discard":
			res = e.Discard(ctx)
		case "hold-set":
			res = e.SetHold(ctx, true)
		case "hold-clear":
			res = e.SetHold(ctx, false)
		case "boot":
			res = e.Boot(ctx)
		case "shutdown":
			res = e.Shutdown(ctx)
		}
	}
	wire := wireResult(res)
	if id := strings.TrimSpace(os.Getenv("INVOCATION_ID")); len(id) == 32 && isLowerHex(id) {
		wire.InvocationID = id
	}
	data, err := json.Marshal(wire)
	if err != nil {
		fmt.Fprintf(stderr, "peekaboo-ctl release run: encode result: %v\n", err)
		return 1
	}
	data = append(data, '\n')
	path := resultPathFor(game, server, verb)
	if err := writeResultFile(releaseRunDir, path, data); err != nil {
		fmt.Fprintf(stderr, "peekaboo-ctl release run: write result: %v\n", err)
		return 1
	}
	return res.ExitCode()
}

func releaseTriggerCmd(args []string, stdout, stderr io.Writer) int {
	f, err := parseReleaseArgs(args,
		map[string]bool{"game": true, "server": true},
		map[string]bool{"json": true})
	if err != nil {
		fmt.Fprintf(stderr, "peekaboo-ctl release trigger: %v\n", err)
		return 2
	}
	if len(f.pos) != 1 {
		fmt.Fprintln(stderr, "usage: peekaboo-ctl release trigger VERB --game G --server S")
		return 2
	}
	verb := f.pos[0]
	if !triggerVerbs[verb] {
		fmt.Fprintf(stderr, "peekaboo-ctl release trigger: invalid verb %q\n", verb)
		return 2
	}
	game := f.value("game")
	server := f.value("server")
	if game == "" || server == "" {
		fmt.Fprintln(stderr, "peekaboo-ctl release trigger: --game and --server are required")
		return 2
	}
	if !ops.ValidGameID(game) {
		fmt.Fprintf(stderr, "peekaboo-ctl release trigger: invalid --game %q\n", game)
		return 2
	}
	if !ops.ValidServerID(server) {
		fmt.Fprintf(stderr, "peekaboo-ctl release trigger: invalid --server %q\n", server)
		return 2
	}
	if triggerRequireRoot && os.Geteuid() != 0 {
		return emitResult(stdout, errorResult("release trigger must run as root"))
	}
	bin, err := resolveSystemctl()
	if err != nil {
		return emitResult(stdout, errorResult(err.Error()))
	}
	path := resultPathFor(game, server, verb)
	oldData, exists, err := readResultFile(path)
	if err != nil {
		return emitResult(stdout, errorResult(err.Error()))
	}
	oldID := ""
	if exists {
		oldID = resultInvocation(oldData)
	}
	unit := fmt.Sprintf("peekaboo-release@%s.%s.%s.service", game, server, verb)
	res, err := ops.RunArgv([]string{bin, "start", "--no-block", unit}, 10*time.Second, ops.MaxOutputBytes, 0)
	if err != nil {
		return emitResult(stdout, errorResult(fmt.Sprintf("start %s: %v", unit, err)))
	}
	if res.TimedOut {
		return emitResult(stdout, errorResult(fmt.Sprintf("start %s timed out", unit)))
	}
	if res.ExitCode != 0 {
		msg := strings.TrimSpace(res.Stderr)
		if msg == "" {
			msg = strings.TrimSpace(res.Stdout)
		}
		if msg == "" {
			msg = fmt.Sprintf("systemctl exited with code %d", res.ExitCode)
		}
		return emitResult(stdout, errorResult(msg))
	}
	deadline := time.Now().Add(triggerTimeout)
	for {
		data, exists, err := readResultFile(path)
		if err != nil {
			return emitResult(stdout, errorResult(err.Error()))
		}
		if exists && resultInvocation(data) != oldID {
			var parsed struct {
				Result string `json:"result"`
			}
			if err := json.Unmarshal(data, &parsed); err != nil || parsed.Result == "" {
				msg := "result file is not valid JSON"
				if err != nil {
					msg = "result file is not valid JSON: " + err.Error()
				}
				return emitResult(stdout, errorResult(msg))
			}
			trimmed := strings.TrimSpace(string(data))
			if _, err := io.WriteString(stdout, trimmed+"\n"); err != nil {
				return 1
			}
			code := release.Result{Result: parsed.Result}.ExitCode()
			if parsed.Result == release.ResultWaiting || parsed.Result == release.ResultStarted {
				code = 0
			}
			return code
		}
		if !time.Now().Before(deadline) {
			break
		}
		wait := triggerPoll
		if remaining := time.Until(deadline); remaining < wait {
			wait = remaining
		}
		if wait > 0 {
			time.Sleep(wait)
		}
	}
	if err := writeJSONLine(stdout, struct {
		Schema int    `json:"schema"`
		Result string `json:"result"`
	}{Schema: 1, Result: release.ResultStarted}); err != nil {
		return 1
	}
	return 0
}

func resolveSystemctl() (string, error) {
	info, err := os.Stat(systemctlBin)
	if err != nil {
		return "", fmt.Errorf("systemctl not found at %s: %w", systemctlBin, err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return "", fmt.Errorf("systemctl at %s is not an executable regular file", systemctlBin)
	}
	return systemctlBin, nil
}

func isLowerHex(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}
