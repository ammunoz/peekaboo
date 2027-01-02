// Command peekaboo is the Peekaboo service and operator CLI.
package main

import (
	"context"
	"fmt"
	"io"
	"os"

	"github.com/ammunoz/peekaboo/internal/store"
)

// version and commit are set at build time with -ldflags "-X main.version=... -X main.commit=...".
var (
	version = "dev"
	commit  = "dev"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) == 0 {
		usage(os.Stderr)
		return 2
	}
	ctx := context.Background()
	switch args[0] {
	case "serve":
		return serveCmd(ctx, args[1:], os.Stderr)
	case "game":
		return gameCmd(ctx, args[1:], os.Stdout, os.Stderr)
	case "server":
		return serverCmd(ctx, args[1:], os.Stdout, os.Stderr)
	case "manifest":
		return manifestCmdWithStdin(ctx, args[1:], os.Stdin, os.Stdout, os.Stderr)
	case "release-info":
		return releaseInfoCmd(ctx, args[1:], os.Stdout, os.Stderr)
	case "list-servers":
		return listServersCmd(ctx, args[1:], os.Stdout, os.Stderr)
	case "doctor":
		return doctorRun(args[1:], os.Stdout, os.Stderr)
	case "backup":
		return backupCmd(ctx, args[1:], os.Stdout, os.Stderr)
	case "restore":
		return restoreCmd(ctx, args[1:], os.Stdout, os.Stderr, os.Stdin)
	case "alerts":
		return alertsCmd(ctx, args[1:], os.Stdout, os.Stderr)
	case "version":
		return versionCmd(args[1:], os.Stdout, os.Stderr)
	case "help", "-h", "--help":
		usage(os.Stdout)
		return 0
	default:
		fmt.Fprintf(os.Stderr, "peekaboo: unknown command %q\n", args[0])
		usage(os.Stderr)
		return 2
	}
}

func usage(w *os.File) {
	fmt.Fprint(w, `usage: peekaboo <command> [flags]

commands:
  serve          run the admin API, agent WebSocket and ingest listeners
  game add       create or rename a game
  server add     create a game server key and row
  server status  show a registered game server's live status
  manifest add   validate and register a peekaboo.json for a game
  manifest check check a peekaboo.json against a database without changing it
  release-info   print the service version and registered forms as JSON for a game
  list-servers   list registered game servers
  doctor         check a game project's manifest, key file and service health
  backup         take a compressed, verified SQLite backup (backup verify --file PATH)
  restore        restore a backup archive (--file PATH --yes [--force])
  alerts         test-webhook: send one test message to the configured alert webhook
  version        print the version
`)
}

func versionCmd(args []string, stdout, stderr io.Writer) int {
	jsonOut := false
	switch len(args) {
	case 0:
	case 1:
		if args[0] != "--json" && args[0] != "-json" {
			fmt.Fprintln(stderr, "usage: peekaboo version [--json]")
			return 2
		}
		jsonOut = true
	default:
		fmt.Fprintln(stderr, "usage: peekaboo version [--json]")
		return 2
	}
	if jsonOut {
		if err := printJSON(stdout, struct {
			Version         string `json:"version"`
			Commit          string `json:"commit"`
			DatabaseVersion int    `json:"database_version"`
		}{Version: version, Commit: commit, DatabaseVersion: store.MaxMigrationVersion()}); err != nil {
			fmt.Fprintf(stderr, "peekaboo version: %v\n", err)
			return 1
		}
		return 0
	}
	fmt.Fprintf(stdout, "peekaboo %s\n", version)
	return 0
}
