package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"

	"github.com/ammunoz/peekaboo/internal/store"
)

type releaseInfoForm struct {
	ID      string `json:"id"`
	Version int    `json:"version"`
}

type releaseInfoOutput struct {
	ServiceVersion string            `json:"service_version"`
	Forms          []releaseInfoForm `json:"forms"`
}

const releaseInfoUsage = "usage: peekaboo release-info --game GAME [--json] [--config PATH] [--db PATH]"

func releaseInfoCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("release-info", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprintln(stderr, releaseInfoUsage) }
	game := fs.String("game", "", "game id")
	_ = fs.Bool("json", false, "print JSON (the default and only format)")
	configPath := fs.String("config", "", "peekaboo.toml path")
	dbOverride := fs.String("db", "", "database path override")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *game == "" || fs.NArg() != 0 || store.RequireGame(*game) != nil {
		fmt.Fprintln(stderr, releaseInfoUsage)
		return 2
	}
	st, err := openReadOnlyStoreForCLI(*configPath, *dbOverride)
	if err != nil {
		fmt.Fprintf(stderr, "peekaboo release-info: %v\n", err)
		return 1
	}
	defer st.Close()
	rows, err := st.ListFeedbackForms(ctx, *game)
	if err != nil {
		fmt.Fprintf(stderr, "peekaboo release-info: %v\n", err)
		return 1
	}
	out := releaseInfoOutput{
		ServiceVersion: version,
		Forms:          make([]releaseInfoForm, 0, len(rows)),
	}
	for _, row := range rows {
		out.Forms = append(out.Forms, releaseInfoForm{ID: row.FormID, Version: row.Version})
	}
	enc := json.NewEncoder(stdout)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(out); err != nil {
		fmt.Fprintf(stderr, "peekaboo release-info: %v\n", err)
		return 1
	}
	return 0
}
