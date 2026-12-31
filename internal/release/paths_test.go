package release

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestPathsLayoutAndEnsure(t *testing.T) {
	root := filepath.Join(t.TempDir(), "data", "my-game.prod-1")
	p := NewPaths(root)
	if p.Root() != root {
		t.Fatalf("Root = %q", p.Root())
	}
	checks := map[string]string{
		p.Incoming():       filepath.Join(root, "incoming"),
		p.Releases():       filepath.Join(root, "releases"),
		p.Release(idA):     filepath.Join(root, "releases", idA),
		p.Server(idA):      filepath.Join(root, "releases", idA, "server"),
		p.Web(idA):         filepath.Join(root, "releases", idA, "web"),
		p.ReleaseJSON(idA): filepath.Join(root, "releases", idA, "release.json"),
		p.LiveWeb():        filepath.Join(root, "live", "web"),
		p.State():          filepath.Join(root, "state.json"),
		p.EnvFile():        filepath.Join(root, "release.env"),
	}
	if p.LiveWeb() == "" {
		t.Fatal("LiveWeb empty")
	}
	for got, want := range checks {
		if got != want {
			t.Errorf("path = %q, want %q", got, want)
		}
	}

	if err := p.EnsureLayout(); err != nil {
		t.Fatalf("EnsureLayout = %v", err)
	}
	modes := map[string]os.FileMode{
		root:                        0o755,
		p.Incoming():                0o700,
		p.Releases():                0o755,
		filepath.Join(root, "live"): 0o755,
	}
	for path, want := range modes {
		info, err := os.Lstat(path)
		if err != nil {
			t.Fatalf("lstat %s: %v", path, err)
		}
		if !info.IsDir() {
			t.Fatalf("%s is not a directory", path)
		}
		if info.Mode().Perm() != want {
			t.Errorf("%s mode = %o, want %o", path, info.Mode().Perm(), want)
		}
	}
	// Idempotent.
	if err := p.EnsureLayout(); err != nil {
		t.Fatalf("second EnsureLayout = %v", err)
	}
}

func TestEnsureLayoutRefusesSymlinkedDirs(t *testing.T) {
	for _, child := range []string{"root", "incoming", "releases", "live"} {
		t.Run(child, func(t *testing.T) {
			base := t.TempDir()
			root := filepath.Join(base, "root")
			other := filepath.Join(base, "other")
			if err := os.Mkdir(other, 0o755); err != nil {
				t.Fatal(err)
			}
			makeLink := func(path string) {
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(other, path); err != nil {
					t.Fatal(err)
				}
			}
			switch child {
			case "root":
				makeLink(root)
			case "incoming":
				if err := os.MkdirAll(root, 0o755); err != nil {
					t.Fatal(err)
				}
				makeLink(filepath.Join(root, "incoming"))
			case "releases":
				if err := os.MkdirAll(root, 0o755); err != nil {
					t.Fatal(err)
				}
				makeLink(filepath.Join(root, "releases"))
			case "live":
				if err := os.MkdirAll(root, 0o755); err != nil {
					t.Fatal(err)
				}
				makeLink(filepath.Join(root, "live"))
			}
			if err := NewPaths(root).EnsureLayout(); err == nil {
				t.Fatalf("EnsureLayout accepted symlinked %s", child)
			}
		})
	}
}

func TestEnsureLayoutRefusesRegularFile(t *testing.T) {
	root := filepath.Join(t.TempDir(), "root")
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "incoming"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := NewPaths(root).EnsureLayout(); err == nil {
		t.Fatal("EnsureLayout accepted regular file at incoming")
	}
}

func listDir(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

func TestWriteFileAtomic(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "file")
	if err := WriteFileAtomic(path, []byte("one"), 0o600); err != nil {
		t.Fatalf("WriteFileAtomic = %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %o", info.Mode().Perm())
	}
	data, _ := os.ReadFile(path)
	if string(data) != "one" {
		t.Fatalf("data = %q", data)
	}
	if err := WriteFileAtomic(path, []byte("two"), 0o644); err != nil {
		t.Fatalf("second WriteFileAtomic = %v", err)
	}
	data, _ = os.ReadFile(path)
	if string(data) != "two" {
		t.Fatalf("replaced data = %q", data)
	}
	info, _ = os.Stat(path)
	if info.Mode().Perm() != 0o644 {
		t.Fatalf("replaced mode = %o", info.Mode().Perm())
	}
	if names := listDir(t, dir); len(names) != 1 || names[0] != "file" {
		t.Fatalf("leftover temp files: %v", names)
	}
}

func TestWriteFileAtomicFailureLeavesNoTemp(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := WriteFileAtomic(target, []byte("x"), 0o644); err == nil {
		t.Fatal("WriteFileAtomic over a directory succeeded")
	}
	names := listDir(t, dir)
	if len(names) != 1 || names[0] != "target" {
		t.Fatalf("temp files left behind: %v", names)
	}
	if err := WriteFileAtomic(filepath.Join(dir, "missing", "file"), []byte("x"), 0o644); err == nil {
		t.Fatal("WriteFileAtomic in missing dir succeeded")
	}
}

func TestSwitchSymlink(t *testing.T) {
	dir := t.TempDir()
	link := filepath.Join(dir, "link")
	if err := SwitchSymlink("a", link); err != nil {
		t.Fatalf("SwitchSymlink(new) = %v", err)
	}
	target, err := os.Readlink(link)
	if err != nil || target != "a" {
		t.Fatalf("readlink = %q, %v", target, err)
	}
	if err := SwitchSymlink("b", link); err != nil {
		t.Fatalf("SwitchSymlink(replace) = %v", err)
	}
	target, err = os.Readlink(link)
	if err != nil || target != "b" {
		t.Fatalf("readlink after replace = %q, %v", target, err)
	}
	if names := listDir(t, dir); len(names) != 1 || names[0] != "link" {
		t.Fatalf("leftover temp files: %v", names)
	}

	if err := os.Mkdir(filepath.Join(dir, "adir"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := SwitchSymlink("x", filepath.Join(dir, "adir")); err == nil {
		t.Fatal("SwitchSymlink over directory succeeded")
	}
	names := listDir(t, dir)
	want := map[string]bool{"link": true, "adir": true}
	if len(names) != 2 || !want[names[0]] || !want[names[1]] {
		t.Fatalf("temp files left behind after failure: %v", names)
	}
}

func TestLiveWebAndEnv(t *testing.T) {
	p := NewPaths(t.TempDir())
	if err := p.EnsureLayout(); err != nil {
		t.Fatal(err)
	}
	id, err := ReadLiveWeb(p)
	if err != nil || id != "" {
		t.Fatalf("ReadLiveWeb(missing) = %q, %v", id, err)
	}
	envID, err := ReadEnvReleaseID(p)
	if err != nil || envID != "" {
		t.Fatalf("ReadEnvReleaseID(missing) = %q, %v", envID, err)
	}

	if err := SwitchLiveWeb(p, idA); err != nil {
		t.Fatalf("SwitchLiveWeb = %v", err)
	}
	target, err := os.Readlink(p.LiveWeb())
	if err != nil || target != "../releases/"+idA+"/web" {
		t.Fatalf("live web target = %q, %v", target, err)
	}
	id, err = ReadLiveWeb(p)
	if err != nil || id != idA {
		t.Fatalf("ReadLiveWeb = %q, %v", id, err)
	}
	if err := SwitchLiveWeb(p, idB); err != nil {
		t.Fatalf("SwitchLiveWeb(replace) = %v", err)
	}
	id, err = ReadLiveWeb(p)
	if err != nil || id != idB {
		t.Fatalf("ReadLiveWeb(replace) = %q, %v", id, err)
	}
	if err := RemoveLiveWeb(p); err != nil {
		t.Fatalf("RemoveLiveWeb = %v", err)
	}
	if _, err := os.Readlink(p.LiveWeb()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("live web still exists: %v", err)
	}
	if err := RemoveLiveWeb(p); err != nil {
		t.Fatalf("RemoveLiveWeb(missing) = %v", err)
	}
	if err := SwitchLiveWeb(p, "bad"); err == nil {
		t.Fatal("SwitchLiveWeb accepted bad id")
	}

	if err := WriteEnvReleaseID(p, idA); err != nil {
		t.Fatalf("WriteEnvReleaseID = %v", err)
	}
	data, err := os.ReadFile(p.EnvFile())
	if err != nil || string(data) != "GAME_RELEASE_ID="+idA+"\n" {
		t.Fatalf("env file = %q, %v", data, err)
	}
	info, _ := os.Stat(p.EnvFile())
	if info.Mode().Perm() != 0o644 {
		t.Fatalf("env mode = %o", info.Mode().Perm())
	}
	envID, err = ReadEnvReleaseID(p)
	if err != nil || envID != idA {
		t.Fatalf("ReadEnvReleaseID = %q, %v", envID, err)
	}
	if err := WriteEnvReleaseID(p, "bad"); err == nil {
		t.Fatal("WriteEnvReleaseID accepted bad id")
	}
	for _, bad := range []string{"", "GAME_RELEASE_ID=bad\n", "OTHER=x\n", "GAME_RELEASE_ID=" + idA + "\nextra\n"} {
		if err := os.WriteFile(p.EnvFile(), []byte(bad), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadEnvReleaseID(p); err == nil {
			t.Errorf("ReadEnvReleaseID accepted %q", bad)
		}
	}

	for _, bad := range []string{"../releases/bad/web", "../releases/" + idA, "/tmp/" + idA, "../releases/" + idA + "/web/x"} {
		if err := os.Remove(p.LiveWeb()); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		if err := os.Symlink(bad, p.LiveWeb()); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadLiveWeb(p); err == nil {
			t.Errorf("ReadLiveWeb accepted target %q", bad)
		}
	}
}

func TestEnsureLayoutIgnoresUmask(t *testing.T) {
	old := syscall.Umask(0o077)
	defer syscall.Umask(old)
	root := filepath.Join(t.TempDir(), "outer", "parent", "game")
	p := NewPaths(root)
	if err := p.EnsureLayout(); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]os.FileMode{
		filepath.Dir(filepath.Dir(root)): 0o755,
		filepath.Dir(root):               0o755,
		root:                             0o755,
		p.Releases():                     0o755,
		p.Incoming():                     0o700,
	} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != want {
			t.Errorf("%s mode = %o, want %o", path, got, want)
		}
	}
}
