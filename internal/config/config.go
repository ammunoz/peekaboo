// Package config loads Peekaboo's TOML configuration and role grants.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"regexp"
	"strings"

	"github.com/BurntSushi/toml"
)

// DefaultRolesFile is where production roles are read from unless overridden.
const DefaultRolesFile = "/etc/peekaboo/roles.toml"

var gameIDPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{1,31}$`)

// Tailscale Serve transports for the dashboard.
const (
	TailscaleProtocolHTTPS = "https"
	TailscaleProtocolHTTP  = "http"
)

// ValidGameID reports whether id is a valid game_id.
func ValidGameID(id string) bool {
	return gameIDPattern.MatchString(id)
}

// Config is peekaboo.toml.
type Config struct {
	Dev               bool            `toml:"dev"`
	TailscaleHost     string          `toml:"tailscale_host"`
	TailscaleProtocol string          `toml:"tailscale_protocol"`
	RolesFile         string          `toml:"roles_file"`
	Listen            Listen          `toml:"listen"`
	DB                DB              `toml:"db"`
	Retention         Retention       `toml:"retention"`
	Backup            Backup          `toml:"backup"`
	Alerts            Alerts          `toml:"alerts"`
	Games             map[string]Game `toml:"games"`
	DevCfg            DevConfig       `toml:"dev_grants"`
}

// Listen holds the three loopback listener addresses.
type Listen struct {
	Admin  string `toml:"admin"`
	Agent  string `toml:"agent"`
	Ingest string `toml:"ingest"`
}

// DB holds database settings.
type DB struct {
	Path string `toml:"path"`
}

// Retention holds retention settings.
type Retention struct {
	RawDays      int `toml:"raw_days"`
	FeedbackDays int `toml:"feedback_days"`
	// InstallDays removes installs with no diagnostics activity for this many
	// days; 0 keeps them until "Forget this device".
	InstallDays int `toml:"install_inactive_days"`
}

// Backup holds backup settings.
type Backup struct {
	Dir       string `toml:"dir"`
	KeepDaily int    `toml:"keep_daily"`
}

// Alerts holds alert notification settings. Either WebhookURL or
// WebhookURLFile may be set; setting both is an error. An empty value disables
// the alert webhook.
type Alerts struct {
	WebhookURL     string `toml:"webhook_url"`
	WebhookURLFile string `toml:"webhook_url_file"`
}

// ResolveWebhookURL returns the effective webhook URL. When webhook_url_file
// is configured, the file is read and its contents trimmed. The error never
// includes the URL value.
func (a Alerts) ResolveWebhookURL() (string, error) {
	raw := strings.TrimSpace(a.WebhookURL)
	file := strings.TrimSpace(a.WebhookURLFile)
	if raw != "" && file != "" {
		return "", errors.New("config: alerts: set only one of webhook_url or webhook_url_file")
	}
	if raw != "" {
		return raw, nil
	}
	if file == "" {
		return "", nil
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return "", fmt.Errorf("config: alerts.webhook_url_file: %w", err)
	}
	resolved := strings.TrimSpace(string(data))
	if resolved == "" {
		return "", errors.New("config: alerts.webhook_url_file: file is empty")
	}
	return resolved, nil
}

// Game holds per-game settings.
type Game struct {
	WebOrigins []string `toml:"web_origins"`
	// Containerized marks games whose servers run in another PID namespace, so
	// the reported PID cannot be checked through /proc.
	Containerized bool `toml:"containerized"`
}

// DevConfig holds development-only settings.
type DevConfig struct {
	// Grants are dev auth entries: "login:role" (owner on "*") or
	// "login:role@game" (role on one game).
	Grants []string `toml:"grants"`
}

// Default returns the production defaults.
func Default() Config {
	return Config{
		Listen: Listen{
			Admin:  "127.0.0.1:8787",
			Agent:  "127.0.0.1:8788",
			Ingest: "127.0.0.1:8789",
		},
		TailscaleProtocol: TailscaleProtocolHTTPS,
		RolesFile:         DefaultRolesFile,
		DB:                DB{Path: "/var/lib/peekaboo/peekaboo.db"},
		Retention:         Retention{RawDays: 90, FeedbackDays: 365},
		Backup: Backup{
			Dir:       "/var/backups/peekaboo",
			KeepDaily: 14,
		},
		Games: map[string]Game{},
	}
}

// Load reads path over the defaults and validates the result.
func Load(path string) (Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("config: read %s: %w", path, err)
	}
	return Parse(data)
}

// Parse decodes TOML data over the defaults and validates it.
//
// TOML cannot hold both the scalar `dev = true` and a `[dev]` table in one
// document, so both forms are accepted: `dev = true` (optionally with grants
// set via the `[dev]` table form only), or a `[dev]` table with `grants = [...]` (and optional
// `enabled = false`). A `[dev]` table implies dev mode unless enabled is false.
func Parse(data []byte) (Config, error) {
	raw := map[string]any{}
	if _, err := toml.Decode(string(data), &raw); err != nil {
		return Config{}, fmt.Errorf("config: decode: %w", err)
	}
	if dv, ok := raw["dev"]; ok {
		if m, ok := dv.(map[string]any); ok {
			enabled := true
			if e, ok := m["enabled"].(bool); ok {
				enabled = e
			}
			var grants []string
			switch g := m["grants"].(type) {
			case []any:
				for _, item := range g {
					if str, ok := item.(string); ok {
						grants = append(grants, str)
					} else {
						return Config{}, fmt.Errorf("config: dev.grants must be strings")
					}
				}
			case []string:
				grants = append(grants, g...)
			case nil:
			default:
				return Config{}, fmt.Errorf("config: dev.grants must be an array of strings")
			}
			raw["dev"] = enabled
			raw["dev_grants"] = map[string]any{"grants": grants}
		}
	}
	var buf bytes.Buffer
	if err := toml.NewEncoder(&buf).Encode(raw); err != nil {
		return Config{}, fmt.Errorf("config: decode: %w", err)
	}
	cfg := Default()
	md, err := toml.Decode(buf.String(), &cfg)
	if err != nil {
		return Config{}, fmt.Errorf("config: decode: %w", err)
	}
	if undecoded := md.Undecoded(); len(undecoded) > 0 {
		return Config{}, fmt.Errorf("config: unknown key %q", undecoded[0].String())
	}
	cfg.applyDefaults()
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func (c *Config) applyDefaults() {
	if c.Listen.Admin == "" {
		c.Listen.Admin = "127.0.0.1:8787"
	}
	if c.Listen.Agent == "" {
		c.Listen.Agent = "127.0.0.1:8788"
	}
	if c.Listen.Ingest == "" {
		c.Listen.Ingest = "127.0.0.1:8789"
	}
	if c.RolesFile == "" {
		c.RolesFile = DefaultRolesFile
	}
	if c.DB.Path == "" {
		c.DB.Path = "/var/lib/peekaboo/peekaboo.db"
	}
	if c.Retention.RawDays == 0 {
		c.Retention.RawDays = 90
	}
	if c.Retention.FeedbackDays == 0 {
		c.Retention.FeedbackDays = 365
	}
	if c.Backup.KeepDaily == 0 {
		c.Backup.KeepDaily = 14
	}
	if c.Games == nil {
		c.Games = map[string]Game{}
	}
}

// Validate checks the configuration values.
func (c *Config) Validate() error {
	if c.Retention.RawDays < 1 {
		return fmt.Errorf("config: retention.raw_days must be at least 1")
	}
	if c.Retention.FeedbackDays < 1 {
		return fmt.Errorf("config: retention.feedback_days must be at least 1")
	}
	if c.Retention.InstallDays < 0 {
		return fmt.Errorf("config: retention.install_inactive_days must not be negative")
	}
	if c.Backup.KeepDaily < 1 {
		return fmt.Errorf("config: backup.keep_daily must be at least 1")
	}
	for _, addr := range []struct{ name, value string }{
		{"listen.admin", c.Listen.Admin},
		{"listen.agent", c.Listen.Agent},
		{"listen.ingest", c.Listen.Ingest},
	} {
		if err := validateListenAddr(addr.value); err != nil {
			return fmt.Errorf("config: %s: %w", addr.name, err)
		}
	}
	if !c.Dev && strings.TrimSpace(c.TailscaleHost) == "" {
		return errors.New("config: tailscale_host is required unless dev = true")
	}
	if c.TailscaleHost != "" {
		if err := validateHost(c.TailscaleHost); err != nil {
			return fmt.Errorf("config: tailscale_host: %w", err)
		}
	}
	if c.TailscaleProtocol != TailscaleProtocolHTTPS && c.TailscaleProtocol != TailscaleProtocolHTTP {
		return fmt.Errorf("config: tailscale_protocol: must be %q or %q", TailscaleProtocolHTTPS, TailscaleProtocolHTTP)
	}
	if webhookURL, err := c.Alerts.ResolveWebhookURL(); err != nil {
		return err
	} else if webhookURL != "" {
		if err := validateWebhookURL(webhookURL, c.Dev); err != nil {
			return err
		}
	}
	for id, g := range c.Games {
		if !ValidGameID(id) {
			return fmt.Errorf("config: games.%s: invalid game id", id)
		}
		for _, origin := range g.WebOrigins {
			if err := validateOrigin(origin); err != nil {
				return fmt.Errorf("config: games.%s.web_origins: %w", id, err)
			}
		}
	}
	return nil
}

func validateListenAddr(addr string) error {
	if strings.TrimSpace(addr) == "" {
		return errors.New("address is required")
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("invalid address %q: %w", addr, err)
	}
	if port == "" {
		return fmt.Errorf("invalid address %q: missing port", addr)
	}
	if host == "" {
		return fmt.Errorf("invalid address %q: host is required", addr)
	}
	if !isLoopbackHost(host) {
		return fmt.Errorf("invalid address %q: host must be a loopback address", addr)
	}
	return nil
}

func isLoopbackHost(h string) bool {
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

func validateHost(h string) error {
	if strings.Contains(h, "://") {
		return errors.New("must be host[:port] without a scheme")
	}
	if strings.ContainsAny(h, "/ \t\r\n") {
		return fmt.Errorf("invalid host %q", h)
	}
	if _, _, err := net.SplitHostPort(h); err != nil {
		// No port: SplitHostPort reports "missing port"; a bare host is valid.
		if strings.Contains(err.Error(), "missing port") {
			if strings.TrimSpace(h) == "" {
				return errors.New("host is required")
			}
			return nil
		}
		// IPv6 literal without brackets/port is also acceptable as a bare host.
		if ip := net.ParseIP(strings.Trim(h, "[]")); ip != nil {
			return nil
		}
		return fmt.Errorf("invalid host %q", h)
	}
	return nil
}

func validateWebhookURL(raw string, dev bool) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return errors.New("config: alerts: webhook URL must be an absolute https URL")
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !dev {
			return errors.New("config: alerts: webhook URL must use https unless dev = true")
		}
	default:
		if dev {
			return errors.New("config: alerts: webhook URL must use http or https")
		}
		return errors.New("config: alerts: webhook URL must use https unless dev = true")
	}
	return nil
}

func validateOrigin(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return fmt.Errorf("invalid origin %q", raw)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("origin %q must use http or https", raw)
	}
	if u.Path != "" && u.Path != "/" {
		return fmt.Errorf("origin %q must not have a path", raw)
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("origin %q must not have a query or fragment", raw)
	}
	return nil
}

// IsLoopbackAddr reports whether the host part of host:port is loopback.
func IsLoopbackAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	return IsLoopbackHost(host)
}

// IsLoopbackHost reports whether host (no port, brackets allowed) is loopback.
func IsLoopbackHost(host string) bool {
	h := strings.TrimSpace(strings.ToLower(host))
	if h == "localhost" {
		return true
	}
	h = strings.TrimPrefix(strings.TrimSuffix(h, "]"), "[")
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}
