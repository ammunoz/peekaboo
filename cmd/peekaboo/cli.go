package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/ammunoz/peekaboo/internal/audit"
	"github.com/ammunoz/peekaboo/internal/config"
	"github.com/ammunoz/peekaboo/internal/manifest"
	"github.com/ammunoz/peekaboo/internal/statussock"
	"github.com/ammunoz/peekaboo/internal/store"
)

func resolveCLIDBPath(configPath, dbOverride string) (string, error) {
	cfg := config.Default()
	if configPath != "" {
		loaded, err := config.Load(configPath)
		if err != nil {
			return "", err
		}
		cfg = loaded
	}
	if dbOverride != "" {
		cfg.DB.Path = dbOverride
	}
	if strings.TrimSpace(cfg.DB.Path) == "" {
		return "", errors.New("db path is required")
	}
	return cfg.DB.Path, nil
}

func openStoreForCLI(configPath, dbOverride string) (*store.Store, error) {
	path, err := resolveCLIDBPath(configPath, dbOverride)
	if err != nil {
		return nil, err
	}
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return nil, fmt.Errorf("create db dir: %w", err)
		}
	}
	return store.Open(path)
}

func openReadOnlyStoreForCLI(configPath, dbOverride string) (*store.Store, error) {
	path, err := resolveCLIDBPath(configPath, dbOverride)
	if err != nil {
		return nil, err
	}
	return store.OpenReadOnly(path)
}

func printJSON(out io.Writer, v any) error {
	enc := json.NewEncoder(out)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func gameCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] != "add" {
		fmt.Fprintln(stderr, "usage: peekaboo game add --id ID --name NAME [--config PATH] [--db PATH]")
		return 2
	}
	fs := flag.NewFlagSet("game add", flag.ContinueOnError)
	fs.SetOutput(stderr)
	id := fs.String("id", "", "game id")
	name := fs.String("name", "", "display name")
	configPath := fs.String("config", "", "peekaboo.toml path")
	dbOverride := fs.String("db", "", "database path override")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	if *id == "" || strings.TrimSpace(*name) == "" {
		fmt.Fprintln(stderr, "peekaboo game add: --id and --name are required")
		return 1
	}
	if err := store.RequireGame(*id); err != nil {
		fmt.Fprintf(stderr, "peekaboo game add: %v\n", err)
		return 1
	}
	st, err := openStoreForCLI(*configPath, *dbOverride)
	if err != nil {
		fmt.Fprintf(stderr, "peekaboo game add: %v\n", err)
		return 1
	}
	defer st.Close()
	if err := st.UpsertGame(ctx, *id, *name, time.Now().UnixMilli()); err != nil {
		fmt.Fprintf(stderr, "peekaboo game add: %v\n", err)
		return 1
	}
	if err := printJSON(stdout, map[string]any{"game_id": *id, "display_name": *name}); err != nil {
		fmt.Fprintf(stderr, "peekaboo game add: %v\n", err)
		return 1
	}
	return 0
}

const serverUsage = "usage: peekaboo server add --game GAME --id ID --kind dedicated|client [--if-missing] [--key-out PATH] [--config PATH] [--db PATH]\n       peekaboo server rotate-key --game GAME --id ID [--key-out PATH] [--config PATH] [--db PATH]\n       peekaboo server status --game GAME --id ID [--json] [--wait DURATION] [--build-id ID] [--config PATH] [--db PATH]"

func serverCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, serverUsage)
		return 2
	}
	switch args[0] {
	case "add":
		return serverAddCmd(ctx, args[1:], stdout, stderr)
	case "rotate-key":
		return serverRotateKeyCmd(ctx, args[1:], stdout, stderr)
	case "status":
		return serverStatusCmd(ctx, args[1:], stdout, stderr)
	default:
		fmt.Fprintln(stderr, serverUsage)
		return 2
	}
}

func generateServerKey() (string, string, error) {
	keyIDRaw := make([]byte, 6)
	if _, err := rand.Read(keyIDRaw); err != nil {
		return "", "", err
	}
	secretRaw := make([]byte, 32)
	if _, err := rand.Read(secretRaw); err != nil {
		return "", "", err
	}
	return "k_" + hex.EncodeToString(keyIDRaw), base64.RawURLEncoding.EncodeToString(secretRaw), nil
}

func validServerID(id string) bool {
	return id != "" && len(id) <= 64 && !strings.ContainsAny(id, " \t\r\n")
}

func writeKeyFileAtomic(path, keyID, secret string) error {
	raw, err := json.MarshalIndent(map[string]string{"key_id": keyID, "secret": secret}, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	dir := filepath.Dir(path)
	if dir == "" {
		dir = "."
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create key dir: %w", err)
	}
	f, err := os.CreateTemp(dir, ".peekaboo-key-*.tmp")
	if err != nil {
		return fmt.Errorf("create key temp file: %w", err)
	}
	tmp := f.Name()
	keepTemp := true
	defer func() {
		if keepTemp {
			_ = os.Remove(tmp)
		}
	}()
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return fmt.Errorf("chmod key temp file: %w", err)
	}
	if _, err := f.Write(raw); err != nil {
		f.Close()
		return fmt.Errorf("write key file: %w", err)
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return fmt.Errorf("sync key file: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close key file: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("rename key file: %w", err)
	}
	keepTemp = false
	d, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("open key dir: %w", err)
	}
	syncErr := d.Sync()
	closeErr := d.Close()
	if syncErr != nil {
		return fmt.Errorf("sync key dir: %w", syncErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close key dir: %w", closeErr)
	}
	return nil
}

func serverAddCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("server add", flag.ContinueOnError)
	fs.SetOutput(stderr)
	game := fs.String("game", "", "game id")
	id := fs.String("id", "", "server id")
	kind := fs.String("kind", "", "dedicated or client")
	ifMissing := fs.Bool("if-missing", false, "exit 0 without changing an existing server of the same kind")
	keyOut := fs.String("key-out", "", "write the key file to this path")
	configPath := fs.String("config", "", "peekaboo.toml path")
	dbOverride := fs.String("db", "", "database path override")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *game == "" || *id == "" || (*kind != "dedicated" && *kind != "client") {
		fmt.Fprintln(stderr, "peekaboo server add: --game, --id and --kind dedicated|client are required")
		return 1
	}
	if err := store.RequireGame(*game); err != nil {
		fmt.Fprintf(stderr, "peekaboo server add: %v\n", err)
		return 1
	}
	if !validServerID(*id) {
		fmt.Fprintln(stderr, "peekaboo server add: invalid server id")
		return 1
	}
	st, err := openStoreForCLI(*configPath, *dbOverride)
	if err != nil {
		fmt.Fprintf(stderr, "peekaboo server add: %v\n", err)
		return 1
	}
	defer st.Close()
	if _, err := st.GetGame(ctx, *game); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			fmt.Fprintf(stderr, "peekaboo server add: game %q not found; run `peekaboo game add` first\n", *game)
		} else {
			fmt.Fprintf(stderr, "peekaboo server add: %v\n", err)
		}
		return 1
	}

	// existingSameKind handles the existing-row path for --if-missing: it heals
	// missing alert rules and prints no key material, then returns true.
	existingSameKind := func() (bool, error) {
		existing, err := st.GetServer(ctx, *game, *id)
		if err != nil {
			return false, err
		}
		if existing.Kind != *kind {
			return false, fmt.Errorf("server %q already exists with kind %q, not %q", *id, existing.Kind, *kind)
		}
		if err := st.SeedAlertRules(ctx, *game, *id, existing.Kind); err != nil {
			return false, err
		}
		result := map[string]any{
			"game_id":   *game,
			"server_id": *id,
			"kind":      existing.Kind,
			"created":   false,
		}
		if err := printJSON(stdout, result); err != nil {
			return false, err
		}
		return true, nil
	}

	if *ifMissing {
		ok, err := existingSameKind()
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			fmt.Fprintf(stderr, "peekaboo server add: %v\n", err)
			return 1
		}
		if ok {
			return 0
		}
	}

	keyID, secret, err := generateServerKey()
	if err != nil {
		fmt.Fprintf(stderr, "peekaboo server add: %v\n", err)
		return 1
	}
	srv := &store.Server{
		GameID:    *game,
		ServerID:  *id,
		Kind:      *kind,
		KeyID:     keyID,
		KeySecret: secret,
		CreatedAt: time.Now().UnixMilli(),
	}
	if err := st.CreateServer(ctx, srv); err != nil {
		if *ifMissing {
			// A racing add may have inserted the row; re-read and follow the
			// existing-server path, or surface the original error.
			if existing, getErr := st.GetServer(ctx, *game, *id); getErr == nil {
				if existing.Kind != *kind {
					fmt.Fprintf(stderr, "peekaboo server add: server %q already exists with kind %q, not %q\n", *id, existing.Kind, *kind)
					return 1
				}
				if seedErr := st.SeedAlertRules(ctx, *game, *id, existing.Kind); seedErr != nil {
					fmt.Fprintf(stderr, "peekaboo server add: %v\n", seedErr)
					return 1
				}
				result := map[string]any{
					"game_id":   *game,
					"server_id": *id,
					"kind":      existing.Kind,
					"created":   false,
				}
				if err := printJSON(stdout, result); err != nil {
					fmt.Fprintf(stderr, "peekaboo server add: %v\n", err)
					return 1
				}
				return 0
			}
		}
		fmt.Fprintf(stderr, "peekaboo server add: %v\n", err)
		return 1
	}
	if *keyOut != "" {
		if err := writeKeyFileAtomic(*keyOut, keyID, secret); err != nil {
			fmt.Fprintf(stderr, "peekaboo server add: %v (server was created; run `peekaboo server rotate-key --game %q --id %q --key-out %q` to get a key)\n", err, *game, *id, *keyOut)
			return 1
		}
	}
	result := map[string]any{
		"game_id":   *game,
		"server_id": *id,
		"kind":      *kind,
		"key_id":    keyID,
		"secret":    secret,
	}
	if *ifMissing {
		result["created"] = true
	}
	if *keyOut != "" {
		result["key_file"] = *keyOut
	}
	if err := printJSON(stdout, result); err != nil {
		fmt.Fprintf(stderr, "peekaboo server add: %v\n", err)
		return 1
	}
	return 0
}

func serverRotateKeyCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("server rotate-key", flag.ContinueOnError)
	fs.SetOutput(stderr)
	game := fs.String("game", "", "game id")
	id := fs.String("id", "", "server id")
	keyOut := fs.String("key-out", "", "write the new key file to this path")
	configPath := fs.String("config", "", "peekaboo.toml path")
	dbOverride := fs.String("db", "", "database path override")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *game == "" || *id == "" {
		fmt.Fprintln(stderr, "peekaboo server rotate-key: --game and --id are required")
		return 1
	}
	if err := store.RequireGame(*game); err != nil {
		fmt.Fprintf(stderr, "peekaboo server rotate-key: %v\n", err)
		return 1
	}
	if !validServerID(*id) {
		fmt.Fprintln(stderr, "peekaboo server rotate-key: invalid server id")
		return 1
	}
	st, err := openStoreForCLI(*configPath, *dbOverride)
	if err != nil {
		fmt.Fprintf(stderr, "peekaboo server rotate-key: %v\n", err)
		return 1
	}
	defer st.Close()
	existing, err := st.GetServer(ctx, *game, *id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			fmt.Fprintf(stderr, "peekaboo server rotate-key: server %q for game %q not found\n", *id, *game)
		} else {
			fmt.Fprintf(stderr, "peekaboo server rotate-key: %v\n", err)
		}
		return 1
	}
	keyID, secret, err := generateServerKey()
	if err != nil {
		fmt.Fprintf(stderr, "peekaboo server rotate-key: %v\n", err)
		return 1
	}
	wroteKeyFile := false
	if *keyOut != "" {
		if err := writeKeyFileAtomic(*keyOut, keyID, secret); err != nil {
			fmt.Fprintf(stderr, "peekaboo server rotate-key: %v\n", err)
			return 1
		}
		wroteKeyFile = true
	}
	if err := st.RotateServerKey(ctx, *game, *id, keyID, secret); err != nil {
		if wroteKeyFile {
			// Keep the new file if the stored key already changed despite the
			// error, so the only copy of the secret is not lost.
			if stored, gerr := st.GetServer(ctx, *game, *id); gerr != nil || stored.KeyID != keyID {
				_ = os.Remove(*keyOut)
			}
		}
		fmt.Fprintf(stderr, "peekaboo server rotate-key: %v\n", err)
		return 1
	}
	result := map[string]any{
		"game_id":   *game,
		"server_id": *id,
		"kind":      existing.Kind,
		"key_id":    keyID,
		"secret":    secret,
	}
	if *keyOut != "" {
		result["key_file"] = *keyOut
	}
	if err := printJSON(stdout, result); err != nil {
		fmt.Fprintf(stderr, "peekaboo server rotate-key: %v\n", err)
		return 1
	}
	return 0
}

type serverStatusResult struct {
	Status       string  `json:"status"`
	Connected    bool    `json:"connected"`
	Registered   bool    `json:"registered"`
	Health       string  `json:"health"`
	GameVersion  *string `json:"game_version"`
	BuildID      *string `json:"build_id"`
	AddonVersion *string `json:"addon_version"`
	AddonCommit  *string `json:"addon_commit"`
	LastSeenAt   *int64  `json:"last_seen_at"`
	Message      string  `json:"message"`
}

func nullableString(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// serverStatusPollInterval is the delay between server status polls while
// waiting. Tests replace it with a short value.
var serverStatusPollInterval atomic.Int64

// pollServerStatus reads one server status snapshot from the open store and
// the status socket. It returns the result, a status name (connected,
// not_connected, service_not_running or error) and a message.
func pollServerStatus(ctx context.Context, st *store.Store, dbPath, game, id string) (serverStatusResult, string, string) {
	result := serverStatusResult{Status: "error"}
	srv, err := st.GetServer(ctx, game, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return result, "not_connected", "server is not registered"
		}
		return result, "error", err.Error()
	}
	result.Registered = true
	if srv.LastSeenAt != nil {
		v := *srv.LastSeenAt
		result.LastSeenAt = &v
	}

	reply, err := statussock.Query(dbPath, game, id)
	if err != nil {
		if errors.Is(err, statussock.ErrPathTooLong) ||
			errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ECONNREFUSED) {
			return result, "service_not_running", "service is not running"
		}
		return result, "error", err.Error()
	}
	if reply.Known {
		result.Health = reply.Health
		result.GameVersion = nullableString(reply.GameVersion)
		result.BuildID = nullableString(reply.BuildID)
		result.AddonVersion = nullableString(reply.AddonVersion)
		result.AddonCommit = nullableString(reply.AddonCommit)
		if reply.LastSeen > 0 && (result.LastSeenAt == nil || reply.LastSeen > *result.LastSeenAt) {
			v := reply.LastSeen
			result.LastSeenAt = &v
		}
	}
	liveHealth := reply.Health == "starting" || reply.Health == "ok" || reply.Health == "degraded"
	if reply.Known && reply.Connected && reply.HelloReceived && liveHealth {
		return result, "connected", ""
	}
	reason := "not connected"
	switch {
	case !reply.Known || !reply.Connected:
		reason = "not connected"
	case !reply.HelloReceived:
		reason = "no hello yet"
	case reply.Health == "unresponsive":
		reason = "unresponsive"
	case !liveHealth:
		reason = "health " + reply.Health
	}
	return result, "not_connected", reason
}

func serverStatusCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	const usage = "usage: peekaboo server status --game GAME --id ID [--json] [--wait DURATION] [--build-id ID] [--config PATH] [--db PATH]"
	var game, id, configPath, dbOverride, waitRaw, buildID string
	var jsonOut, waitSet, buildIDSet bool
	var positional []string
	valueFlag := func(a string) (name, value string, ok bool) {
		for _, f := range []string{"--game", "-game", "--id", "-id", "--wait", "-wait", "--build-id", "-build-id", "--config", "-config", "--db", "-db"} {
			if a == f {
				return strings.TrimLeft(f, "-"), "", true
			}
			if strings.HasPrefix(a, f+"=") {
				return strings.TrimLeft(f, "-"), a[len(f)+1:], true
			}
		}
		return "", "", false
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--json" || a == "-json" {
			jsonOut = true
			continue
		}
		if name, value, ok := valueFlag(a); ok {
			if !strings.Contains(a, "=") {
				if i+1 >= len(args) {
					fmt.Fprintln(stderr, usage)
					return 2
				}
				if next := args[i+1]; next != "-" && strings.HasPrefix(next, "-") {
					fmt.Fprintln(stderr, usage)
					return 2
				}
				i++
				value = args[i]
			}
			switch name {
			case "game":
				game = value
			case "id":
				id = value
			case "wait":
				waitRaw = value
				waitSet = true
			case "build-id":
				buildID = value
				buildIDSet = true
			case "config":
				configPath = value
			case "db":
				dbOverride = value
			}
			continue
		}
		if a == "-" || !strings.HasPrefix(a, "-") {
			positional = append(positional, a)
			continue
		}
		fmt.Fprintln(stderr, usage)
		return 2
	}
	if game == "" || id == "" || len(positional) > 0 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	var wait time.Duration
	if waitSet {
		d, err := time.ParseDuration(waitRaw)
		if err != nil || d <= 0 {
			fmt.Fprintln(stderr, usage)
			return 2
		}
		wait = d
	}
	if buildIDSet && strings.TrimSpace(buildID) == "" {
		fmt.Fprintln(stderr, usage)
		return 2
	}

	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	result := serverStatusResult{Status: "error"}
	finish := func(status string, code int, message string) int {
		result.Status = status
		result.Connected = status == "connected"
		result.Message = message
		if jsonOut {
			if err := printJSON(stdout, result); err != nil {
				fmt.Fprintf(stderr, "peekaboo server status: %v\n", err)
				return 1
			}
			return code
		}
		switch status {
		case "connected":
			var line string
			if result.BuildID != nil {
				line = fmt.Sprintf("connected: build_id %s health %s", *result.BuildID, result.Health)
			} else {
				line = fmt.Sprintf("connected: health %s", result.Health)
			}
			if message != "" {
				line += ": " + message
			}
			fmt.Fprintln(stdout, line)
		case "not_connected":
			if message == "not connected" || message == "" {
				fmt.Fprintln(stdout, "not connected")
			} else {
				fmt.Fprintf(stdout, "not connected: %s\n", message)
			}
		case "service_not_running":
			if message == "service is not running" || message == "" {
				fmt.Fprintln(stdout, "service not running")
			} else {
				fmt.Fprintf(stdout, "service not running: %s\n", message)
			}
		default:
			fmt.Fprintf(stderr, "error: %s\n", message)
		}
		return code
	}

	dbPath, err := resolveCLIDBPath(configPath, dbOverride)
	if err != nil {
		return finish("error", 1, err.Error())
	}
	st, err := store.OpenReadOnly(dbPath)
	if err != nil {
		return finish("error", 1, err.Error())
	}
	defer st.Close()

	waiting := waitSet
	var deadline time.Time
	if waiting {
		deadline = time.Now().Add(wait)
	}
	for {
		if ctx.Err() != nil {
			return 1
		}
		pollResult, pollStatus, pollMessage := pollServerStatus(ctx, st, dbPath, game, id)
		if ctx.Err() != nil {
			return 1
		}
		result = pollResult
		status := pollStatus
		code := 0
		message := pollMessage
		switch pollStatus {
		case "error":
			return finish("error", 1, pollMessage)
		case "service_not_running":
			code = 4
		case "not_connected":
			code = 3
		case "connected":
			if buildID == "" {
				return finish("connected", 0, "")
			}
			if result.BuildID != nil && *result.BuildID == buildID {
				return finish("connected", 0, "")
			}
			got := "unknown"
			if result.BuildID != nil {
				got = *result.BuildID
			}
			code = 3
			message = fmt.Sprintf("connected build %q does not match --build-id %q", got, buildID)
		}
		if !waiting {
			return finish(status, code, message)
		}
		if !time.Now().Before(deadline) {
			return finish(status, code, message)
		}
		sleep := time.Duration(serverStatusPollInterval.Load())
		if sleep <= 0 {
			sleep = time.Second
		}
		if remaining := time.Until(deadline); remaining < sleep {
			sleep = remaining
		}
		if sleep > 0 {
			timer := time.NewTimer(sleep)
			select {
			case <-ctx.Done():
				timer.Stop()
				return 1
			case <-timer.C:
			}
		}
	}
}

func manifestCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	return manifestCmdWithStdin(ctx, args, os.Stdin, stdout, stderr)
}

func manifestCmdWithStdin(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	const usage = "usage: peekaboo manifest add --game GAME FILE [--config PATH] [--db PATH]\n       peekaboo manifest check --game GAME FILE [--json] [--config PATH] [--db PATH]"
	if len(args) == 0 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	switch args[0] {
	case "add":
		return manifestAddCmd(ctx, args[1:], stdin, stdout, stderr)
	case "check":
		return manifestCheckCmd(ctx, args[1:], stdin, stdout, stderr)
	default:
		fmt.Fprintln(stderr, usage)
		return 2
	}
}

func readManifestInput(file string, stdin io.Reader) ([]byte, error) {
	if file != "-" {
		return os.ReadFile(file)
	}
	if stdin == nil {
		return nil, errors.New("stdin is required")
	}
	raw, err := io.ReadAll(io.LimitReader(stdin, manifest.MaxSize+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > manifest.MaxSize {
		return nil, fmt.Errorf("manifest exceeds %d bytes", manifest.MaxSize)
	}
	return raw, nil
}

func manifestAddCmd(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("manifest add", flag.ContinueOnError)
	fs.SetOutput(stderr)
	game := fs.String("game", "", "game id")
	configPath := fs.String("config", "", "peekaboo.toml path")
	dbOverride := fs.String("db", "", "database path override")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *game == "" || fs.NArg() != 1 {
		fmt.Fprintln(stderr, "usage: peekaboo manifest add --game GAME FILE [--config PATH] [--db PATH]")
		return 1
	}
	file := fs.Arg(0)
	if err := store.RequireGame(*game); err != nil {
		fmt.Fprintf(stderr, "peekaboo manifest add: %v\n", err)
		return 1
	}
	raw, err := readManifestInput(file, stdin)
	if err != nil {
		fmt.Fprintf(stderr, "peekaboo manifest add: %v\n", err)
		return 1
	}
	m, err := manifest.Parse(raw)
	if err != nil {
		fmt.Fprintf(stderr, "peekaboo manifest add: %v\n", err)
		return 1
	}
	if m.GameID != *game {
		fmt.Fprintf(stderr, "peekaboo manifest add: manifest game_id %q does not match --game %q\n", m.GameID, *game)
		return 1
	}
	canonical, err := manifest.Canonical(raw)
	if err != nil {
		fmt.Fprintf(stderr, "peekaboo manifest add: %v\n", err)
		return 1
	}
	hash, err := manifest.Hash(raw)
	if err != nil {
		fmt.Fprintf(stderr, "peekaboo manifest add: %v\n", err)
		return 1
	}
	st, err := openStoreForCLI(*configPath, *dbOverride)
	if err != nil {
		fmt.Fprintf(stderr, "peekaboo manifest add: %v\n", err)
		return 1
	}
	defer st.Close()
	if _, err := st.GetGame(ctx, *game); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			fmt.Fprintf(stderr, "peekaboo manifest add: game %q not found; run `peekaboo game add` first\n", *game)
		} else {
			fmt.Fprintf(stderr, "peekaboo manifest add: %v\n", err)
		}
		return 1
	}
	existing, err := st.GetActivityRules(ctx, *game)
	if err != nil {
		fmt.Fprintf(stderr, "peekaboo manifest add: %v\n", err)
		return 1
	}
	if err := manifest.CheckRulesVersion(existing, m); err != nil {
		fmt.Fprintf(stderr, "peekaboo manifest add: %v\n", err)
		return 1
	}
	now := time.Now().UnixMilli()
	if len(m.Feedback) > 0 {
		rows := make([]store.FeedbackFormRow, 0, len(m.Feedback))
		for _, f := range m.Feedback {
			def, defHash, err := manifest.FeedbackDefinition(f)
			if err != nil {
				fmt.Fprintf(stderr, "peekaboo manifest add: %v\n", err)
				return 1
			}
			rows = append(rows, store.FeedbackFormRow{
				FormID:      f.ID,
				Version:     f.Version,
				Hash:        defHash,
				Definition:  def,
				FirstSeenAt: now,
			})
		}
		if err := st.RegisterFeedbackForms(ctx, *game, rows); err != nil {
			fmt.Fprintf(stderr, "peekaboo manifest add: %v\n", err)
			return 1
		}
	}
	inserted, err := st.PutManifest(ctx, *game, hash, string(canonical), now, "cli")
	if err != nil {
		fmt.Fprintf(stderr, "peekaboo manifest add: %v\n", err)
		return 1
	}
	for _, a := range m.Activities {
		defHash, err := manifest.ActivityDefinitionHash(a)
		if err != nil {
			fmt.Fprintf(stderr, "peekaboo manifest add: %v\n", err)
			return 1
		}
		if _, err := st.PutActivityRule(ctx, *game, a.ID, a.RulesVersion, defHash); err != nil {
			fmt.Fprintf(stderr, "peekaboo manifest add: %v\n", err)
			return 1
		}
	}
	prevGame, _ := st.GetGame(ctx, *game)
	if err := st.SetCurrentManifest(ctx, *game, hash); err != nil {
		fmt.Fprintf(stderr, "peekaboo manifest add: %v\n", err)
		return 1
	}
	if prevGame != nil && prevGame.CurrentManifestHash != hash {
		servers, err := st.ListServers(ctx, *game)
		if err == nil {
			for _, srv := range servers {
				if srv.KeyID != "" {
					_ = st.SetServerDrift(ctx, *game, srv.ServerID, 1)
				}
			}
		}
	}
	aw := audit.New(st)
	_ = aw.Write(ctx, audit.Entry{
		At:     now,
		Actor:  "cli",
		Role:   "cli",
		Action: "manifest.add",
		GameID: *game,
		Target: "manifest/" + hash,
		Params: map[string]any{"hash": hash, "file": filepath.Base(file), "inserted": inserted},
		Result: "ok",
	})
	if err := printJSON(stdout, map[string]any{"game_id": *game, "hash": hash, "inserted": inserted}); err != nil {
		fmt.Fprintf(stderr, "peekaboo manifest add: %v\n", err)
		return 1
	}
	return 0
}

type manifestCheckForm struct {
	ID      string `json:"id"`
	Version int    `json:"version"`
	Status  string `json:"status"`
}

type manifestCheckActivity struct {
	ID           string `json:"id"`
	RulesVersion string `json:"rules_version"`
	Status       string `json:"status"`
}

type manifestCheckResult struct {
	Status         string                  `json:"status"`
	GameID         string                  `json:"game_id"`
	GameRegistered bool                    `json:"game_registered"`
	ManifestHash   string                  `json:"manifest_hash"`
	Forms          []manifestCheckForm     `json:"forms"`
	Activities     []manifestCheckActivity `json:"activities"`
	Message        string                  `json:"message"`
}

func manifestCheckCmd(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	const usage = "usage: peekaboo manifest check --game GAME FILE [--json] [--config PATH] [--db PATH]"
	var game, configPath, dbOverride string
	var jsonOut bool
	var positional []string
	valueFlag := func(a string) (name, value string, ok bool) {
		for _, f := range []string{"--game", "-game", "--config", "-config", "--db", "-db"} {
			if a == f {
				return strings.TrimLeft(f, "-"), "", true
			}
			if strings.HasPrefix(a, f+"=") {
				return strings.TrimLeft(f, "-"), a[len(f)+1:], true
			}
		}
		return "", "", false
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--json" || a == "-json" {
			jsonOut = true
			continue
		}
		if name, value, ok := valueFlag(a); ok {
			if !strings.Contains(a, "=") {
				if i+1 >= len(args) {
					fmt.Fprintln(stderr, usage)
					return 2
				}
				if next := args[i+1]; next != "-" && strings.HasPrefix(next, "-") {
					fmt.Fprintln(stderr, usage)
					return 2
				}
				i++
				value = args[i]
			}
			switch name {
			case "game":
				game = value
			case "config":
				configPath = value
			case "db":
				dbOverride = value
			}
			continue
		}
		if a == "-" || !strings.HasPrefix(a, "-") {
			positional = append(positional, a)
			continue
		}
		fmt.Fprintln(stderr, usage)
		return 2
	}
	if game == "" || len(positional) != 1 || store.RequireGame(game) != nil {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	file := positional[0]

	result := manifestCheckResult{
		Status:     "error",
		GameID:     game,
		Forms:      []manifestCheckForm{},
		Activities: []manifestCheckActivity{},
	}
	fail := func(msg string) int {
		result.Status = "error"
		result.Message = msg
		if jsonOut {
			if err := printJSON(stdout, result); err != nil {
				fmt.Fprintf(stderr, "peekaboo manifest check: %v\n", err)
			}
		} else {
			fmt.Fprintf(stderr, "peekaboo manifest check: %s\n", msg)
		}
		return 1
	}

	raw, err := readManifestInput(file, stdin)
	if err != nil {
		return fail(fmt.Sprintf("read manifest: %v", err))
	}
	m, err := manifest.Parse(raw)
	if err != nil {
		return fail(fmt.Sprintf("invalid manifest: %v", err))
	}
	if m.GameID != game {
		return fail(fmt.Sprintf("manifest game_id %q does not match --game %q", m.GameID, game))
	}
	hash, err := manifest.Hash(raw)
	if err != nil {
		return fail(fmt.Sprintf("hash manifest: %v", err))
	}
	result.ManifestHash = hash

	type formExpectation struct {
		id      string
		version int
		hash    string
	}
	formExpectations := make([]formExpectation, 0, len(m.Feedback))
	for _, f := range m.Feedback {
		_, defHash, err := manifest.FeedbackDefinition(f)
		if err != nil {
			return fail(fmt.Sprintf("feedback form %q version %d: %v", f.ID, f.Version, err))
		}
		formExpectations = append(formExpectations, formExpectation{id: f.ID, version: f.Version, hash: defHash})
	}
	type activityExpectation struct {
		id           string
		rulesVersion string
		hash         string
	}
	activityExpectations := make([]activityExpectation, 0, len(m.Activities))
	for _, a := range m.Activities {
		defHash, err := manifest.ActivityDefinitionHash(a)
		if err != nil {
			return fail(fmt.Sprintf("activity %q: %v", a.ID, err))
		}
		activityExpectations = append(activityExpectations, activityExpectation{
			id: a.ID, rulesVersion: a.RulesVersion, hash: defHash,
		})
	}

	st, err := openReadOnlyStoreForCLI(configPath, dbOverride)
	if err != nil {
		return fail(fmt.Sprintf("open database: %v", err))
	}
	defer st.Close()

	registered := false
	if _, err := st.GetGame(ctx, game); err == nil {
		registered = true
	} else if !errors.Is(err, store.ErrNotFound) {
		return fail(fmt.Sprintf("read game: %v", err))
	}
	result.GameRegistered = registered

	type formKey struct {
		id      string
		version int
	}
	existingForms := map[formKey]string{}
	existingActivities := map[string]string{}
	if registered {
		rows, err := st.ListFeedbackForms(ctx, game)
		if err != nil {
			return fail(fmt.Sprintf("list feedback forms: %v", err))
		}
		for _, row := range rows {
			existingForms[formKey{id: row.FormID, version: row.Version}] = row.Hash
		}
		existingActivities, err = st.GetActivityRules(ctx, game)
		if err != nil {
			return fail(fmt.Sprintf("get activity rules: %v", err))
		}
	}

	hasConflict := false
	hasMissing := !registered
	var issues []string
	if !registered {
		issues = append(issues, fmt.Sprintf("game %q is not registered; run `peekaboo game add` first", game))
	}
	for _, f := range formExpectations {
		status := "missing"
		if registered {
			if got, ok := existingForms[formKey{id: f.id, version: f.version}]; ok {
				if got == f.hash {
					status = "ok"
				} else {
					status = "conflict"
				}
			}
		}
		result.Forms = append(result.Forms, manifestCheckForm{ID: f.id, Version: f.version, Status: status})
		switch status {
		case "conflict":
			hasConflict = true
			if registered {
				issues = append(issues, fmt.Sprintf("form %q version %d is registered with a different definition", f.id, f.version))
			}
		case "missing":
			hasMissing = true
			if registered {
				issues = append(issues, fmt.Sprintf("form %q version %d is missing", f.id, f.version))
			}
		}
	}
	for _, a := range activityExpectations {
		status := "missing"
		if registered {
			if got, ok := existingActivities[manifest.ActivityRulesKey(a.id, a.rulesVersion)]; ok {
				if got == a.hash {
					status = "ok"
				} else {
					status = "conflict"
				}
			}
		}
		result.Activities = append(result.Activities, manifestCheckActivity{
			ID: a.id, RulesVersion: a.rulesVersion, Status: status,
		})
		switch status {
		case "conflict":
			hasConflict = true
			if registered {
				issues = append(issues, fmt.Sprintf("activity %q rules_version %q is registered with a different definition", a.id, a.rulesVersion))
			}
		case "missing":
			hasMissing = true
			if registered {
				issues = append(issues, fmt.Sprintf("activity %q rules_version %q is missing", a.id, a.rulesVersion))
			}
		}
	}

	code := 0
	switch {
	case hasConflict:
		result.Status = "conflict"
		code = 4
		result.Message = strings.Join(issues, "; ")
	case hasMissing:
		result.Status = "missing"
		code = 3
		result.Message = strings.Join(issues, "; ")
	default:
		result.Status = "ready"
	}

	if jsonOut {
		if err := printJSON(stdout, result); err != nil {
			fmt.Fprintf(stderr, "peekaboo manifest check: %v\n", err)
			return 1
		}
		return code
	}
	if result.Status == "ready" {
		fmt.Fprintf(stdout, "ready: game %s manifest %s\n", game, hash)
	} else {
		fmt.Fprintf(stdout, "%s: %s\n", result.Status, result.Message)
	}
	return code
}

func listServersCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("list-servers", flag.ContinueOnError)
	fs.SetOutput(stderr)
	game := fs.String("game", "", "game id (all games if empty)")
	configPath := fs.String("config", "", "peekaboo.toml path")
	dbOverride := fs.String("db", "", "database path override")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	st, err := openStoreForCLI(*configPath, *dbOverride)
	if err != nil {
		fmt.Fprintf(stderr, "peekaboo list-servers: %v\n", err)
		return 1
	}
	defer st.Close()
	games := []string{*game}
	if *game == "" {
		gs, err := st.ListGames(ctx)
		if err != nil {
			fmt.Fprintf(stderr, "peekaboo list-servers: %v\n", err)
			return 1
		}
		games = games[:0]
		for _, g := range gs {
			games = append(games, g.GameID)
		}
	}
	out := []map[string]any{}
	for _, gid := range games {
		if err := store.RequireGame(gid); err != nil {
			fmt.Fprintf(stderr, "peekaboo list-servers: %v\n", err)
			return 1
		}
		servers, err := st.ListServers(ctx, gid)
		if err != nil {
			fmt.Fprintf(stderr, "peekaboo list-servers: %v\n", err)
			return 1
		}
		for _, srv := range servers {
			var seen any
			if srv.LastSeenAt != nil {
				seen = *srv.LastSeenAt
			}
			out = append(out, map[string]any{
				"game_id":      srv.GameID,
				"server_id":    srv.ServerID,
				"kind":         srv.Kind,
				"key_id":       srv.KeyID,
				"created_at":   srv.CreatedAt,
				"last_seen_at": seen,
				"drift":        srv.Drift != 0,
			})
		}
	}
	if err := printJSON(stdout, out); err != nil {
		fmt.Fprintf(stderr, "peekaboo list-servers: %v\n", err)
		return 1
	}
	return 0
}
