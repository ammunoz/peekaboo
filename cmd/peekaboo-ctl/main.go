// Command peekaboo-ctl is the root helper daemon and adapter/hold CLI.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/ammunoz/peekaboo/internal/ops"
)

// version and commit are set at build time with
// -ldflags "-X main.version=... -X main.commit=...".
var (
	version = "dev"
	commit  = "dev"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func usage(w *os.File) {
	fmt.Fprint(w, `usage: peekaboo-ctl <command> [flags]

commands:
  serve          run the helper daemon (socket-activated or on --socket PATH)
  release        stage, apply, roll back and inspect game releases
  adapter add    validate and register an adapter TOML file
  adapter remove remove a registered adapter by game and server
  adapter test   run an adapter's probe only
  hold set       create the hold file under the native lock
  hold clear     remove the hold file under the native lock
  hold status    show hold support and current hold state
  version        print the version

defaults: --socket /run/peekaboo-ctl/control.sock --adapters-dir /etc/peekaboo/adapters.d
`)
}

func run(args []string, stdout, stderr *os.File) int {
	return runWithIO(args, os.Stdin, stdout, stderr)
}

func runWithIO(args []string, stdin io.Reader, stdout, stderr *os.File) int {
	if len(args) == 0 {
		usage(stderr)
		return 2
	}
	switch args[0] {
	case "serve":
		return serveCmd(args[1:], stderr)
	case "release":
		return releaseCmd(args[1:], stdin, stdout, stderr)
	case "adapter":
		return adapterCmd(args[1:], stdout, stderr)
	case "hold":
		return holdCmd(args[1:], stdout, stderr)
	case "version":
		return versionCmd(args[1:], stdout, stderr)
	case "help", "-h", "--help":
		usage(stdout)
		return 0
	default:
		fmt.Fprintf(stderr, "peekaboo-ctl: unknown command %q\n", args[0])
		usage(stderr)
		return 2
	}
}

// parseArgs parses --name value and --name=value flags in any order,
// collecting positionals. known lists accepted flag names.
func parseArgs(args []string, known map[string]bool) (map[string][]string, []string, error) {
	flags := map[string][]string{}
	var pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			pos = append(pos, args[i+1:]...)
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
			if !known[name] {
				return nil, nil, fmt.Errorf("unknown flag --%s", name)
			}
			if !hasVal {
				if i+1 >= len(args) {
					return nil, nil, fmt.Errorf("flag --%s requires a value", name)
				}
				i++
				val = args[i]
			}
			flags[name] = append(flags[name], val)
			continue
		}
		if strings.HasPrefix(a, "-") && a != "-" {
			return nil, nil, fmt.Errorf("unknown flag %s", a)
		}
		pos = append(pos, a)
	}
	return flags, pos, nil
}

func lastFlag(flags map[string][]string, name, def string) string {
	vals := flags[name]
	if len(vals) == 0 {
		return def
	}
	return vals[len(vals)-1]
}

func printJSON(w *os.File, v any) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func serveCmd(args []string, stderr *os.File) int {
	flags, pos, err := parseArgs(args, map[string]bool{
		"socket": true, "adapters-dir": true, "allow-uid": true,
	})
	if err != nil || len(pos) > 0 {
		if err != nil {
			fmt.Fprintf(stderr, "peekaboo-ctl serve: %v\n", err)
		} else {
			fmt.Fprintln(stderr, "peekaboo-ctl serve: unexpected positional arguments")
		}
		return 2
	}
	socketPath := lastFlag(flags, "socket", ops.DefaultHelperSocket)
	adaptersDir := lastFlag(flags, "adapters-dir", ops.DefaultAdaptersDir)
	var uids []uint32
	for _, raw := range flags["allow-uid"] {
		n, err := strconv.ParseUint(strings.TrimSpace(raw), 10, 32)
		if err != nil {
			fmt.Fprintf(stderr, "peekaboo-ctl serve: invalid --allow-uid %q\n", raw)
			return 2
		}
		uids = append(uids, uint32(n))
	}
	if len(uids) == 0 {
		u, err := user.Lookup("peekaboo")
		if err != nil {
			fmt.Fprintln(stderr, "peekaboo-ctl serve: user peekaboo not found; pass --allow-uid UID")
			return 1
		}
		n, err := strconv.ParseUint(u.Uid, 10, 32)
		if err != nil {
			fmt.Fprintln(stderr, "peekaboo-ctl serve: invalid peekaboo uid")
			return 1
		}
		uids = append(uids, uint32(n))
	}
	ln, cleanup, err := listen(socketPath)
	if err != nil {
		fmt.Fprintf(stderr, "peekaboo-ctl serve: %v\n", err)
		return 1
	}
	defer cleanup()
	helper := ops.NewHelper(ops.HelperConfig{
		AdaptersDir: adaptersDir,
		AllowedUIDs: uids,
		Audit:       stderr,
	})
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := helper.Serve(ctx, ln); err != nil {
		fmt.Fprintf(stderr, "peekaboo-ctl serve: %v\n", err)
		return 1
	}
	return 0
}

// listen returns the systemd-activated socket (LISTEN_FDS=1, fd 3) when
// present, otherwise a fresh Unix socket at socketPath with mode 0660.
func listen(socketPath string) (net.Listener, func(), error) {
	fds := strings.TrimSpace(os.Getenv("LISTEN_FDS"))
	if fds != "" && fds != "0" {
		if fds != "1" {
			return nil, nil, fmt.Errorf("LISTEN_FDS=%s: expected exactly one socket", fds)
		}
		pid := strings.TrimSpace(os.Getenv("LISTEN_PID"))
		if pid != "" && pid != strconv.Itoa(os.Getpid()) {
			return nil, nil, errors.New("LISTEN_PID does not match this process")
		}
		f := os.NewFile(3, "systemd-socket")
		if f == nil {
			return nil, nil, errors.New("no socket on fd 3")
		}
		ln, err := net.FileListener(f)
		_ = f.Close()
		if err != nil {
			return nil, nil, fmt.Errorf("fd 3 listener: %w", err)
		}
		return ln, func() { _ = ln.Close() }, nil
	}
	if strings.TrimSpace(socketPath) == "" {
		return nil, nil, errors.New("socket path is required")
	}
	if fi, err := os.Lstat(socketPath); err == nil {
		if fi.Mode()&os.ModeSocket == 0 {
			return nil, nil, fmt.Errorf("socket path %s exists and is not a socket", socketPath)
		}
		if err := os.Remove(socketPath); err != nil {
			return nil, nil, fmt.Errorf("remove stale socket: %w", err)
		}
	}
	if dir := filepath.Dir(socketPath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, nil, fmt.Errorf("create socket dir: %w", err)
		}
	}
	ln, err := net.Listen("unix", socketPath)
	if err != nil {
		return nil, nil, fmt.Errorf("listen unix %s: %w", socketPath, err)
	}
	if err := os.Chmod(socketPath, 0o660); err != nil {
		_ = ln.Close()
		_ = os.Remove(socketPath)
		return nil, nil, fmt.Errorf("chmod socket: %w", err)
	}
	if os.Geteuid() == 0 {
		if g, gerr := user.LookupGroup("peekaboo"); gerr == nil {
			if gid, perr := strconv.Atoi(g.Gid); perr == nil {
				_ = os.Chown(socketPath, 0, gid)
			}
		}
	}
	return ln, func() {
		_ = ln.Close()
		_ = os.Remove(socketPath)
	}, nil
}

type adapterCLIOutput struct {
	ops.AdapterSummary
	ReadWritePathsRefresh string `json:"readwrite_paths_refresh"`
	ReadWritePathsWarning string `json:"readwrite_paths_warning,omitempty"`
}

func printAdapterSummary(stdout, stderr *os.File, cmd string, a *ops.Adapter, refresh readwriteRefreshResult) int {
	out := adapterCLIOutput{
		AdapterSummary:        a.Summary(),
		ReadWritePathsRefresh: refresh.Status,
		ReadWritePathsWarning: refresh.Warning,
	}
	if err := printJSON(stdout, out); err != nil {
		fmt.Fprintf(stderr, "peekaboo-ctl adapter %s: %v\n", cmd, err)
		return 1
	}
	return 0
}

func adapterCmd(args []string, stdout, stderr *os.File) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: peekaboo-ctl adapter add FILE | adapter remove GAME SERVER | adapter test GAME SERVER")
		return 2
	}
	switch args[0] {
	case "add":
		flags, pos, err := parseArgs(args[1:], map[string]bool{"adapters-dir": true})
		if err != nil || len(pos) != 1 {
			if err != nil {
				fmt.Fprintf(stderr, "peekaboo-ctl adapter add: %v\n", err)
			} else {
				fmt.Fprintln(stderr, "usage: peekaboo-ctl adapter add FILE [--adapters-dir DIR]")
			}
			return 2
		}
		dir := lastFlag(flags, "adapters-dir", defaultAdaptersDir)
		a, err := ops.RegisterAdapter(dir, pos[0])
		if err != nil {
			fmt.Fprintf(stderr, "peekaboo-ctl adapter add: %v\n", err)
			return 1
		}
		refresh := refreshHelperReadWritePaths(dir, stderr)
		return printAdapterSummary(stdout, stderr, "add", a, refresh)
	case "remove":
		flags, pos, err := parseArgs(args[1:], map[string]bool{"adapters-dir": true})
		if err != nil || len(pos) != 2 {
			if err != nil {
				fmt.Fprintf(stderr, "peekaboo-ctl adapter remove: %v\n", err)
			} else {
				fmt.Fprintln(stderr, "usage: peekaboo-ctl adapter remove GAME SERVER [--adapters-dir DIR]")
			}
			return 2
		}
		dir := lastFlag(flags, "adapters-dir", defaultAdaptersDir)
		a, err := ops.RemoveAdapter(dir, pos[0], pos[1])
		if err != nil {
			fmt.Fprintf(stderr, "peekaboo-ctl adapter remove: %v\n", err)
			return 1
		}
		refresh := refreshHelperReadWritePaths(dir, stderr)
		return printAdapterSummary(stdout, stderr, "remove", a, refresh)
	case "test":
		flags, pos, err := parseArgs(args[1:], map[string]bool{"adapters-dir": true})
		if err != nil || len(pos) != 2 {
			if err != nil {
				fmt.Fprintf(stderr, "peekaboo-ctl adapter test: %v\n", err)
			} else {
				fmt.Fprintln(stderr, "usage: peekaboo-ctl adapter test GAME SERVER [--adapters-dir DIR]")
			}
			return 2
		}
		dir := lastFlag(flags, "adapters-dir", defaultAdaptersDir)
		a, err := ops.LoadAdapter(dir, pos[0], pos[1])
		if err != nil {
			fmt.Fprintf(stderr, "peekaboo-ctl adapter test: %v\n", err)
			return 1
		}
		probe, _, oerr := ops.RunProbeForAdapter(a)
		if oerr != nil {
			fmt.Fprintf(stderr, "peekaboo-ctl adapter test: %s: %s\n", oerr.Code, oerr.Message)
			return 1
		}
		if err := printJSON(stdout, probe); err != nil {
			fmt.Fprintf(stderr, "peekaboo-ctl adapter test: %v\n", err)
			return 1
		}
		return 0
	default:
		fmt.Fprintf(stderr, "peekaboo-ctl adapter: unknown subcommand %q\n", args[0])
		return 2
	}
}

func holdCmd(args []string, stdout, stderr *os.File) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: peekaboo-ctl hold set|clear|status --game G --server S [--adapters-dir DIR]")
		return 2
	}
	sub := args[0]
	if sub != "set" && sub != "clear" && sub != "status" {
		fmt.Fprintf(stderr, "peekaboo-ctl hold: unknown subcommand %q\n", sub)
		return 2
	}
	flags, pos, err := parseArgs(args[1:], map[string]bool{
		"game": true, "server": true, "adapters-dir": true, "reason": true, "actor": true,
	})
	if err != nil || len(pos) != 0 {
		if err != nil {
			fmt.Fprintf(stderr, "peekaboo-ctl hold: %v\n", err)
		} else {
			fmt.Fprintln(stderr, "peekaboo-ctl hold: unexpected positional arguments")
		}
		return 2
	}
	game := lastFlag(flags, "game", "")
	server := lastFlag(flags, "server", "")
	dir := lastFlag(flags, "adapters-dir", ops.DefaultAdaptersDir)
	if game == "" || server == "" {
		fmt.Fprintln(stderr, "peekaboo-ctl hold: --game and --server are required")
		return 2
	}
	a, err := ops.LoadAdapter(dir, game, server)
	if err != nil {
		fmt.Fprintf(stderr, "peekaboo-ctl hold: %v\n", err)
		return 1
	}
	switch sub {
	case "set":
		if !a.HoldCapable() {
			fmt.Fprintln(stderr, "peekaboo-ctl hold: hold is not supported by this adapter")
			return 1
		}
		actor := lastFlag(flags, "actor", "peekaboo-ctl")
		reason := lastFlag(flags, "reason", "")
		if err := ops.SetHold(a, actor, reason, time.Now()); err != nil {
			fmt.Fprintf(stderr, "peekaboo-ctl hold set: %v\n", err)
			return 1
		}
		_ = printJSON(stdout, map[string]any{"game_id": game, "server_id": server, "hold": true})
		return 0
	case "clear":
		if !a.HoldCapable() {
			fmt.Fprintln(stderr, "peekaboo-ctl hold: hold is not supported by this adapter")
			return 1
		}
		if err := ops.ClearHold(a); err != nil {
			fmt.Fprintf(stderr, "peekaboo-ctl hold clear: %v\n", err)
			return 1
		}
		_ = printJSON(stdout, map[string]any{"game_id": game, "server_id": server, "hold": false})
		return 0
	default: // status
		st := ops.ReadHoldState(a)
		out := map[string]any{
			"game_id": game, "server_id": server,
			"hold_supported": st.Supported, "hold": st.Held,
		}
		if st.Unknown {
			out["hold_unknown"] = true
		}
		if st.Error != "" {
			out["hold_error"] = st.Error
		}
		if st.Actor != "" {
			out["hold_actor"] = st.Actor
		}
		if st.Reason != "" {
			out["hold_reason"] = st.Reason
		}
		if st.At != 0 {
			out["hold_at"] = st.At
		}
		_ = printJSON(stdout, out)
		return 0
	}
}
