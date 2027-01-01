package config

import (
	"os"
	"strings"
	"testing"
)

func TestParseConfigAndDefaults(t *testing.T) {
	cfg, err := Parse([]byte(`
tailscale_host = "vps.example.ts.net:8443"
[listen]
admin = "127.0.0.1:9787"
[db]
path = "/tmp/peekaboo-test.db"
[games.minimal-game]
web_origins = ["https://game.example"]
`))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if cfg.Listen.Agent != "127.0.0.1:8788" || cfg.Listen.Ingest != "127.0.0.1:8789" {
		t.Fatalf("default listeners not applied: %+v", cfg.Listen)
	}
	if cfg.Retention.RawDays != 90 || cfg.Retention.FeedbackDays != 365 || cfg.Backup.KeepDaily != 14 {
		t.Fatalf("defaults not applied: %+v %+v", cfg.Retention, cfg.Backup)
	}
	if cfg.RolesFile != DefaultRolesFile {
		t.Fatalf("roles file = %q", cfg.RolesFile)
	}
}

func TestRetentionFeedbackDays(t *testing.T) {
	// Default.
	cfg, err := Parse([]byte(`dev = true`))
	if err != nil {
		t.Fatalf("Parse default: %v", err)
	}
	if cfg.Retention.FeedbackDays != 365 {
		t.Fatalf("default feedback_days = %d, want 365", cfg.Retention.FeedbackDays)
	}
	// An explicit 0 becomes the default, like raw_days.
	cfg, err = Parse([]byte(`
dev = true
[retention]
feedback_days = 0
`))
	if err != nil {
		t.Fatalf("Parse explicit 0: %v", err)
	}
	if cfg.Retention.FeedbackDays != 365 {
		t.Fatalf("feedback_days 0 = %d, want 365", cfg.Retention.FeedbackDays)
	}
	// Override.
	cfg, err = Parse([]byte(`
dev = true
[retention]
feedback_days = 30
`))
	if err != nil {
		t.Fatalf("Parse override: %v", err)
	}
	if cfg.Retention.FeedbackDays != 30 {
		t.Fatalf("feedback_days = %d, want 30", cfg.Retention.FeedbackDays)
	}
	// Negative is rejected.
	if _, err := Parse([]byte(`
dev = true
[retention]
feedback_days = -1
`)); err == nil || !strings.Contains(err.Error(), "feedback_days") {
		t.Fatalf("feedback_days -1: got %v, want validation error", err)
	}
}

func TestRetentionInstallInactiveDays(t *testing.T) {
	cfg, err := Parse([]byte(`dev = true`))
	if err != nil {
		t.Fatalf("Parse default: %v", err)
	}
	if cfg.Retention.InstallDays != 0 {
		t.Fatalf("default install_inactive_days = %d, want 0", cfg.Retention.InstallDays)
	}
	cfg, err = Parse([]byte(`
dev = true
[retention]
install_inactive_days = 45
`))
	if err != nil {
		t.Fatalf("Parse override: %v", err)
	}
	if cfg.Retention.InstallDays != 45 {
		t.Fatalf("install_inactive_days = %d, want 45", cfg.Retention.InstallDays)
	}
	if _, err := Parse([]byte(`
dev = true
[retention]
install_inactive_days = -1
`)); err == nil || !strings.Contains(err.Error(), "install_inactive_days") {
		t.Fatalf("install_inactive_days -1: got %v, want validation error", err)
	}
}

func TestConfigContainerizedGame(t *testing.T) {
	cfg, err := Parse([]byte(`
dev = true
[games.my-game]
containerized = true
[games.other-game]
web_origins = ["https://game.example"]
`))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if !cfg.Games["my-game"].Containerized {
		t.Fatal("containerized = true was not parsed")
	}
	if cfg.Games["other-game"].Containerized {
		t.Fatal("absent containerized should default to false")
	}
}

func TestConfigValidationRejectsBadGameID(t *testing.T) {
	_, err := Parse([]byte(`
dev = true
[games.Bad_ID]
web_origins = []
`))
	if err == nil || !strings.Contains(err.Error(), "invalid game id") {
		t.Fatalf("got %v, want invalid game id error", err)
	}
}

func TestConfigRequiresTailscaleHostOutsideDev(t *testing.T) {
	if _, err := Parse([]byte(`dev = false`)); err == nil {
		t.Fatal("expected error without tailscale_host")
	}
}

func TestConfigTailscaleProtocol(t *testing.T) {
	cfg, err := Parse([]byte(`
tailscale_host = "vps.example.ts.net:8443"
`))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.TailscaleProtocol != TailscaleProtocolHTTPS {
		t.Fatalf("default protocol = %q, want %q", cfg.TailscaleProtocol, TailscaleProtocolHTTPS)
	}

	cfg, err = Parse([]byte(`
tailscale_host = "vps.headscale.example:8443"
tailscale_protocol = "http"
`))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.TailscaleProtocol != TailscaleProtocolHTTP {
		t.Fatalf("protocol = %q, want %q", cfg.TailscaleProtocol, TailscaleProtocolHTTP)
	}

	for _, value := range []string{"ftp", "HTTPS", ""} {
		if _, err := Parse([]byte(`
tailscale_host = "vps.example.ts.net:8443"
tailscale_protocol = "` + value + `"
`)); err == nil || !strings.Contains(err.Error(), "tailscale_protocol") {
			t.Fatalf("tailscale_protocol %q: got %v, want validation error", value, err)
		}
	}
}

func TestConfigDevTableGrants(t *testing.T) {
	cfg, err := Parse([]byte(`
[dev]
grants = ["alice:owner", "bob:viewer@minimal-game"]
`))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if !cfg.Dev {
		t.Fatal("dev table should enable dev mode")
	}
	if len(cfg.DevCfg.Grants) != 2 {
		t.Fatalf("dev grants = %v", cfg.DevCfg.Grants)
	}
	gs, err := ParseDevGrants(cfg.DevCfg.Grants)
	if err != nil {
		t.Fatal(err)
	}
	if gs.EffectiveRole("bob", "minimal-game") != RoleViewer {
		t.Fatalf("bob role = %q", gs.EffectiveRole("bob", "minimal-game"))
	}
}

func TestScriptDevConfigLoads(t *testing.T) {
	cfg, err := Load("../../scripts/dev.toml")
	if err != nil {
		t.Fatalf("load scripts/dev.toml: %v", err)
	}
	if !cfg.Dev || cfg.Listen.Admin != "127.0.0.1:8787" || cfg.DB.Path != "/tmp/peekaboo-dev/peekaboo-dev.db" {
		t.Fatalf("dev config = %+v", cfg)
	}
}

func TestRolesParsingAndEffectiveRole(t *testing.T) {
	grants, err := ParseRoles([]byte(`
[[grant]]
login = "alice@example.com"
game = "*"
role = "owner"

[[grant]]
login = "bob@example.com"
game = "minimal-game"
role = "viewer"

[[grant]]
login = "bob@example.com"
game = "minimal-game"
role = "operator"

[[grant]]
login = "carol@example.com"
game = "minimal-game"
role = "moderator"
`))
	if err != nil {
		t.Fatalf("ParseRoles: %v", err)
	}
	if got := grants.EffectiveRole("alice@example.com", "anything"); got != RoleOwner {
		t.Fatalf("owner effective role = %q", got)
	}
	if got := grants.EffectiveRole("bob@example.com", "minimal-game"); got != RoleOperator {
		t.Fatalf("bob effective role = %q, want operator (highest)", got)
	}
	if got := grants.EffectiveRole("bob@example.com", "other-game"); got != "" {
		t.Fatalf("bob other game = %q, want none", got)
	}
	if got := grants.EffectiveRole("carol@example.com", "minimal-game"); got != RoleModerator {
		t.Fatalf("carol role = %q", got)
	}
	if grants.CanRead("unknown", "minimal-game") {
		t.Fatal("default deny failed")
	}
}

func TestRolesWildcardOnlyOwner(t *testing.T) {
	_, err := ParseRoles([]byte(`
[[grant]]
login = "bob"
game = "*"
role = "operator"
`))
	if err == nil || !strings.Contains(err.Error(), "only allowed with role owner") {
		t.Fatalf("got %v", err)
	}
}

func TestParseDevGrants(t *testing.T) {
	gs, err := ParseDevGrants([]string{"alice@example.com:owner", "bob:moderator@minimal-game"})
	if err != nil {
		t.Fatalf("ParseDevGrants: %v", err)
	}
	if got := gs.EffectiveRole("alice@example.com", "x"); got != RoleOwner {
		t.Fatalf("alice role = %q", got)
	}
	if got := gs.EffectiveRole("bob", "minimal-game"); got != RoleModerator {
		t.Fatalf("bob role = %q", got)
	}
	if _, err := ParseDevGrants([]string{"bob:viewer"}); err == nil {
		t.Fatal("expected error for wildcard non-owner")
	}
}

func TestConfigAlertsWebhookValidation(t *testing.T) {
	const secret = "https://hooks.example.com/secret-token?key=TOPSECRET"

	// Neither set: disabled.
	cfg, err := Parse([]byte(`dev = true`))
	if err != nil {
		t.Fatalf("Parse without alerts: %v", err)
	}
	if got, err := cfg.Alerts.ResolveWebhookURL(); err != nil || got != "" {
		t.Fatalf("empty alerts = %q, %v; want disabled", got, err)
	}

	// https URL outside dev is accepted.
	cfg, err = Parse([]byte(`
tailscale_host = "vps.example.ts.net:8443"
[alerts]
webhook_url = "` + secret + `"
`))
	if err != nil {
		t.Fatalf("Parse https webhook: %v", err)
	}
	if got, err := cfg.Alerts.ResolveWebhookURL(); err != nil || got != secret {
		t.Fatalf("resolved webhook = %q, %v", got, err)
	}

	// http URL outside dev is rejected, without echoing the URL.
	_, err = Parse([]byte(`
tailscale_host = "vps.example.ts.net:8443"
[alerts]
webhook_url = "http://hooks.example.com/secret-token"
`))
	if err == nil || !strings.Contains(err.Error(), "https") {
		t.Fatalf("http outside dev = %v, want https error", err)
	}
	if strings.Contains(err.Error(), "secret-token") {
		t.Fatalf("config error leaked webhook URL: %v", err)
	}

	// Both http and https are accepted in dev.
	for _, u := range []string{"http://127.0.0.1:9000/hook", "https://hooks.example.com/hook"} {
		if _, err := Parse([]byte("dev = true\n[alerts]\nwebhook_url = \"" + u + "\"\n")); err != nil {
			t.Fatalf("dev webhook %q: %v", u, err)
		}
	}
	// Other schemes are rejected even in dev.
	if _, err := Parse([]byte("dev = true\n[alerts]\nwebhook_url = \"ftp://example.com/hook\"\n")); err == nil {
		t.Fatal("ftp webhook in dev should fail")
	}
	// Missing host is rejected.
	if _, err := Parse([]byte("dev = true\n[alerts]\nwebhook_url = \"https://\"\n")); err == nil {
		t.Fatal("webhook without host should fail")
	}

	// Both fields set is an error, even in dev.
	_, err = Parse([]byte(`
dev = true
[alerts]
webhook_url = "https://hooks.example.com/a"
webhook_url_file = "/tmp/hook-url"
`))
	if err == nil || !strings.Contains(err.Error(), "only one") {
		t.Fatalf("both set = %v, want only-one error", err)
	}

	// File contents are trimmed, and the file URL is validated.
	dir := t.TempDir()
	goodFile := dir + "/hook-url"
	if err := os.WriteFile(goodFile, []byte("  \n"+secret+"\t\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err = Parse([]byte(`
dev = true
[alerts]
webhook_url_file = "` + goodFile + `"
`))
	if err != nil {
		t.Fatalf("Parse webhook_url_file: %v", err)
	}
	if got, err := cfg.Alerts.ResolveWebhookURL(); err != nil || got != secret {
		t.Fatalf("resolved file webhook = %q, %v", got, err)
	}

	// Missing file.
	if _, err := Parse([]byte("dev = true\n[alerts]\nwebhook_url_file = \"" + dir + "/missing\"\n")); err == nil {
		t.Fatal("missing webhook_url_file should fail")
	}
	// Empty file and whitespace-only file.
	for name, body := range map[string]string{"empty": "", "spaces": " \n\t\r\n"} {
		path := dir + "/" + name
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Parse([]byte("dev = true\n[alerts]\nwebhook_url_file = \"" + path + "\"\n")); err == nil || !strings.Contains(err.Error(), "empty") {
			t.Fatalf("%s webhook_url_file = %v, want empty error", name, err)
		}
	}
	// http URL from a file outside dev is rejected.
	httpFile := dir + "/http-url"
	if err := os.WriteFile(httpFile, []byte("http://hooks.example.com/hook\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = Parse([]byte(`
tailscale_host = "vps.example.ts.net:8443"
[alerts]
webhook_url_file = "` + httpFile + `"
`))
	if err == nil || !strings.Contains(err.Error(), "https") {
		t.Fatalf("http file outside dev = %v, want https error", err)
	}
	if strings.Contains(err.Error(), "hooks.example.com") {
		t.Fatalf("config error leaked webhook URL from file: %v", err)
	}

	// [alerts] is accepted; unknown keys inside it and at the top level are rejected.
	if _, err := Parse([]byte(`
dev = true
[alerts]
webhook_url = "https://hooks.example.com/hook"
unknown_option = true
`)); err == nil || !strings.Contains(err.Error(), "unknown key") {
		t.Fatalf("unknown alerts key = %v, want unknown key error", err)
	}
	if _, err := Parse([]byte("dev = true\nno_such_setting = 1\n")); err == nil || !strings.Contains(err.Error(), "unknown key") {
		t.Fatalf("unknown top-level key = %v, want unknown key error", err)
	}
}
