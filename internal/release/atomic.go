package release

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// WriteFileAtomic writes data to path with mode using a temp file in the same
// directory, fsync, rename, and a directory fsync.
func WriteFileAtomic(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	base := filepath.Base(path)
	f, err := os.CreateTemp(dir, "."+base+".tmp-*")
	if err != nil {
		return fmt.Errorf("atomic write %s: %w", path, err)
	}
	tmp := f.Name()
	ok := false
	defer func() {
		if !ok {
			_ = f.Close()
			_ = os.Remove(tmp)
		}
	}()
	if err := f.Chmod(mode); err != nil {
		return fmt.Errorf("atomic write %s: chmod: %w", path, err)
	}
	if _, err := f.Write(data); err != nil {
		return fmt.Errorf("atomic write %s: %w", path, err)
	}
	if err := f.Sync(); err != nil {
		return fmt.Errorf("atomic write %s: fsync: %w", path, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("atomic write %s: close: %w", path, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("atomic write %s: rename: %w", path, err)
	}
	ok = true
	if err := syncDir(dir); err != nil {
		return fmt.Errorf("atomic write %s: %w", path, err)
	}
	return nil
}

// SwitchSymlink atomically points link at target, creating or replacing it.
func SwitchSymlink(target, link string) error {
	dir := filepath.Dir(link)
	base := filepath.Base(link)
	var tmp string
	for {
		suffix, err := randomSuffix()
		if err != nil {
			return fmt.Errorf("switch symlink %s: %w", link, err)
		}
		tmp = filepath.Join(dir, "."+base+".tmp-"+suffix)
		if err := os.Symlink(target, tmp); err == nil {
			break
		} else if errors.Is(err, fs.ErrExist) {
			continue
		} else {
			return fmt.Errorf("switch symlink %s: %w", link, err)
		}
	}
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(tmp)
		}
	}()
	if err := os.Rename(tmp, link); err != nil {
		return fmt.Errorf("switch symlink %s: %w", link, err)
	}
	ok = true
	if err := syncDir(dir); err != nil {
		return fmt.Errorf("switch symlink %s: %w", link, err)
	}
	return nil
}

func randomSuffix() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

func syncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("open dir %s: %w", dir, err)
	}
	defer f.Close()
	if err := f.Sync(); err != nil {
		return fmt.Errorf("fsync dir %s: %w", dir, err)
	}
	return nil
}

// ReadEnvReleaseID reads GAME_RELEASE_ID from release.env. A missing file
// returns "", nil; malformed contents are an error.
func ReadEnvReleaseID(p Paths) (string, error) {
	data, err := os.ReadFile(p.EnvFile())
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", nil
		}
		return "", fmt.Errorf("read release.env: %w", err)
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if len(lines) != 1 {
		return "", fmt.Errorf("release.env: expected one line")
	}
	const prefix = "GAME_RELEASE_ID="
	if !strings.HasPrefix(lines[0], prefix) {
		return "", fmt.Errorf("release.env: missing GAME_RELEASE_ID")
	}
	id := strings.TrimPrefix(lines[0], prefix)
	if !ValidReleaseID(id) {
		return "", fmt.Errorf("release.env: invalid release id %q", id)
	}
	return id, nil
}

// WriteEnvReleaseID atomically writes GAME_RELEASE_ID=<id> to release.env.
func WriteEnvReleaseID(p Paths, id string) error {
	if !ValidReleaseID(id) {
		return fmt.Errorf("release.env: invalid release id %q", id)
	}
	data := []byte("GAME_RELEASE_ID=" + id + "\n")
	if err := WriteFileAtomic(p.EnvFile(), data, 0o644); err != nil {
		return fmt.Errorf("write release.env: %w", err)
	}
	return nil
}

// ReadLiveWeb returns the release id the live web symlink points at. A missing
// link returns "", nil; an unexpected target is an error.
func ReadLiveWeb(p Paths) (string, error) {
	target, err := os.Readlink(p.LiveWeb())
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", nil
		}
		return "", fmt.Errorf("read live web link: %w", err)
	}
	const prefix = "../releases/"
	const suffix = "/web"
	if !strings.HasPrefix(target, prefix) || !strings.HasSuffix(target, suffix) {
		return "", fmt.Errorf("live web link has unexpected target %q", target)
	}
	id := strings.TrimSuffix(strings.TrimPrefix(target, prefix), suffix)
	if !ValidReleaseID(id) || strings.Contains(id, "/") {
		return "", fmt.Errorf("live web link has invalid release id %q", id)
	}
	return id, nil
}

// SwitchLiveWeb atomically points the live web link at one release.
func SwitchLiveWeb(p Paths, id string) error {
	if !ValidReleaseID(id) {
		return fmt.Errorf("live web: invalid release id %q", id)
	}
	link := p.LiveWeb()
	if err := ensureDirNoLink(filepath.Dir(link), 0o755); err != nil {
		return fmt.Errorf("live web: %w", err)
	}
	if err := SwitchSymlink("../releases/"+id+"/web", link); err != nil {
		return fmt.Errorf("live web: %w", err)
	}
	return nil
}

// RemoveLiveWeb removes the live web symlink if present.
func RemoveLiveWeb(p Paths) error {
	link := p.LiveWeb()
	err := os.Remove(link)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove live web link: %w", err)
	}
	if err == nil {
		if err := syncDir(filepath.Dir(link)); err != nil {
			return fmt.Errorf("remove live web link: %w", err)
		}
	}
	return nil
}
