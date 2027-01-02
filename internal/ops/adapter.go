package ops

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/BurntSushi/toml"
)

// Trust errors returned when loading adapter files.
var (
	ErrAdapterUntrusted = errors.New("adapter file is not trusted")
	ErrAdapterInvalid   = errors.New("adapter file is invalid")
)

type classifiedError struct {
	msg  string
	kind error
}

func (e *classifiedError) Error() string { return e.msg }
func (e *classifiedError) Unwrap() error { return e.kind }

func invalidError(err error) error {
	if err == nil || errors.Is(err, ErrAdapterInvalid) {
		return err
	}
	return &classifiedError{msg: err.Error(), kind: ErrAdapterInvalid}
}

func invalidErrorf(format string, args ...any) error {
	return &classifiedError{msg: fmt.Sprintf(format, args...), kind: ErrAdapterInvalid}
}

func untrustedErrorf(format string, args ...any) error {
	return &classifiedError{msg: fmt.Sprintf(format, args...), kind: ErrAdapterUntrusted}
}

const (
	serverIDPattern = `^[A-Za-z0-9_-]{1,64}$`
	gameIDPattern   = `^[a-z][a-z0-9-]{1,31}$`
)

var (
	gameIDRe   = regexp.MustCompile(gameIDPattern)
	serverIDRe = regexp.MustCompile(serverIDPattern)
)

// ValidGameID reports whether id matches the helper request game_id pattern.
func ValidGameID(id string) bool { return gameIDRe.MatchString(id) }

// ValidServerID reports whether id matches the helper request server_id pattern.
func ValidServerID(id string) bool { return serverIDRe.MatchString(id) }

// Action is a validated adapter action.
type Action struct {
	Name              string
	Argv              []string
	Timeout           time.Duration
	NeedsHold         bool
	NeedsDrained      bool
	AllowForce        bool
	RequiresNoPending bool
}

// Adapter is a validated adapter configuration.
type Adapter struct {
	GameID        string
	ServerID      string
	File          string
	Probe         []string
	HoldFile      string
	NativeLock    string
	WritablePaths []string
	Actions       map[string]Action
}

// actionNames are the only action tables accepted in adapter TOML.
var actionNames = []string{
	ActionRestart, ActionApplyPending, ActionRollback, ActionDiscardPending, ActionLogs,
}

func isAdapterAction(name string) bool {
	for _, n := range actionNames {
		if n == name {
			return true
		}
	}
	return false
}

// HoldCapable reports whether hold_set/hold_clear are supported.
func (a *Adapter) HoldCapable() bool {
	return a != nil && a.HoldFile != "" && a.NativeLock != ""
}

// Capabilities summarizes which actions the adapter exposes.
func (a *Adapter) Capabilities() Capabilities {
	var c Capabilities
	if a == nil {
		return c
	}
	c.Probe = len(a.Probe) > 0
	c.Hold = a.HoldCapable()
	if _, ok := a.Actions[ActionRestart]; ok {
		c.Restart = true
	}
	if _, ok := a.Actions[ActionApplyPending]; ok {
		c.ApplyPending = true
	}
	if _, ok := a.Actions[ActionRollback]; ok {
		c.Rollback = true
	}
	if _, ok := a.Actions[ActionDiscardPending]; ok {
		c.DiscardPending = true
	}
	if _, ok := a.Actions[ActionLogs]; ok {
		c.Logs = true
	}
	return c
}

type rawAdapterFile struct {
	Adapter rawAdapter           `toml:"adapter"`
	Actions map[string]rawAction `toml:"actions"`
}

type rawAdapter struct {
	GameID        string   `toml:"game_id"`
	ServerID      string   `toml:"server_id"`
	Probe         []string `toml:"probe"`
	HoldFile      string   `toml:"hold_file"`
	NativeLock    string   `toml:"native_lock"`
	WritablePaths []string `toml:"writable_paths"`
}

type rawAction struct {
	Argv              []string `toml:"argv"`
	Timeout           string   `toml:"timeout"`
	NeedsHold         bool     `toml:"needs_hold"`
	NeedsDrained      bool     `toml:"needs_drained"`
	AllowForce        bool     `toml:"allow_force"`
	RequiresNoPending bool     `toml:"requires_no_pending"`
}

// ParseAdapter parses and validates an adapter TOML document, including
// checking that every configured command exists as a local executable. file is
// the source path recorded on the adapter (optional). Invalid documents wrap
// ErrAdapterInvalid.
func ParseAdapter(data []byte, file string) (*Adapter, error) {
	a, err := parseAdapter(data, file, true)
	if err != nil {
		return nil, invalidError(err)
	}
	return a, nil
}

// ParseAdapterSyntax parses and validates the syntax of an adapter TOML
// document without checking whether command paths exist on this machine. The
// service uses it in a container, where host paths are not present; the helper
// and CLI still use ParseAdapter/LoadAdapter so they execute only local files.
func ParseAdapterSyntax(data []byte, file string) (*Adapter, error) {
	a, err := parseAdapter(data, file, false)
	if err != nil {
		return nil, invalidError(err)
	}
	return a, nil
}

func parseAdapter(data []byte, file string, checkCommands bool) (*Adapter, error) {
	var raw rawAdapterFile
	md, err := toml.Decode(string(data), &raw)
	if err != nil {
		return nil, fmt.Errorf("adapter: parse TOML: %w", err)
	}
	if undec := md.Undecoded(); len(undec) > 0 {
		keys := make([]string, 0, len(undec))
		for _, k := range undec {
			keys = append(keys, k.String())
		}
		sort.Strings(keys)
		return nil, fmt.Errorf("adapter: unknown key(s): %s", strings.Join(keys, ", "))
	}
	a := &Adapter{
		GameID:        strings.TrimSpace(raw.Adapter.GameID),
		ServerID:      strings.TrimSpace(raw.Adapter.ServerID),
		File:          file,
		HoldFile:      strings.TrimSpace(raw.Adapter.HoldFile),
		NativeLock:    strings.TrimSpace(raw.Adapter.NativeLock),
		WritablePaths: append([]string(nil), raw.Adapter.WritablePaths...),
		Actions:       map[string]Action{},
	}
	if !ValidGameID(a.GameID) {
		return nil, fmt.Errorf("adapter: invalid game_id %q", a.GameID)
	}
	if !ValidServerID(a.ServerID) {
		return nil, fmt.Errorf("adapter: invalid server_id %q", a.ServerID)
	}
	if raw.Adapter.Probe != nil {
		if len(raw.Adapter.Probe) == 0 {
			return nil, errors.New("adapter: probe argv must not be empty")
		}
		if err := validateArgv(raw.Adapter.Probe, "adapter.probe", checkCommands); err != nil {
			return nil, err
		}
		a.Probe = append([]string(nil), raw.Adapter.Probe...)
	}
	if (a.HoldFile == "") != (a.NativeLock == "") {
		return nil, errors.New("adapter: hold_file and native_lock must be set together")
	}
	if a.HoldFile != "" {
		if err := validateDataPath(a.HoldFile, "adapter.hold_file"); err != nil {
			return nil, err
		}
		if err := validateDataPath(a.NativeLock, "adapter.native_lock"); err != nil {
			return nil, err
		}
	}
	for i, p := range a.WritablePaths {
		if err := validateDataPath(p, fmt.Sprintf("adapter.writable_paths[%d]", i)); err != nil {
			return nil, err
		}
	}
	for name, ra := range raw.Actions {
		if !isAdapterAction(name) {
			return nil, fmt.Errorf("adapter: unknown action %q", name)
		}
		if len(ra.Argv) == 0 {
			return nil, fmt.Errorf("adapter: actions.%s.argv must not be empty", name)
		}
		if err := validateArgv(ra.Argv, "actions."+name+".argv", checkCommands); err != nil {
			return nil, err
		}
		timeout := DefaultTimeout
		if strings.TrimSpace(ra.Timeout) != "" {
			d, err := time.ParseDuration(strings.TrimSpace(ra.Timeout))
			if err != nil {
				return nil, fmt.Errorf("adapter: actions.%s.timeout: %w", name, err)
			}
			if d <= 0 {
				return nil, fmt.Errorf("adapter: actions.%s.timeout must be positive", name)
			}
			timeout = d
		}
		a.Actions[name] = Action{
			Name:              name,
			Argv:              append([]string(nil), ra.Argv...),
			Timeout:           timeout,
			NeedsHold:         ra.NeedsHold,
			NeedsDrained:      ra.NeedsDrained,
			AllowForce:        ra.AllowForce,
			RequiresNoPending: ra.RequiresNoPending,
		}
	}
	return a, nil
}

// validateArgv checks an argv array: non-empty, executable absolute path
// first element that exists, is a regular non-world-writable file; no NUL
// bytes in any element. When checkCommands is false only the syntax is checked.
func validateArgv(argv []string, label string, checkCommands bool) error {
	if len(argv) == 0 {
		return fmt.Errorf("adapter: %s must not be empty", label)
	}
	for i, s := range argv {
		if strings.ContainsRune(s, 0) {
			return fmt.Errorf("adapter: %s[%d] contains NUL", label, i)
		}
	}
	exe := argv[0]
	if !filepath.IsAbs(exe) {
		return fmt.Errorf("adapter: %s executable %q must be absolute", label, exe)
	}
	if err := rejectDevicePath(exe, label+" executable"); err != nil {
		return err
	}
	if !checkCommands {
		return nil
	}
	info, err := os.Stat(exe)
	if err != nil {
		return fmt.Errorf("adapter: %s executable %q: %w", label, exe, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("adapter: %s executable %q is not a regular file", label, exe)
	}
	if info.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("adapter: %s executable %q is group- or world-writable", label, exe)
	}
	if info.Mode().Perm()&0o111 == 0 {
		return fmt.Errorf("adapter: %s executable %q is not executable", label, exe)
	}
	return nil
}

func rejectDevicePath(p, label string) error {
	for _, elem := range strings.Split(filepath.Clean(p), string(filepath.Separator)) {
		if elem == ".." {
			return fmt.Errorf("adapter: %s path %q must not contain '..'", label, p)
		}
	}
	clean := filepath.Clean(p)
	if clean == "/dev" || strings.HasPrefix(clean, "/dev/") {
		return fmt.Errorf("adapter: %s path %q must not point into /dev", label, p)
	}
	return nil
}

// validateDataPath checks a configured path (hold_file, native_lock,
// writable_paths): absolute, no '..', not a device path, and if it exists not
// a device node. hold_file and native_lock must not be directories.
func validateDataPath(p, label string) error {
	if strings.TrimSpace(p) == "" {
		return fmt.Errorf("adapter: %s must not be empty", label)
	}
	if strings.ContainsRune(p, 0) {
		return fmt.Errorf("adapter: %s contains NUL", label)
	}
	if !filepath.IsAbs(p) {
		return fmt.Errorf("adapter: %s %q must be absolute", label, p)
	}
	if strings.Contains(p, "/../") || strings.HasSuffix(p, "/..") {
		return fmt.Errorf("adapter: %s %q must not contain '..'", label, p)
	}
	if err := rejectDevicePath(p, label); err != nil {
		return err
	}
	info, err := os.Lstat(p)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("adapter: %s %q: %w", label, p, err)
	}
	if info.Mode()&os.ModeDevice != 0 {
		return fmt.Errorf("adapter: %s %q must not be a device", label, p)
	}
	if info.IsDir() && (strings.HasSuffix(label, "hold_file") || strings.HasSuffix(label, "native_lock")) {
		return fmt.Errorf("adapter: %s %q must not be a directory", label, p)
	}
	return nil
}

// trustedOwner reports whether a file owned by fileUID may be trusted by a
// process with effective uid euid. A root-owned file is always accepted;
// otherwise the file must be owned by the effective uid. When running as root
// only uid 0 is accepted.
func trustedOwner(fileUID, euid uint32) bool {
	if fileUID == 0 {
		return true
	}
	return euid != 0 && fileUID == euid
}

const maxTrustedFileBytes = 256 * 1024

// openTrustedFile opens path without following symlinks and verifies the
// opened file descriptor is a regular, trusted file with no group/other write
// bits and a bounded size.
func openTrustedFile(path string) (*os.File, fs.FileInfo, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC|syscall.O_NONBLOCK, 0)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			return nil, nil, untrustedErrorf("%s must not be a symlink", path)
		}
		if errors.Is(err, fs.ErrPermission) {
			return nil, nil, untrustedErrorf("%s cannot be read by uid %d", path, os.Geteuid())
		}
		return nil, nil, err
	}
	fail := func(err error) (*os.File, fs.FileInfo, error) {
		_ = f.Close()
		return nil, nil, err
	}
	info, err := f.Stat()
	if err != nil {
		return fail(invalidError(err))
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fail(untrustedErrorf("%s must not be a symlink", path))
	}
	if !info.Mode().IsRegular() {
		return fail(untrustedErrorf("%s must be a regular file", path))
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fail(untrustedErrorf("%s: cannot read ownership", path))
	}
	euid := uint32(os.Geteuid())
	if !trustedOwner(st.Uid, euid) {
		if euid == 0 {
			return fail(untrustedErrorf("%s owned by uid %d, want 0", path, st.Uid))
		}
		return fail(untrustedErrorf("%s owned by uid %d, want 0 or %d", path, st.Uid, euid))
	}
	if info.Mode().Perm()&0o022 != 0 {
		return fail(untrustedErrorf("%s must not be group/other writable (mode %o)", path, info.Mode().Perm()))
	}
	if info.Size() > maxTrustedFileBytes {
		return fail(invalidErrorf("%s exceeds %d bytes", path, maxTrustedFileBytes))
	}
	return f, info, nil
}

// ReadTrustedFile opens path without following symlinks, verifies the opened
// file is a regular trusted file (root-owned or owned by the effective uid,
// not group/other writable, at most 256 KiB) and returns its bytes read from
// that same descriptor.
func ReadTrustedFile(path string) ([]byte, error) {
	f, _, err := openTrustedFile(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxTrustedFileBytes+1))
	if err != nil {
		return nil, invalidError(err)
	}
	if len(data) > maxTrustedFileBytes {
		return nil, invalidErrorf("%s exceeds %d bytes", path, maxTrustedFileBytes)
	}
	return data, nil
}

// CheckFileTrust verifies an adapter file's ownership and mode. When running
// as root the file must be root-owned; otherwise it may be root-owned or owned
// by the effective uid. Group/other writable files and symlinks are rejected.
func CheckFileTrust(path string) error {
	f, _, err := openTrustedFile(path)
	if err != nil {
		return err
	}
	return f.Close()
}

// AdapterPath returns the canonical adapter file path for (game, server).
func AdapterPath(dir, gameID, serverID string) string {
	return filepath.Join(dir, gameID+"."+serverID+".toml")
}

// LoadAdapter loads and validates the adapter for (game, server) from dir.
// Untrusted files wrap ErrAdapterUntrusted, invalid files wrap
// ErrAdapterInvalid, and missing files wrap fs.ErrNotExist.
func LoadAdapter(dir, gameID, serverID string) (*Adapter, error) {
	if !ValidGameID(gameID) || !ValidServerID(serverID) {
		return nil, invalidErrorf("adapter: invalid ids")
	}
	path := AdapterPath(dir, gameID, serverID)
	data, err := ReadTrustedFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, ErrAdapterUntrusted) || errors.Is(err, ErrAdapterInvalid) {
			return nil, err
		}
		return nil, invalidError(err)
	}
	a, err := ParseAdapter(data, path)
	if err != nil {
		return nil, err
	}
	if a.GameID != gameID || a.ServerID != serverID {
		return nil, invalidErrorf("adapter: %s declares %s/%s, expected %s/%s",
			path, a.GameID, a.ServerID, gameID, serverID)
	}
	return a, nil
}

// LoadAdapterSyntax loads and validates an adapter for the service process:
// file trust and TOML syntax are checked, but configured host command paths are
// not required to exist in this process's filesystem. The helper still checks
// commands with LoadAdapter before executing anything.
func LoadAdapterSyntax(dir, gameID, serverID string) (*Adapter, error) {
	if !ValidGameID(gameID) || !ValidServerID(serverID) {
		return nil, invalidErrorf("adapter: invalid ids")
	}
	path := AdapterPath(dir, gameID, serverID)
	data, err := ReadTrustedFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, ErrAdapterUntrusted) || errors.Is(err, ErrAdapterInvalid) {
			return nil, err
		}
		return nil, invalidError(err)
	}
	a, err := ParseAdapterSyntax(data, path)
	if err != nil {
		return nil, err
	}
	if a.GameID != gameID || a.ServerID != serverID {
		return nil, invalidErrorf("adapter: %s declares %s/%s, expected %s/%s",
			path, a.GameID, a.ServerID, gameID, serverID)
	}
	return a, nil
}

// LoadDir loads every valid adapter TOML in dir. Invalid files are skipped
// and reported in the returned errors slice; a missing directory yields an
// empty map and nil error.
func LoadDir(dir string) (map[AdapterKey]*Adapter, []error) {
	out := map[AdapterKey]*Adapter{}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return out, nil
		}
		return out, []error{err}
	}
	var errs []error
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".toml") {
			continue
		}
		names = append(names, e.Name())
	}
	sort.Strings(names)
	for _, name := range names {
		path := filepath.Join(dir, name)
		data, err := ReadTrustedFile(path)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		a, err := ParseAdapter(data, path)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", path, err))
			continue
		}
		out[AdapterKey{GameID: a.GameID, ServerID: a.ServerID}] = a
	}
	return out, errs
}

// AdapterSummary is the normalized summary printed by `adapter add`.
type AdapterSummary struct {
	GameID        string                 `json:"game_id"`
	ServerID      string                 `json:"server_id"`
	File          string                 `json:"file"`
	Probe         bool                   `json:"probe"`
	Hold          bool                   `json:"hold"`
	WritablePaths []string               `json:"writable_paths"`
	Actions       map[string]ActionBrief `json:"actions"`
	Capabilities  Capabilities           `json:"capabilities"`
}

// ActionBrief is the normalized form of an action in a summary.
type ActionBrief struct {
	Timeout           string `json:"timeout"`
	NeedsHold         bool   `json:"needs_hold"`
	NeedsDrained      bool   `json:"needs_drained"`
	AllowForce        bool   `json:"allow_force"`
	RequiresNoPending bool   `json:"requires_no_pending"`
}

// Summary returns a normalized summary of the adapter.
func (a *Adapter) Summary() AdapterSummary {
	acts := make(map[string]ActionBrief, len(a.Actions))
	for name, act := range a.Actions {
		acts[name] = ActionBrief{
			Timeout:           act.Timeout.String(),
			NeedsHold:         act.NeedsHold,
			NeedsDrained:      act.NeedsDrained,
			AllowForce:        act.AllowForce,
			RequiresNoPending: act.RequiresNoPending,
		}
	}
	wp := append([]string(nil), a.WritablePaths...)
	if wp == nil {
		wp = []string{}
	}
	return AdapterSummary{
		GameID:        a.GameID,
		ServerID:      a.ServerID,
		File:          a.File,
		Probe:         len(a.Probe) > 0,
		Hold:          a.HoldCapable(),
		WritablePaths: wp,
		Actions:       acts,
		Capabilities:  a.Capabilities(),
	}
}

// NormalizeTOML renders the adapter as normalized TOML.
func (a *Adapter) NormalizeTOML() ([]byte, error) {
	raw := rawAdapterFile{
		Adapter: rawAdapter{
			GameID:        a.GameID,
			ServerID:      a.ServerID,
			Probe:         a.Probe,
			HoldFile:      a.HoldFile,
			NativeLock:    a.NativeLock,
			WritablePaths: a.WritablePaths,
		},
		Actions: map[string]rawAction{},
	}
	for name, act := range a.Actions {
		raw.Actions[name] = rawAction{
			Argv:              act.Argv,
			Timeout:           act.Timeout.String(),
			NeedsHold:         act.NeedsHold,
			NeedsDrained:      act.NeedsDrained,
			AllowForce:        act.AllowForce,
			RequiresNoPending: act.RequiresNoPending,
		}
	}
	var buf bytes.Buffer
	enc := toml.NewEncoder(&buf)
	if err := enc.Encode(raw); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// RegisterAdapter validates a source TOML file and atomically writes the
// normalized adapter to dir/<game>.<server>.toml, replacing any existing
// registration for the same ids.
func RegisterAdapter(dir, srcPath string) (*Adapter, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("adapter: adapters directory is required")
	}
	data, err := ReadTrustedFile(srcPath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, ErrAdapterUntrusted) || errors.Is(err, ErrAdapterInvalid) {
			return nil, err
		}
		return nil, invalidError(err)
	}
	a, err := ParseAdapter(data, srcPath)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("adapter: create %s: %w", dir, err)
	}
	out, err := a.NormalizeTOML()
	if err != nil {
		return nil, err
	}
	dest := AdapterPath(dir, a.GameID, a.ServerID)
	tmp, err := os.CreateTemp(dir, ".adapter-*.tmp")
	if err != nil {
		return nil, err
	}
	tmpName := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpName) }
	if err := tmp.Chmod(0o644); err != nil {
		tmp.Close()
		cleanup()
		return nil, err
	}
	if _, err := tmp.Write(out); err != nil {
		tmp.Close()
		cleanup()
		return nil, err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		cleanup()
		return nil, err
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return nil, err
	}
	if err := os.Rename(tmpName, dest); err != nil {
		cleanup()
		return nil, err
	}
	a.File = dest
	return a, nil
}

// RemoveAdapter removes the registered adapter for (game, server) from dir.
// The ids and existing file are validated with the same rules as LoadAdapter,
// so a missing registration wraps fs.ErrNotExist and an unsafe file is never
// removed.
func RemoveAdapter(dir, gameID, serverID string) (*Adapter, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("adapter: adapters directory is required")
	}
	a, err := LoadAdapter(dir, gameID, serverID)
	if err != nil {
		return nil, err
	}
	path := AdapterPath(dir, gameID, serverID)
	if err := os.Remove(path); err != nil {
		return nil, err
	}
	a.File = path
	return a, nil
}
