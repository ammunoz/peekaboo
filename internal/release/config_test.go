package release

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ammunoz/peekaboo/internal/ops"
)

const baseConfig = `game_id = "my-game"
server_id = "prod-1"
root = "/var/lib/peekaboo-releases/my-game.prod-1"
lock_file = "/var/lib/peekaboo-releases/my-game.prod-1/lock"
hold_file = "/var/lib/peekaboo-releases/my-game.prod-1/hold"
keep = 3
web = true

[limits]
archive_bytes = 536870912
file_bytes = 268435456
files = 256

[game]
status_file = "/run/my-game/status.json"
status_max_age = "10s"
drain_file = "/run/my-game/drain"
drain_timeout = "5s"
stop_file = "/run/my-game/stop"
stop_timeout = "5s"

[compose]
project = "game-host"
directory = "/opt/game-host"
files = ["docker-compose.yml"]
env_file = ".env"
service = "game"
health_timeout = "60s"
`

func replaceOnce(t *testing.T, s, old, new string) string {
	t.Helper()
	if !strings.Contains(s, old) {
		t.Fatalf("base config missing %q", old)
	}
	return strings.Replace(s, old, new, 1)
}

func TestParseConfigValidAndDefaults(t *testing.T) {
	cfg, err := ParseConfig([]byte(baseConfig))
	if err != nil {
		t.Fatalf("ParseConfig(base) = %v", err)
	}
	if cfg.GameID != "my-game" || cfg.ServerID != "prod-1" {
		t.Fatalf("ids = %q/%q", cfg.GameID, cfg.ServerID)
	}
	if cfg.Keep != 3 || !cfg.Web {
		t.Fatalf("keep/web = %d/%v", cfg.Keep, cfg.Web)
	}
	if cfg.Limits != (Limits{ArchiveBytes: 536870912, FileBytes: 268435456, Files: 256}) {
		t.Fatalf("limits = %+v", cfg.Limits)
	}
	if cfg.Game.StatusMaxAge != 10*time.Second || cfg.Game.DrainTimeout != 5*time.Second || cfg.Game.StopTimeout != 5*time.Second {
		t.Fatalf("game durations = %+v", cfg.Game)
	}
	if cfg.Compose.HealthTimeout != 60*time.Second {
		t.Fatalf("health timeout = %v", cfg.Compose.HealthTimeout)
	}

	minimal := `game_id = "my-game"
server_id = "prod-1"
[game]
status_file = "/run/my-game/status.json"
[compose]
project = "game-host"
directory = "/opt/game-host"
service = "game"
`
	cfg, err = ParseConfig([]byte(minimal))
	if err != nil {
		t.Fatalf("ParseConfig(minimal) = %v", err)
	}
	if cfg.Root != "/var/lib/peekaboo-releases/my-game.prod-1" {
		t.Fatalf("default root = %q", cfg.Root)
	}
	if cfg.LockFile != cfg.Root+"/lock" || cfg.HoldFile != cfg.Root+"/hold" {
		t.Fatalf("default lock/hold = %q/%q", cfg.LockFile, cfg.HoldFile)
	}
	if cfg.StoppedFile != cfg.Root+"/stopped" {
		t.Fatalf("default stopped = %q", cfg.StoppedFile)
	}
	if cfg.Keep != defaultKeep || !cfg.Web {
		t.Fatalf("default keep/web = %d/%v", cfg.Keep, cfg.Web)
	}
	if cfg.Limits.ArchiveBytes != defaultArchiveBytes || cfg.Limits.FileBytes != defaultFileBytes || cfg.Limits.Files != defaultFiles {
		t.Fatalf("default limits = %+v", cfg.Limits)
	}
	if len(cfg.Compose.Files) != 1 || cfg.Compose.Files[0] != "docker-compose.yml" || cfg.Compose.EnvFile != ".env" {
		t.Fatalf("default compose paths = %+v", cfg.Compose)
	}
	if cfg.Game.StatusMaxAge != defaultStatusMaxAge || cfg.Game.DrainTimeout != defaultDrainTimeout ||
		cfg.Game.StopTimeout != defaultStopTimeout || cfg.Compose.HealthTimeout != defaultHealthTimeout {
		t.Fatalf("default durations = %+v %+v", cfg.Game, cfg.Compose)
	}

	probe := replaceOnce(t, baseConfig, `status_file = "/run/my-game/status.json"`, `probe = ["/usr/local/libexec/my-probe", "--quiet"]`)
	cfg, err = ParseConfig([]byte(probe))
	if err != nil {
		t.Fatalf("ParseConfig(probe) = %v", err)
	}
	if len(cfg.Game.Probe) != 2 || cfg.Game.StatusFile != "" {
		t.Fatalf("probe config = %+v", cfg.Game)
	}

	noOptionals := `game_id = "my-game"
server_id = "prod-1"
web = false
[game]
probe = ["/usr/local/libexec/my-probe"]
[compose]
project = "a0-b_c"
directory = "/opt/game-host"
service = "game_1"
files = ["docker-compose.yml", "deploy/compose.yml", "/etc/game/compose.yml"]
env_file = "/etc/game/.env"
health = ["/usr/local/libexec/my-health"]
`
	cfg, err = ParseConfig([]byte(noOptionals))
	if err != nil {
		t.Fatalf("ParseConfig(noOptionals) = %v", err)
	}
	if cfg.Web {
		t.Fatal("web should be false")
	}
	if len(cfg.Compose.Files) != 3 || len(cfg.Compose.Health) != 1 {
		t.Fatalf("compose = %+v", cfg.Compose)
	}
}

func TestParseConfigRejects(t *testing.T) {
	tests := []struct {
		name string
		toml string
	}{
		{"unknown top key", baseConfig + "extra = 1\n"},
		{"unknown nested key", replaceOnce(t, baseConfig, "keep = 3", "keep = 3\nextra = true")},
		{"unknown limits key", replaceOnce(t, baseConfig, "files = 256", "files = 256\nother = 1")},
		{"unknown game key", replaceOnce(t, baseConfig, "drain_timeout = \"5s\"", "drain_timeout = \"5s\"\nother = 1")},
		{"unknown compose key", replaceOnce(t, baseConfig, "health_timeout = \"60s\"", "health_timeout = \"60s\"\nother = 1")},
		{"missing game_id", replaceOnce(t, baseConfig, "game_id = \"my-game\"\n", "")},
		{"missing server_id", replaceOnce(t, baseConfig, "server_id = \"prod-1\"\n", "")},
		{"bad game_id uppercase", replaceOnce(t, baseConfig, `game_id = "my-game"`, `game_id = "My-game"`)},
		{"bad game_id dot", replaceOnce(t, baseConfig, `game_id = "my-game"`, `game_id = "my.game"`)},
		{"bad server_id slash", replaceOnce(t, baseConfig, `server_id = "prod-1"`, `server_id = "prod/1"`)},
		{"bad server_id empty", replaceOnce(t, baseConfig, `server_id = "prod-1"`, `server_id = ""`)},
		{"root relative", replaceOnce(t, baseConfig, `root = "/var/lib/peekaboo-releases/my-game.prod-1"`, `root = "var/lib/x"`)},
		{"root slash", replaceOnce(t, baseConfig, `root = "/var/lib/peekaboo-releases/my-game.prod-1"`, `root = "/"`)},
		{"root top level", replaceOnce(t, baseConfig, `root = "/var/lib/peekaboo-releases/my-game.prod-1"`, `root = "/srv"`)},
		{"root unclean", replaceOnce(t, baseConfig, `root = "/var/lib/peekaboo-releases/my-game.prod-1"`, `root = "/var/lib/peekaboo-releases/my-game.prod-1/"`)},
		{"root dotdot", replaceOnce(t, baseConfig, `root = "/var/lib/peekaboo-releases/my-game.prod-1"`, `root = "/var/lib/../etc/x"`)},
		{"root under dev", replaceOnce(t, baseConfig, `root = "/var/lib/peekaboo-releases/my-game.prod-1"`, `root = "/dev/x"`)},
		{"lock relative", replaceOnce(t, baseConfig, `lock_file = "/var/lib/peekaboo-releases/my-game.prod-1/lock"`, `lock_file = "lock"`)},
		{"hold unclean", replaceOnce(t, baseConfig, `hold_file = "/var/lib/peekaboo-releases/my-game.prod-1/hold"`, `hold_file = "/var/lib/peekaboo-releases//hold"`)},
		{"hold under dev", replaceOnce(t, baseConfig, `hold_file = "/var/lib/peekaboo-releases/my-game.prod-1/hold"`, `hold_file = "/dev/hold"`)},
		{"stopped relative", replaceOnce(t, baseConfig, `hold_file = "/var/lib/peekaboo-releases/my-game.prod-1/hold"`, `hold_file = "/var/lib/peekaboo-releases/my-game.prod-1/hold"\nstopped_file = "stopped"`)},
		{"stopped under dev", replaceOnce(t, baseConfig, `hold_file = "/var/lib/peekaboo-releases/my-game.prod-1/hold"`, `hold_file = "/var/lib/peekaboo-releases/my-game.prod-1/hold"\nstopped_file = "/dev/stopped"`)},
		{"keep zero", replaceOnce(t, baseConfig, "keep = 3", "keep = 0")},
		{"keep negative", replaceOnce(t, baseConfig, "keep = 3", "keep = -1")},
		{"keep too large", replaceOnce(t, baseConfig, "keep = 3", "keep = 51")},
		{"archive zero", replaceOnce(t, baseConfig, "archive_bytes = 536870912", "archive_bytes = 0")},
		{"archive negative", replaceOnce(t, baseConfig, "archive_bytes = 536870912", "archive_bytes = -1")},
		{"archive too large", replaceOnce(t, baseConfig, "archive_bytes = 536870912", "archive_bytes = 999999999999")},
		{"file bytes zero", replaceOnce(t, baseConfig, "file_bytes = 268435456", "file_bytes = 0")},
		{"file bytes exceeds archive", replaceOnce(t, baseConfig, "file_bytes = 268435456", "file_bytes = 536870913")},
		{"files zero", replaceOnce(t, baseConfig, "files = 256", "files = 0")},
		{"files too large", replaceOnce(t, baseConfig, "files = 256", "files = 2000000")},
		{"status max age empty", replaceOnce(t, baseConfig, `status_max_age = "10s"`, `status_max_age = ""`)},
		{"status max age zero", replaceOnce(t, baseConfig, `status_max_age = "10s"`, `status_max_age = "0s"`)},
		{"status max age negative", replaceOnce(t, baseConfig, `status_max_age = "10s"`, `status_max_age = "-1s"`)},
		{"status max age bad", replaceOnce(t, baseConfig, `status_max_age = "10s"`, `status_max_age = "soon"`)},
		{"drain timeout huge", replaceOnce(t, baseConfig, `drain_timeout = "5s"`, `drain_timeout = "100h"`)},
		{"stop timeout zero", replaceOnce(t, baseConfig, `stop_timeout = "5s"`, `stop_timeout = "0s"`)},
		{"health timeout negative", replaceOnce(t, baseConfig, `health_timeout = "60s"`, `health_timeout = "-5s"`)},
		{"health timeout under settle window", replaceOnce(t, baseConfig, `health_timeout = "60s"`, `health_timeout = "2s"`)},
		{"neither status nor probe", replaceOnce(t, baseConfig, `status_file = "/run/my-game/status.json"`, "")},
		{"both status and probe", replaceOnce(t, baseConfig, `status_file = "/run/my-game/status.json"`, `status_file = "/run/my-game/status.json"
probe = ["/usr/local/libexec/my-probe"]`)},
		{"empty probe", replaceOnce(t, baseConfig, `status_file = "/run/my-game/status.json"`, `probe = []`)},
		{"probe relative", replaceOnce(t, baseConfig, `status_file = "/run/my-game/status.json"`, `probe = ["my-probe"]`)},
		{"probe under dev", replaceOnce(t, baseConfig, `status_file = "/run/my-game/status.json"`, `probe = ["/dev/null"]`)},
		{"probe empty arg", replaceOnce(t, baseConfig, `status_file = "/run/my-game/status.json"`, `probe = ["/usr/local/bin/p", ""]`)},
		{"status_file relative", replaceOnce(t, baseConfig, `status_file = "/run/my-game/status.json"`, `status_file = "run/status.json"`)},
		{"status_file dotdot", replaceOnce(t, baseConfig, `status_file = "/run/my-game/status.json"`, `status_file = "/run/../status.json"`)},
		{"status_file under dev", replaceOnce(t, baseConfig, `status_file = "/run/my-game/status.json"`, `status_file = "/dev/status.json"`)},
		{"drain_file relative", replaceOnce(t, baseConfig, `drain_file = "/run/my-game/drain"`, `drain_file = "drain"`)},
		{"stop_file under dev", replaceOnce(t, baseConfig, `stop_file = "/run/my-game/stop"`, `stop_file = "/dev/stop"`)},
		{"project uppercase", replaceOnce(t, baseConfig, `project = "game-host"`, `project = "Game-host"`)},
		{"project dot", replaceOnce(t, baseConfig, `project = "game-host"`, `project = "game.host"`)},
		{"project starts hyphen", replaceOnce(t, baseConfig, `project = "game-host"`, `project = "-game"`)},
		{"project empty", replaceOnce(t, baseConfig, `project = "game-host"`, `project = ""`)},
		{"service uppercase", replaceOnce(t, baseConfig, `service = "game"`, `service = "Game"`)},
		{"service slash", replaceOnce(t, baseConfig, `service = "game"`, `service = "a/b"`)},
		{"directory relative", replaceOnce(t, baseConfig, `directory = "/opt/game-host"`, `directory = "opt/game-host"`)},
		{"directory dotdot", replaceOnce(t, baseConfig, `directory = "/opt/game-host"`, `directory = "/opt/../game"`)},
		{"directory under dev", replaceOnce(t, baseConfig, `directory = "/opt/game-host"`, `directory = "/dev/game"`)},
		{"compose files empty", replaceOnce(t, baseConfig, `files = ["docker-compose.yml"]`, `files = []`)},
		{"compose files dotdot", replaceOnce(t, baseConfig, `files = ["docker-compose.yml"]`, `files = ["../docker-compose.yml"]`)},
		{"compose files unclean", replaceOnce(t, baseConfig, `files = ["docker-compose.yml"]`, `files = ["./docker-compose.yml"]`)},
		{"compose files dot", replaceOnce(t, baseConfig, `files = ["docker-compose.yml"]`, `files = ["."]`)},
		{"compose files absolute dotdot", replaceOnce(t, baseConfig, `files = ["docker-compose.yml"]`, `files = ["/etc/../compose.yml"]`)},
		{"compose files under dev", replaceOnce(t, baseConfig, `files = ["docker-compose.yml"]`, `files = ["/dev/compose.yml"]`)},
		{"env_file dotdot", replaceOnce(t, baseConfig, `env_file = ".env"`, `env_file = "../.env"`)},
		{"env_file unclean", replaceOnce(t, baseConfig, `env_file = ".env"`, `env_file = "./.env"`)},
		{"env_file empty", replaceOnce(t, baseConfig, `env_file = ".env"`, `env_file = ""`)},
		{"env_file under dev", replaceOnce(t, baseConfig, `env_file = ".env"`, `env_file = "/dev/.env"`)},
		{"health empty arg", replaceOnce(t, baseConfig, `health_timeout = "60s"`, `health_timeout = "60s"
health = ["/usr/local/bin/h", ""]`)},
		{"health relative", replaceOnce(t, baseConfig, `health_timeout = "60s"`, `health_timeout = "60s"
health = ["health"]`)},
		{"bad toml", "game_id = [\n"},
		{"wrong type", replaceOnce(t, baseConfig, "keep = 3", `keep = "three"`)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if cfg, err := ParseConfig([]byte(tc.toml)); err == nil {
				t.Fatalf("ParseConfig unexpectedly succeeded: %+v", cfg)
			}
		})
	}
}

func TestLoadConfig(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "my-game.prod-1.toml")
	if err := os.WriteFile(path, []byte(baseConfig), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(dir, "my-game", "prod-1")
	if err != nil {
		t.Fatalf("LoadConfig = %v", err)
	}
	if cfg.GameID != "my-game" || cfg.ServerID != "prod-1" {
		t.Fatalf("cfg = %+v", cfg)
	}
	if _, err := LoadConfig(dir, "my-game", "prod-2"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing config error = %v, want not exist", err)
	}
	if _, err := LoadConfig(dir, "my-game", "bad.id"); err == nil {
		t.Fatal("invalid server id should fail")
	}
	if _, err := LoadConfig(dir, "../x", "prod-1"); err == nil {
		t.Fatal("invalid game id should fail")
	}

	mismatch := replaceOnce(t, baseConfig, `game_id = "my-game"`, `game_id = "other-game"`)
	other := filepath.Join(dir, "my-game.prod-2.toml")
	if err := os.WriteFile(other, []byte(mismatch), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig(dir, "my-game", "prod-2"); err == nil {
		t.Fatal("mismatched ids should fail")
	}

	if err := os.Chmod(path, 0o666); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig(dir, "my-game", "prod-1"); !errors.Is(err, ops.ErrAdapterUntrusted) {
		t.Fatalf("writable config error = %v, want untrusted", err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "my-game.prod-3.toml")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig(dir, "my-game", "prod-3"); !errors.Is(err, ops.ErrAdapterUntrusted) {
		t.Fatalf("symlink config error = %v, want untrusted", err)
	}
}
