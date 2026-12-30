// Command peekaboo is the Peekaboo service and operator CLI.
package main

import (
	"context"
	"fmt"
	"io"
	"os"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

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
		return manifestCmd(ctx, args[1:], os.Stdout, os.Stderr)
	case "list-servers":
		return listServersCmd(ctx, args[1:], os.Stdout, os.Stderr)
	case "doctor":
		return doctorRun(args[1:], os.Stdout, os.Stderr)
	case "backup":
		return backupCmd(ctx, args[1:], os.Stdout, os.Stderr)
	case "restore":
		return restoreCmd(ctx, args[1:], os.Stdout, os.Stderr, os.Stdin)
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
  manifest add   validate and register a peekaboo.json for a game
  list-servers   list registered game servers
  doctor         check a game project's manifest, key file and service health
  backup         take a compressed, verified SQLite backup (backup verify --file PATH)
  restore        restore a backup archive (--file PATH --yes [--force])
  version        print the version
`)
}

func versionCmd(args []string, stdout, stderr io.Writer) int {
	if len(args) != 0 {
		fmt.Fprintln(stderr, "usage: peekaboo version")
		return 2
	}
	fmt.Fprintf(stdout, "peekaboo %s\n", version)
	return 0
}
