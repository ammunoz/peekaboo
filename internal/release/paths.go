package release

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// Paths derives the release layout paths from a root directory.
type Paths struct {
	root string
}

// NewPaths returns the layout paths under root.
func NewPaths(root string) Paths {
	return Paths{root: root}
}

// Root returns the configured root directory.
func (p Paths) Root() string { return p.root }

// Incoming returns the temporary upload directory.
func (p Paths) Incoming() string { return filepath.Join(p.root, "incoming") }

// Releases returns the directory holding staged releases.
func (p Paths) Releases() string { return filepath.Join(p.root, "releases") }

// Release returns the directory for one release.
func (p Paths) Release(id string) string { return filepath.Join(p.Releases(), id) }

// Server returns the server directory for one release.
func (p Paths) Server(id string) string { return filepath.Join(p.Release(id), "server") }

// Web returns the web directory for one release.
func (p Paths) Web(id string) string { return filepath.Join(p.Release(id), "web") }

// ReleaseJSON returns the release manifest path for one release.
func (p Paths) ReleaseJSON(id string) string { return filepath.Join(p.Release(id), "release.json") }

// LiveWeb returns the live web symlink path.
func (p Paths) LiveWeb() string { return filepath.Join(p.root, "live", "web") }

// State returns the state.json path.
func (p Paths) State() string { return filepath.Join(p.root, "state.json") }

// EnvFile returns the Compose environment file path.
func (p Paths) EnvFile() string { return filepath.Join(p.root, "release.env") }

// EnsureLayout creates root, incoming, releases and live with their fixed
// modes, refusing symlinked managed directories.
func (p Paths) EnsureLayout() error {
	if p.root == "" {
		return fmt.Errorf("release layout: empty root")
	}
	if err := mkdirParents(filepath.Dir(p.root)); err != nil {
		return err
	}
	dirs := []struct {
		path string
		mode os.FileMode
	}{
		{p.root, 0o755},
		{p.Incoming(), 0o700},
		{p.Releases(), 0o755},
		{filepath.Join(p.root, "live"), 0o755},
	}
	for _, d := range dirs {
		if err := ensureDirNoLink(d.path, d.mode); err != nil {
			return err
		}
	}
	return nil
}

// mkdirParents creates missing ancestors as 0755 whatever the umask is: the web
// server must be able to reach the releases. Existing directories are kept.
func mkdirParents(dir string) error {
	if _, err := os.Stat(dir); err == nil {
		return nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("release layout: stat %s: %w", dir, err)
	}
	if err := mkdirParents(filepath.Dir(dir)); err != nil {
		return err
	}
	return ensureDirNoLink(dir, 0o755)
}

func ensureDirNoLink(path string, mode os.FileMode) error {
	if err := os.Mkdir(path, mode); err != nil {
		if !errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("release layout: create %s: %w", path, err)
		}
	}
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("release layout: stat %s: %w", path, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("release layout: %s is a symlink", path)
	}
	if !info.IsDir() {
		return fmt.Errorf("release layout: %s is not a directory", path)
	}
	if info.Mode().Perm() != mode {
		if err := os.Chmod(path, mode); err != nil {
			return fmt.Errorf("release layout: chmod %s: %w", path, err)
		}
	}
	return nil
}
