package release

import (
	"archive/tar"
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"
)

func packTestDirs(t *testing.T) (string, string) {
	t.Helper()
	base := t.TempDir()
	server := filepath.Join(base, "server")
	web := filepath.Join(base, "web")
	for _, d := range []string{filepath.Join(server, "sub"), web} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{
		filepath.Join(server, "game"):        "game binary",
		filepath.Join(server, "sub", "data"): "data",
		filepath.Join(web, "index.html"):     "<html>",
	}
	for p, body := range files {
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Different timestamps must not affect the archive.
	old := time.Date(2001, 2, 3, 4, 5, 6, 0, time.UTC)
	if err := os.Chtimes(filepath.Join(server, "game"), old, old); err != nil {
		t.Fatal(err)
	}
	return server, web
}

func TestPackDeterministic(t *testing.T) {
	server, web := packTestDirs(t)
	pack := func(gzip bool) []byte {
		var buf bytes.Buffer
		err := Pack(PackOptions{
			ServerDir: server,
			WebDir:    web,
			Commit:    "abcdef0123456789",
			Metadata:  "release note",
			Out:       &buf,
			Gzip:      gzip,
		})
		if err != nil {
			t.Fatalf("Pack(gzip=%v) = %v", gzip, err)
		}
		return buf.Bytes()
	}
	plain1 := pack(false)
	plain2 := pack(false)
	if !bytes.Equal(plain1, plain2) {
		t.Fatal("plain pack is not deterministic")
	}
	gz1 := pack(true)
	gz2 := pack(true)
	if !bytes.Equal(gz1, gz2) {
		t.Fatal("gzip pack is not deterministic")
	}
	if bytes.Equal(plain1, gz1) {
		t.Fatal("gzip pack is identical to plain pack")
	}

	tr := tar.NewReader(bytes.NewReader(plain1))
	var names []string
	var manifest Manifest
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, h.Name)
		if h.ModTime.Unix() != 0 {
			t.Errorf("%s ModTime = %v, want epoch", h.Name, h.ModTime)
		}
		if h.Uid != 0 || h.Gid != 0 || h.Uname != "" || h.Gname != "" {
			t.Errorf("%s owner = %d/%d %q/%q", h.Name, h.Uid, h.Gid, h.Uname, h.Gname)
		}
		wantMode := int64(0o644)
		if h.Typeflag == tar.TypeDir || strings.HasPrefix(h.Name, "server/") {
			wantMode = 0o755
		}
		if h.Mode != wantMode {
			t.Errorf("%s mode = %o, want %o", h.Name, h.Mode, wantMode)
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		if h.Name == archiveManifestName {
			if h.Typeflag != tar.TypeReg || h.Mode != 0o644 {
				t.Errorf("manifest header = type %d mode %o", h.Typeflag, h.Mode)
			}
			m, err := ParseManifest(body)
			if err != nil {
				t.Fatalf("packed manifest invalid: %v", err)
			}
			manifest = *m
		}
	}
	wantNames := []string{
		archiveManifestName,
		"server",
		"server/game",
		"server/sub",
		"server/sub/data",
		"web",
		"web/index.html",
	}
	if !reflect.DeepEqual(names, wantNames) {
		t.Fatalf("entries = %v, want %v", names, wantNames)
	}
	if manifest.Schema != 1 || manifest.Commit != "abcdef0123456789" || manifest.Metadata != "release note" {
		t.Fatalf("manifest = %+v", manifest)
	}
	wantFiles := map[string]string{
		"server/game":     archiveTestSHA("game binary"),
		"server/sub/data": archiveTestSHA("data"),
		"web/index.html":  archiveTestSHA("<html>"),
	}
	if !reflect.DeepEqual(manifest.Files, wantFiles) {
		t.Fatalf("manifest files = %+v", manifest.Files)
	}
}

func TestPackDefaultsAndNoWeb(t *testing.T) {
	server, _ := packTestDirs(t)
	var buf bytes.Buffer
	if err := Pack(PackOptions{ServerDir: server, Out: &buf}); err != nil {
		t.Fatalf("Pack = %v", err)
	}
	tr := tar.NewReader(&buf)
	h, err := tr.Next()
	if err != nil {
		t.Fatal(err)
	}
	if h.Name != archiveManifestName {
		t.Fatalf("first entry = %q", h.Name)
	}
	data, err := io.ReadAll(tr)
	if err != nil {
		t.Fatal(err)
	}
	m, err := ParseManifest(data)
	if err != nil {
		t.Fatal(err)
	}
	if m.Commit != "unknown" || m.Metadata != "" {
		t.Fatalf("manifest = %+v", m)
	}
	for _, name := range []string{"server/sub/data", "server/game"} {
		if _, ok := m.Files[name]; !ok {
			t.Errorf("missing %s", name)
		}
	}
	for name := range m.Files {
		if strings.HasPrefix(name, "web/") {
			t.Errorf("unexpected web file %s", name)
		}
	}
}

func TestPackRejects(t *testing.T) {
	t.Run("missing server", func(t *testing.T) {
		var buf bytes.Buffer
		if err := Pack(PackOptions{ServerDir: filepath.Join(t.TempDir(), "missing"), Out: &buf}); err == nil {
			t.Fatal("Pack accepted missing server dir")
		}
	})
	t.Run("empty server", func(t *testing.T) {
		dir := t.TempDir()
		var buf bytes.Buffer
		if err := Pack(PackOptions{ServerDir: dir, Out: &buf}); err == nil {
			t.Fatal("Pack accepted empty server dir")
		}
	})
	t.Run("nil out", func(t *testing.T) {
		server, _ := packTestDirs(t)
		if err := Pack(PackOptions{ServerDir: server}); err == nil {
			t.Fatal("Pack accepted nil output")
		}
	})
	t.Run("symlink server", func(t *testing.T) {
		server, _ := packTestDirs(t)
		if err := os.Symlink("game", filepath.Join(server, "link")); err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		if err := Pack(PackOptions{ServerDir: server, Out: &buf}); err == nil {
			t.Fatal("Pack accepted symlink")
		}
	})
	t.Run("symlink dock", func(t *testing.T) {
		server, _ := packTestDirs(t)
		if err := os.Symlink("/etc", filepath.Join(server, "etc")); err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		if err := Pack(PackOptions{ServerDir: server, Out: &buf}); err == nil {
			t.Fatal("Pack accepted symlinked directory")
		}
	})
	t.Run("fifo", func(t *testing.T) {
		server, _ := packTestDirs(t)
		if err := syscall.Mkfifo(filepath.Join(server, "pipe"), 0o600); err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		if err := Pack(PackOptions{ServerDir: server, Out: &buf}); err == nil {
			t.Fatal("Pack accepted fifo")
		}
	})
	t.Run("invalid filename", func(t *testing.T) {
		server, _ := packTestDirs(t)
		if err := os.WriteFile(filepath.Join(server, "bad name"), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		if err := Pack(PackOptions{ServerDir: server, Out: &buf}); err == nil {
			t.Fatal("Pack accepted invalid filename")
		}
	})
	t.Run("invalid metadata", func(t *testing.T) {
		server, _ := packTestDirs(t)
		var buf bytes.Buffer
		err := Pack(PackOptions{ServerDir: server, Metadata: "line\nbreak", Out: &buf})
		if err == nil || !errors.Is(err, ErrRejected) {
			t.Fatalf("Pack invalid metadata = %v", err)
		}
	})
	t.Run("invalid commit", func(t *testing.T) {
		server, _ := packTestDirs(t)
		var buf bytes.Buffer
		err := Pack(PackOptions{ServerDir: server, Commit: "xyz", Out: &buf})
		if err == nil || !errors.Is(err, ErrRejected) {
			t.Fatalf("Pack invalid commit = %v", err)
		}
	})
}

func TestPackRejectsNamesDifferingOnlyInCase(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"Game", "game"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 2 {
		t.Skip("file system ignores case")
	}
	if err := Pack(PackOptions{ServerDir: dir, Out: io.Discard}); err == nil {
		t.Fatal("Pack accepted names differing only in case")
	}
}
