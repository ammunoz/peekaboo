// Package release manages game releases staged and applied on a host.
package release

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/ammunoz/peekaboo/internal/ops"
)

// DefaultConfigDir is the default directory holding release configs.
const DefaultConfigDir = "/etc/peekaboo/releases.d"

const (
	defaultRoot          = "/var/lib/peekaboo-releases"
	defaultKeep          = 3
	defaultArchiveBytes  = 512 << 20
	defaultFileBytes     = 256 << 20
	defaultFiles         = 256
	defaultStatusMaxAge  = 10 * time.Second
	defaultDrainTimeout  = 5 * time.Second
	defaultStopTimeout   = 5 * time.Second
	defaultHealthTimeout = 60 * time.Second
	maxDuration          = 24 * time.Hour
	maxArchiveBytes      = 16 << 30
	maxFiles             = 1_000_000
)

var namePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

// Limits bounds archive staging and extraction.
type Limits struct {
	ArchiveBytes int64 `toml:"archive_bytes"`
	FileBytes    int64 `toml:"file_bytes"`
	Files        int   `toml:"files"`
}

// GameConfig configures how a release waits for the running game.
type GameConfig struct {
	StatusFile   string        `toml:"status_file"`
	StatusMaxAge time.Duration `toml:"-"`
	Probe        []string      `toml:"probe"`
	DrainFile    string        `toml:"drain_file"`
	DrainTimeout time.Duration `toml:"-"`
	StopFile     string        `toml:"stop_file"`
	StopTimeout  time.Duration `toml:"-"`
}

// ComposeConfig configures the Compose project that runs the game server.
type ComposeConfig struct {
	Project       string        `toml:"project"`
	Directory     string        `toml:"directory"`
	Files         []string      `toml:"files"`
	EnvFile       string        `toml:"env_file"`
	Service       string        `toml:"service"`
	HealthTimeout time.Duration `toml:"-"`
	Health        []string      `toml:"health"`
}

// Config is a validated release configuration for one game and server.
type Config struct {
	GameID          string        `toml:"game_id"`
	ServerID        string        `toml:"server_id"`
	Root            string        `toml:"root"`
	LockFile        string        `toml:"lock_file"`
	HoldFile        string        `toml:"hold_file"`
	StoppedFile     string        `toml:"stopped_file"`
	WarningsCommand []string      `toml:"warnings_command"`
	Keep            int           `toml:"keep"`
	Web             bool          `toml:"web"`
	Limits          Limits        `toml:"limits"`
	Game            GameConfig    `toml:"game"`
	Compose         ComposeConfig `toml:"compose"`
}

type rawConfig struct {
	GameID          string     `toml:"game_id"`
	ServerID        string     `toml:"server_id"`
	Root            string     `toml:"root"`
	LockFile        string     `toml:"lock_file"`
	HoldFile        string     `toml:"hold_file"`
	StoppedFile     string     `toml:"stopped_file"`
	WarningsCommand []string   `toml:"warnings_command"`
	Keep            int        `toml:"keep"`
	Web             bool       `toml:"web"`
	Limits          rawLimits  `toml:"limits"`
	Game            rawGame    `toml:"game"`
	Compose         rawCompose `toml:"compose"`
}

type rawLimits struct {
	ArchiveBytes int64 `toml:"archive_bytes"`
	FileBytes    int64 `toml:"file_bytes"`
	Files        int   `toml:"files"`
}

type rawGame struct {
	StatusFile   string   `toml:"status_file"`
	StatusMaxAge string   `toml:"status_max_age"`
	Probe        []string `toml:"probe"`
	DrainFile    string   `toml:"drain_file"`
	DrainTimeout string   `toml:"drain_timeout"`
	StopFile     string   `toml:"stop_file"`
	StopTimeout  string   `toml:"stop_timeout"`
}

type rawCompose struct {
	Project       string   `toml:"project"`
	Directory     string   `toml:"directory"`
	Files         []string `toml:"files"`
	EnvFile       string   `toml:"env_file"`
	Service       string   `toml:"service"`
	HealthTimeout string   `toml:"health_timeout"`
	Health        []string `toml:"health"`
}

// ParseConfig decodes and validates release config TOML.
func ParseConfig(data []byte) (*Config, error) {
	var raw rawConfig
	md, err := toml.Decode(string(data), &raw)
	if err != nil {
		return nil, fmt.Errorf("release config: decode: %w", err)
	}
	if undec := md.Undecoded(); len(undec) > 0 {
		keys := make([]string, 0, len(undec))
		for _, k := range undec {
			keys = append(keys, k.String())
		}
		return nil, fmt.Errorf("release config: unknown key(s): %s", strings.Join(keys, ", "))
	}
	if !ops.ValidGameID(raw.GameID) {
		return nil, fmt.Errorf("release config: invalid game_id %q", raw.GameID)
	}
	if !ops.ValidServerID(raw.ServerID) {
		return nil, fmt.Errorf("release config: invalid server_id %q", raw.ServerID)
	}

	cfg := &Config{
		GameID:          raw.GameID,
		ServerID:        raw.ServerID,
		Root:            raw.Root,
		LockFile:        raw.LockFile,
		HoldFile:        raw.HoldFile,
		StoppedFile:     raw.StoppedFile,
		WarningsCommand: raw.WarningsCommand,
		Keep:            raw.Keep,
		Web:             true,
		Limits: Limits{
			ArchiveBytes: raw.Limits.ArchiveBytes,
			FileBytes:    raw.Limits.FileBytes,
			Files:        raw.Limits.Files,
		},
		Game: GameConfig{
			StatusFile: raw.Game.StatusFile,
			Probe:      raw.Game.Probe,
			DrainFile:  raw.Game.DrainFile,
			StopFile:   raw.Game.StopFile,
		},
		Compose: ComposeConfig{
			Project:   raw.Compose.Project,
			Directory: raw.Compose.Directory,
			Files:     raw.Compose.Files,
			EnvFile:   raw.Compose.EnvFile,
			Service:   raw.Compose.Service,
			Health:    raw.Compose.Health,
		},
	}

	if cfg.Root == "" {
		cfg.Root = defaultRoot + "/" + raw.GameID + "." + raw.ServerID
	}
	if cfg.LockFile == "" {
		cfg.LockFile = filepath.Join(cfg.Root, "lock")
	}
	if cfg.HoldFile == "" {
		cfg.HoldFile = filepath.Join(cfg.Root, "hold")
	}
	if cfg.StoppedFile == "" {
		cfg.StoppedFile = filepath.Join(filepath.Dir(cfg.HoldFile), "stopped")
	}
	if !md.IsDefined("keep") {
		cfg.Keep = defaultKeep
	}
	if md.IsDefined("web") {
		cfg.Web = raw.Web
	}
	if !md.IsDefined("limits", "archive_bytes") {
		cfg.Limits.ArchiveBytes = defaultArchiveBytes
	}
	if !md.IsDefined("limits", "file_bytes") {
		cfg.Limits.FileBytes = defaultFileBytes
	}
	if !md.IsDefined("limits", "files") {
		cfg.Limits.Files = defaultFiles
	}
	if !md.IsDefined("game", "status_max_age") {
		cfg.Game.StatusMaxAge = defaultStatusMaxAge
	} else {
		cfg.Game.StatusMaxAge, err = parsePositiveDuration(raw.Game.StatusMaxAge)
		if err != nil {
			return nil, fmt.Errorf("release config: status_max_age: %w", err)
		}
	}
	if !md.IsDefined("game", "drain_timeout") {
		cfg.Game.DrainTimeout = defaultDrainTimeout
	} else {
		cfg.Game.DrainTimeout, err = parsePositiveDuration(raw.Game.DrainTimeout)
		if err != nil {
			return nil, fmt.Errorf("release config: drain_timeout: %w", err)
		}
	}
	if !md.IsDefined("game", "stop_timeout") {
		cfg.Game.StopTimeout = defaultStopTimeout
	} else {
		cfg.Game.StopTimeout, err = parsePositiveDuration(raw.Game.StopTimeout)
		if err != nil {
			return nil, fmt.Errorf("release config: stop_timeout: %w", err)
		}
	}
	if !md.IsDefined("compose", "files") {
		cfg.Compose.Files = []string{"docker-compose.yml"}
	}
	if !md.IsDefined("compose", "env_file") {
		cfg.Compose.EnvFile = ".env"
	}
	if !md.IsDefined("compose", "health_timeout") {
		cfg.Compose.HealthTimeout = defaultHealthTimeout
	} else {
		cfg.Compose.HealthTimeout, err = parsePositiveDuration(raw.Compose.HealthTimeout)
		if err != nil {
			return nil, fmt.Errorf("release config: health_timeout: %w", err)
		}
	}

	if md.IsDefined("warnings_command") && len(cfg.WarningsCommand) == 0 {
		return nil, fmt.Errorf("release config: warnings_command must not be empty")
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

// LoadConfig reads <game>.<server>.toml from dir with the trusted-file rule
// and checks that the file names the requested game and server.
func LoadConfig(dir, gameID, serverID string) (*Config, error) {
	if !ops.ValidGameID(gameID) || !ops.ValidServerID(serverID) {
		return nil, fmt.Errorf("release config: invalid game or server id")
	}
	path := filepath.Join(dir, gameID+"."+serverID+".toml")
	data, err := ops.ReadTrustedFile(path)
	if err != nil {
		return nil, fmt.Errorf("release config: read %s: %w", path, err)
	}
	cfg, err := ParseConfig(data)
	if err != nil {
		return nil, fmt.Errorf("release config: %s: %w", path, err)
	}
	if cfg.GameID != gameID || cfg.ServerID != serverID {
		return nil, fmt.Errorf("release config: %s declares %s/%s, expected %s/%s",
			path, cfg.GameID, cfg.ServerID, gameID, serverID)
	}
	return cfg, nil
}

// Validate checks all resolved config values.
func (c *Config) Validate() error {
	if !ops.ValidGameID(c.GameID) {
		return fmt.Errorf("release config: invalid game_id %q", c.GameID)
	}
	if !ops.ValidServerID(c.ServerID) {
		return fmt.Errorf("release config: invalid server_id %q", c.ServerID)
	}
	if err := validAbsPath("root", c.Root); err != nil {
		return err
	}
	if c.Root == "/" || filepath.Dir(c.Root) == "/" {
		return fmt.Errorf("release config: root must not be / or a top-level directory")
	}
	if err := validAbsPath("lock_file", c.LockFile); err != nil {
		return err
	}
	if err := validAbsPath("hold_file", c.HoldFile); err != nil {
		return err
	}
	if err := validAbsPath("stopped_file", c.StoppedFile); err != nil {
		return err
	}
	if c.Keep < 1 || c.Keep > 50 {
		return fmt.Errorf("release config: keep must be between 1 and 50")
	}
	if c.Limits.ArchiveBytes <= 0 || c.Limits.ArchiveBytes > maxArchiveBytes {
		return fmt.Errorf("release config: limits.archive_bytes out of range")
	}
	if c.Limits.FileBytes <= 0 || c.Limits.FileBytes > c.Limits.ArchiveBytes {
		return fmt.Errorf("release config: limits.file_bytes out of range")
	}
	if c.Limits.Files <= 0 || c.Limits.Files > maxFiles {
		return fmt.Errorf("release config: limits.files out of range")
	}
	if err := validDuration("game.status_max_age", c.Game.StatusMaxAge); err != nil {
		return err
	}
	if err := validDuration("game.drain_timeout", c.Game.DrainTimeout); err != nil {
		return err
	}
	if err := validDuration("game.stop_timeout", c.Game.StopTimeout); err != nil {
		return err
	}
	if err := validDuration("compose.health_timeout", c.Compose.HealthTimeout); err != nil {
		return err
	}
	if c.Compose.HealthTimeout < runnerHealthSettle {
		return fmt.Errorf("release config: compose.health_timeout must be at least %s so a restart can be ruled out", runnerHealthSettle)
	}
	if c.Game.StatusFile == "" && len(c.Game.Probe) == 0 {
		return fmt.Errorf("release config: exactly one of game.status_file or game.probe is required")
	}
	if c.Game.StatusFile != "" && len(c.Game.Probe) > 0 {
		return fmt.Errorf("release config: game.status_file and game.probe are mutually exclusive")
	}
	if c.Game.StatusFile != "" {
		if err := validAbsPath("game.status_file", c.Game.StatusFile); err != nil {
			return err
		}
	}
	if len(c.Game.Probe) > 0 {
		if err := validArgv("game.probe", c.Game.Probe); err != nil {
			return err
		}
	}
	if c.Game.DrainFile != "" {
		if err := validAbsPath("game.drain_file", c.Game.DrainFile); err != nil {
			return err
		}
	}
	if c.Game.StopFile != "" {
		if err := validAbsPath("game.stop_file", c.Game.StopFile); err != nil {
			return err
		}
	}
	if len(c.WarningsCommand) > 0 {
		if err := validArgv("warnings_command", c.WarningsCommand); err != nil {
			return err
		}
	}
	if !namePattern.MatchString(c.Compose.Project) {
		return fmt.Errorf("release config: invalid compose.project %q", c.Compose.Project)
	}
	if !namePattern.MatchString(c.Compose.Service) {
		return fmt.Errorf("release config: invalid compose.service %q", c.Compose.Service)
	}
	if err := validAbsPath("compose.directory", c.Compose.Directory); err != nil {
		return err
	}
	if len(c.Compose.Files) == 0 {
		return fmt.Errorf("release config: compose.files must not be empty")
	}
	for _, f := range c.Compose.Files {
		if err := validComposePath("compose.files", f); err != nil {
			return err
		}
	}
	if err := validComposePath("compose.env_file", c.Compose.EnvFile); err != nil {
		return err
	}
	if len(c.Compose.Health) > 0 {
		if err := validArgv("compose.health", c.Compose.Health); err != nil {
			return err
		}
	}
	return nil
}

func parsePositiveDuration(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, fmt.Errorf("empty duration")
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, err
	}
	if d <= 0 {
		return 0, fmt.Errorf("duration must be positive")
	}
	if d > maxDuration {
		return 0, fmt.Errorf("duration too large")
	}
	return d, nil
}

func validDuration(name string, d time.Duration) error {
	if d <= 0 || d > maxDuration {
		return fmt.Errorf("release config: %s out of range", name)
	}
	return nil
}

func validAbsPath(name, p string) error {
	if p == "" {
		return fmt.Errorf("release config: %s is required", name)
	}
	if strings.ContainsRune(p, 0) {
		return fmt.Errorf("release config: %s contains NUL", name)
	}
	if !filepath.IsAbs(p) {
		return fmt.Errorf("release config: %s must be absolute", name)
	}
	if filepath.Clean(p) != p {
		return fmt.Errorf("release config: %s must be clean", name)
	}
	if hasDotDot(p) {
		return fmt.Errorf("release config: %s must not contain ..", name)
	}
	if p == "/dev" || strings.HasPrefix(p, "/dev/") {
		return fmt.Errorf("release config: %s must not be under /dev", name)
	}
	return nil
}

func validComposePath(name, p string) error {
	if p == "" {
		return fmt.Errorf("release config: %s is required", name)
	}
	if strings.ContainsRune(p, 0) {
		return fmt.Errorf("release config: %s contains NUL", name)
	}
	if hasDotDot(p) {
		return fmt.Errorf("release config: %s must not contain ..", name)
	}
	if filepath.IsAbs(p) {
		if filepath.Clean(p) != p {
			return fmt.Errorf("release config: %s must be clean", name)
		}
		if p == "/dev" || strings.HasPrefix(p, "/dev/") {
			return fmt.Errorf("release config: %s must not be under /dev", name)
		}
		return nil
	}
	if filepath.Clean(p) != p || p == "." {
		return fmt.Errorf("release config: %s must be a plain relative or absolute path", name)
	}
	return nil
}

func hasDotDot(p string) bool {
	for _, part := range strings.Split(p, "/") {
		if part == ".." {
			return true
		}
	}
	return false
}

func validArgv(name string, argv []string) error {
	if len(argv) == 0 {
		return fmt.Errorf("release config: %s must not be empty", name)
	}
	for i, a := range argv {
		if a == "" {
			return fmt.Errorf("release config: %s has an empty argument", name)
		}
		if i == 0 {
			if err := validAbsPath(name, a); err != nil {
				return err
			}
		}
	}
	return nil
}
