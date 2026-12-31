package release

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// CreateSignalFile creates or replaces path as an empty 0644 regular file in a
// non-symlinked parent directory without following links in the parent.
func CreateSignalFile(path string) error {
	root, base, err := openSignalRoot(path)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := root.Remove(base); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("create signal file %s: remove old entry: %w", path, err)
	}
	f, err := root.OpenFile(base, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0o644)
	if err != nil {
		return fmt.Errorf("create signal file %s: %w", path, err)
	}
	if err := f.Chmod(0o644); err != nil {
		f.Close()
		return fmt.Errorf("create signal file %s: chmod: %w", path, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("create signal file %s: close: %w", path, err)
	}
	return nil
}

// TouchSignalFile updates the modification time of path through an existing
// non-symlink file descriptor, creating it if it does not exist.
func TouchSignalFile(path string) error {
	root, base, err := openSignalRoot(path)
	if err != nil {
		return err
	}
	defer root.Close()

	flags := os.O_WRONLY | syscall.O_NOFOLLOW | syscall.O_NONBLOCK | syscall.O_CLOEXEC
	f, err := root.OpenFile(base, flags, 0)
	if errors.Is(err, fs.ErrNotExist) {
		f, err = root.OpenFile(base, flags|os.O_CREATE|os.O_EXCL, 0o644)
		if err == nil {
			if chmodErr := f.Chmod(0o644); chmodErr != nil {
				f.Close()
				return fmt.Errorf("touch signal file %s: chmod: %w", path, chmodErr)
			}
		}
	}
	if err != nil {
		return fmt.Errorf("touch signal file %s: %w", path, err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("touch signal file %s: stat: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("touch signal file %s: not a regular file", path)
	}
	now := time.Now()
	tv := []syscall.Timeval{
		syscall.NsecToTimeval(now.UnixNano()),
		syscall.NsecToTimeval(now.UnixNano()),
	}
	if err := syscall.Futimes(int(f.Fd()), tv); err != nil {
		return fmt.Errorf("touch signal file %s: %w", path, err)
	}
	return nil
}

// RefreshSignalFile touches path when it is a regular file, creates it when it
// is missing, and replaces a symlink or other non-regular entry with a new
// regular file. A directory at path is an error.
func RefreshSignalFile(path string) error {
	root, base, err := openSignalRoot(path)
	if err != nil {
		return err
	}
	info, lerr := root.Lstat(base)
	root.Close()
	if lerr != nil {
		if errors.Is(lerr, fs.ErrNotExist) {
			return CreateSignalFile(path)
		}
		return fmt.Errorf("refresh signal file %s: %w", path, lerr)
	}
	if info.IsDir() {
		return fmt.Errorf("refresh signal file %s: is a directory", path)
	}
	if info.Mode().IsRegular() {
		return TouchSignalFile(path)
	}
	return CreateSignalFile(path)
}

// checkSignalPath reports an error when something at path could not be removed
// as a signal file: a directory, or an entry in an unusable parent folder. An
// empty or missing path is fine.
func checkSignalPath(path string) error {
	if path == "" {
		return nil
	}
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("signal file %s: %w", path, err)
	}
	if info.IsDir() {
		return fmt.Errorf("signal file %s: is a directory", path)
	}
	root, _, err := openSignalRoot(path)
	if err != nil {
		return err
	}
	return root.Close()
}

// RemoveSignalFile unlinks path without following links. A missing file is
// treated as already removed.
func RemoveSignalFile(path string) error {
	root, base, err := openSignalRoot(path)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := root.Remove(base); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove signal file %s: %w", path, err)
	}
	return nil
}

func openSignalRoot(path string) (*os.Root, string, error) {
	if path == "" {
		return nil, "", errors.New("signal file: empty path")
	}
	parent := filepath.Dir(path)
	base := filepath.Base(path)
	if base == "." || base == ".." || base == string(filepath.Separator) {
		return nil, "", fmt.Errorf("signal file %s: invalid file name", path)
	}
	info, err := os.Lstat(parent)
	if err != nil {
		return nil, "", fmt.Errorf("signal file %s: parent: %w", path, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, "", fmt.Errorf("signal file %s: parent is a symlink", path)
	}
	if !info.IsDir() {
		return nil, "", fmt.Errorf("signal file %s: parent is not a directory", path)
	}
	root, err := os.OpenRoot(parent)
	if err != nil {
		return nil, "", fmt.Errorf("signal file %s: open parent: %w", path, err)
	}
	opened, err := root.Stat(".")
	if err != nil {
		root.Close()
		return nil, "", fmt.Errorf("signal file %s: stat parent: %w", path, err)
	}
	if !os.SameFile(info, opened) {
		root.Close()
		return nil, "", fmt.Errorf("signal file %s: parent changed", path)
	}
	return root, base, nil
}
