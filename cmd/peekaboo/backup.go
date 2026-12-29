package main

import (
	"context"
	"flag"
	"fmt"
	"io"

	"github.com/ammunoz/peekaboo/internal/backup"
	"github.com/ammunoz/peekaboo/internal/config"
)

func loadCLIConfig(configPath string) (config.Config, error) {
	cfg := config.Default()
	if configPath != "" {
		loaded, err := config.Load(configPath)
		if err != nil {
			return config.Config{}, err
		}
		cfg = loaded
	}
	return cfg, nil
}

// backupCmd handles `peekaboo backup [verify]`.
func backupCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "verify" {
		return backupVerifyCmd(ctx, args[1:], stdout, stderr)
	}
	fs := flag.NewFlagSet("backup", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", "peekaboo.toml path")
	outDir := fs.String("out", "", "backup directory override")
	dbOverride := fs.String("db", "", "database path override")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cfg, err := loadCLIConfig(*configPath)
	if err != nil {
		fmt.Fprintf(stderr, "peekaboo backup: %v\n", err)
		return 1
	}
	if *dbOverride != "" {
		cfg.DB.Path = *dbOverride
	}
	dir := cfg.Backup.Dir
	if *outDir != "" {
		dir = *outDir
	}
	path, err := backup.CreateBackup(ctx, backup.Config{
		DBPath:    cfg.DB.Path,
		Dir:       dir,
		KeepDaily: cfg.Backup.KeepDaily,
	})
	if err != nil {
		fmt.Fprintf(stderr, "peekaboo backup: %v\n", err)
		return 1
	}
	fmt.Fprintln(stdout, path)
	return 0
}

func backupVerifyCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("backup verify", flag.ContinueOnError)
	fs.SetOutput(stderr)
	file := fs.String("file", "", "backup archive to verify")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *file == "" {
		fmt.Fprintln(stderr, "peekaboo backup verify: --file is required")
		return 1
	}
	res, err := backup.VerifyBackup(ctx, *file)
	if err != nil {
		fmt.Fprintf(stderr, "peekaboo backup verify: %v\n", err)
		return 1
	}
	if err := printJSON(stdout, res); err != nil {
		fmt.Fprintf(stderr, "peekaboo backup verify: %v\n", err)
		return 1
	}
	return 0
}

// restoreCmd handles `peekaboo restore`.
func restoreCmd(ctx context.Context, args []string, stdout, stderr io.Writer, stdin io.Reader) int {
	fs := flag.NewFlagSet("restore", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", "peekaboo.toml path")
	file := fs.String("file", "", "backup archive to restore")
	yes := fs.Bool("yes", false, "confirm restore without prompting")
	force := fs.Bool("force", false, "restore even when the service lock is held (service must be stopped)")
	dbOverride := fs.String("db", "", "database path override")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *file == "" {
		fmt.Fprintln(stderr, "peekaboo restore: --file is required")
		return 1
	}
	cfg, err := loadCLIConfig(*configPath)
	if err != nil {
		fmt.Fprintf(stderr, "peekaboo restore: %v\n", err)
		return 1
	}
	if *dbOverride != "" {
		cfg.DB.Path = *dbOverride
	}
	if !*yes {
		fmt.Fprintf(stderr, "peekaboo restore: this replaces %s with %s; pass --yes to confirm\n", cfg.DB.Path, *file)
		return 1
	}
	res, err := backup.RestoreBackup(ctx, backup.RestoreConfig{
		DBPath: cfg.DB.Path,
		File:   *file,
		Force:  *force,
	})
	if err != nil {
		fmt.Fprintf(stderr, "peekaboo restore: %v\n", err)
		return 1
	}
	if err := printJSON(stdout, res); err != nil {
		fmt.Fprintf(stderr, "peekaboo restore: %v\n", err)
		return 1
	}
	return 0
}
