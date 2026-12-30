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
	"path/filepath"
	"strings"
	"time"

	"github.com/ammunoz/peekaboo/internal/audit"
	"github.com/ammunoz/peekaboo/internal/config"
	"github.com/ammunoz/peekaboo/internal/manifest"
	"github.com/ammunoz/peekaboo/internal/store"
)

func openStoreForCLI(configPath, dbOverride string) (*store.Store, error) {
	cfg := config.Default()
	if configPath != "" {
		loaded, err := config.Load(configPath)
		if err != nil {
			return nil, err
		}
		cfg = loaded
	}
	if dbOverride != "" {
		cfg.DB.Path = dbOverride
	}
	if strings.TrimSpace(cfg.DB.Path) == "" {
		return nil, errors.New("db path is required")
	}
	if dir := filepath.Dir(cfg.DB.Path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return nil, fmt.Errorf("create db dir: %w", err)
		}
	}
	return store.Open(cfg.DB.Path)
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

func serverCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] != "add" {
		fmt.Fprintln(stderr, "usage: peekaboo server add --game GAME --id ID --kind dedicated|client [--key-out PATH] [--config PATH] [--db PATH]")
		return 2
	}
	fs := flag.NewFlagSet("server add", flag.ContinueOnError)
	fs.SetOutput(stderr)
	game := fs.String("game", "", "game id")
	id := fs.String("id", "", "server id")
	kind := fs.String("kind", "", "dedicated or client")
	keyOut := fs.String("key-out", "", "write the key file to this path")
	configPath := fs.String("config", "", "peekaboo.toml path")
	dbOverride := fs.String("db", "", "database path override")
	if err := fs.Parse(args[1:]); err != nil {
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
	if strings.ContainsAny(*id, " \t\r\n") || len(*id) > 64 {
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
	keyIDRaw := make([]byte, 6)
	if _, err := rand.Read(keyIDRaw); err != nil {
		fmt.Fprintf(stderr, "peekaboo server add: %v\n", err)
		return 1
	}
	keyID := "k_" + hex.EncodeToString(keyIDRaw)
	secretRaw := make([]byte, 32)
	if _, err := rand.Read(secretRaw); err != nil {
		fmt.Fprintf(stderr, "peekaboo server add: %v\n", err)
		return 1
	}
	secret := base64.RawURLEncoding.EncodeToString(secretRaw)
	srv := &store.Server{
		GameID:    *game,
		ServerID:  *id,
		Kind:      *kind,
		KeyID:     keyID,
		KeySecret: secret,
		CreatedAt: time.Now().UnixMilli(),
	}
	if err := st.CreateServer(ctx, srv); err != nil {
		fmt.Fprintf(stderr, "peekaboo server add: %v\n", err)
		return 1
	}
	keyDoc := map[string]string{"key_id": keyID, "secret": secret}
	if *keyOut != "" {
		raw, err := json.MarshalIndent(keyDoc, "", "  ")
		if err != nil {
			fmt.Fprintf(stderr, "peekaboo server add: %v\n", err)
			return 1
		}
		raw = append(raw, '\n')
		if dir := filepath.Dir(*keyOut); dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				fmt.Fprintf(stderr, "peekaboo server add: %v\n", err)
				return 1
			}
		}
		if err := os.WriteFile(*keyOut, raw, 0o600); err != nil {
			fmt.Fprintf(stderr, "peekaboo server add: write key file: %v\n", err)
			return 1
		}
		if err := os.Chmod(*keyOut, 0o600); err != nil {
			fmt.Fprintf(stderr, "peekaboo server add: chmod key file: %v\n", err)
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
	if *keyOut != "" {
		result["key_file"] = *keyOut
	}
	if err := printJSON(stdout, result); err != nil {
		fmt.Fprintf(stderr, "peekaboo server add: %v\n", err)
		return 1
	}
	return 0
}

func manifestCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] != "add" {
		fmt.Fprintln(stderr, "usage: peekaboo manifest add --game GAME FILE [--config PATH] [--db PATH]")
		return 2
	}
	fs := flag.NewFlagSet("manifest add", flag.ContinueOnError)
	fs.SetOutput(stderr)
	game := fs.String("game", "", "game id")
	configPath := fs.String("config", "", "peekaboo.toml path")
	dbOverride := fs.String("db", "", "database path override")
	if err := fs.Parse(args[1:]); err != nil {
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
	raw, err := os.ReadFile(file)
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
