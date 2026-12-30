package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestServeDevLoginRequiresDevMode(t *testing.T) {
	cfg := filepath.Join(t.TempDir(), "peekaboo.toml")
	if err := os.WriteFile(cfg, []byte("tailscale_host = \"vps.example.ts.net\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	code := serveCmd(context.Background(), []string{"--config", cfg, "--dev-login", "dev"}, &stderr)
	if code != 1 {
		t.Fatalf("serve --dev-login without --dev exit = %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "--dev-login") {
		t.Fatalf("stderr = %q, want mention of --dev-login", stderr.String())
	}
}
