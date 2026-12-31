package release

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestSignalFileCreateTouchRemove(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "drain")

	if err := CreateSignalFile(path); err != nil {
		t.Fatalf("CreateSignalFile: %v", err)
	}
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0o644 || info.Size() != 0 {
		t.Fatalf("created signal file mode=%v size=%d", info.Mode(), info.Size())
	}

	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	if err := TouchSignalFile(path); err != nil {
		t.Fatalf("TouchSignalFile: %v", err)
	}
	info, err = os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !info.ModTime().After(old) {
		t.Fatalf("touch did not update mtime: %v", info.ModTime())
	}

	if err := RemoveSignalFile(path); err != nil {
		t.Fatalf("RemoveSignalFile: %v", err)
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("signal file still exists: %v", err)
	}
	if err := RemoveSignalFile(path); err != nil {
		t.Fatalf("RemoveSignalFile missing: %v", err)
	}
}

func TestSignalFilePlantedLinks(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, []byte("keep me"), 0o644); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(target, old, old); err != nil {
		t.Fatal(err)
	}
	targetInfo, err := os.Lstat(target)
	if err != nil {
		t.Fatal(err)
	}

	link := filepath.Join(dir, "drain")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}

	// Touch refuses the link and leaves the target timestamp alone.
	if err := TouchSignalFile(link); err == nil {
		t.Fatal("TouchSignalFile followed a planted symlink")
	}
	info, err := os.Lstat(target)
	if err != nil {
		t.Fatal(err)
	}
	if !info.ModTime().Equal(targetInfo.ModTime()) {
		t.Fatalf("touch changed target mtime: %v -> %v", targetInfo.ModTime(), info.ModTime())
	}

	// Create replaces the link with a regular file without touching the target.
	if err := CreateSignalFile(link); err != nil {
		t.Fatalf("CreateSignalFile over link: %v", err)
	}
	linkInfo, err := os.Lstat(link)
	if err != nil {
		t.Fatal(err)
	}
	if linkInfo.Mode()&os.ModeSymlink != 0 || !linkInfo.Mode().IsRegular() {
		t.Fatalf("created entry is not regular: %v", linkInfo.Mode())
	}
	data, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "keep me" {
		t.Fatalf("target changed: %q", data)
	}

	// Remove unlinks a planted link, not its target.
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if err := RemoveSignalFile(link); err != nil {
		t.Fatalf("RemoveSignalFile over link: %v", err)
	}
	if _, err := os.Lstat(link); !os.IsNotExist(err) {
		t.Fatalf("link still exists: %v", err)
	}
	if _, err := os.Stat(target); err != nil {
		t.Fatalf("remove affected the target: %v", err)
	}
}

func TestSignalFileRefusesSymlinkParent(t *testing.T) {
	realDir := t.TempDir()
	linkParent := filepath.Join(t.TempDir(), "linkdir")
	if err := os.Symlink(realDir, linkParent); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(linkParent, "drain")
	for name, fn := range map[string]func(string) error{
		"create": CreateSignalFile,
		"touch":  TouchSignalFile,
		"remove": RemoveSignalFile,
	} {
		err := fn(path)
		if err == nil || !strings.Contains(err.Error(), "symlink") {
			t.Fatalf("%s through symlink parent = %v", name, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(realDir, "drain")); !os.IsNotExist(err) {
		t.Fatalf("operation created file through symlink parent: %v", err)
	}
}

func TestTouchSignalFileCreatesAndRefusesFifo(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "touch-me")
	if err := TouchSignalFile(path); err != nil {
		t.Fatalf("TouchSignalFile create: %v", err)
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o644 {
		t.Fatalf("created file = %v, %v", info, err)
	}
	fifo := filepath.Join(dir, "fifo")
	if err := syscall.Mkfifo(fifo, 0o644); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	if err := TouchSignalFile(fifo); err == nil {
		t.Fatal("TouchSignalFile touched a fifo")
	}
}
