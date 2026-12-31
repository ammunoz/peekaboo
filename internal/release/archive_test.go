package release

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"
)

func archiveTestSHA(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func archiveTestManifestMap(files map[string]string) map[string]any {
	hashes := make(map[string]string, len(files))
	for name, body := range files {
		hashes[name] = archiveTestSHA(body)
	}
	return map[string]any{
		"schema":   1,
		"commit":   "abc1234",
		"metadata": "test metadata",
		"files":    hashes,
	}
}

func archiveTestManifestBytes(t *testing.T, files map[string]string) []byte {
	t.Helper()
	data, err := json.Marshal(archiveTestManifestMap(files))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestParseManifestValid(t *testing.T) {
	files := map[string]string{
		"server/game":    "a",
		"server/sub/x":   "b",
		"web/index.html": "c",
	}
	data := archiveTestManifestBytes(t, files)
	m, err := ParseManifest(data)
	if err != nil {
		t.Fatalf("ParseManifest = %v", err)
	}
	if m.Schema != 1 || m.Commit != "abc1234" || m.Metadata != "test metadata" {
		t.Fatalf("manifest = %+v", m)
	}
	if !reflect.DeepEqual(m.Files, map[string]string{
		"server/game":    archiveTestSHA("a"),
		"server/sub/x":   archiveTestSHA("b"),
		"web/index.html": archiveTestSHA("c"),
	}) {
		t.Fatalf("files = %+v", m.Files)
	}

	// "unknown" commit, uppercase hex commit of each allowed length boundary.
	for _, commit := range []string{"unknown", "abcdef0", strings.Repeat("A", 64)} {
		raw := strings.Replace(string(data), `"abc1234"`, `"`+commit+`"`, 1)
		if _, err := ParseManifest([]byte(raw)); err != nil {
			t.Errorf("commit %q rejected: %v", commit, err)
		}
	}
	// Deepest allowed path and every allowed character.
	deepPath := "server/a.b_c-D/1/2/3/4/5/6"
	data2, _ := json.Marshal(map[string]any{
		"schema": 1, "commit": "unknown", "metadata": "", "files": map[string]string{deepPath: archiveTestSHA("x")},
	})
	if _, err := ParseManifest(data2); err != nil {
		t.Errorf("deep valid path rejected: %v", err)
	}
}

func TestParseManifestRejects(t *testing.T) {
	valid := func() map[string]any { return archiveTestManifestMap(map[string]string{"server/game": "x"}) }
	encode := func(m map[string]any) []byte {
		b, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	tests := []struct {
		name string
		data func() []byte
	}{
		{"empty", func() []byte { return nil }},
		{"not json", func() []byte { return []byte("nope") }},
		{"not object", func() []byte { return []byte("[]") }},
		{"null", func() []byte { return []byte("null") }},
		{"invalid utf8", func() []byte { return append([]byte(`{"schema":1,"commit":"unknown","metadata":"`), 0xff, '"') }},
		{"trailing data", func() []byte { return append(encode(valid()), []byte(" {}")...) }},
		{"unknown key", func() []byte { m := valid(); m["extra"] = 1; return encode(m) }},
		{"missing schema", func() []byte { m := valid(); delete(m, "schema"); return encode(m) }},
		{"missing commit", func() []byte { m := valid(); delete(m, "commit"); return encode(m) }},
		{"missing metadata", func() []byte { m := valid(); delete(m, "metadata"); return encode(m) }},
		{"missing files", func() []byte { m := valid(); delete(m, "files"); return encode(m) }},
		{"duplicate top key", func() []byte {
			b := encode(valid())
			return bytes.Replace(b, []byte(`"schema":1`), []byte(`"schema":1,"schema":1`), 1)
		}},
		{"duplicate files key", func() []byte {
			b := encode(valid())
			return bytes.Replace(b, []byte(`"metadata"`), []byte(`"metadata":"x","metadata"`), 1)
		}},
		{"schema zero", func() []byte { m := valid(); m["schema"] = 0; return encode(m) }},
		{"schema two", func() []byte { m := valid(); m["schema"] = 2; return encode(m) }},
		{"schema fractional", func() []byte {
			b := encode(valid())
			return bytes.Replace(b, []byte(`"schema":1`), []byte(`"schema":1.0`), 1)
		}},
		{"schema string", func() []byte { m := valid(); m["schema"] = "1"; return encode(m) }},
		{"commit too short", func() []byte { m := valid(); m["commit"] = "abcdef"; return encode(m) }},
		{"commit too long", func() []byte { m := valid(); m["commit"] = strings.Repeat("a", 65); return encode(m) }},
		{"commit non hex", func() []byte { m := valid(); m["commit"] = "zzzzzzz"; return encode(m) }},
		{"commit empty", func() []byte { m := valid(); m["commit"] = ""; return encode(m) }},
		{"commit unknown case", func() []byte { m := valid(); m["commit"] = "Unknown"; return encode(m) }},
		{"commit not string", func() []byte { m := valid(); m["commit"] = 123; return encode(m) }},
		{"metadata too long", func() []byte { m := valid(); m["metadata"] = strings.Repeat("a", 1025); return encode(m) }},
		{"metadata newline", func() []byte { m := valid(); m["metadata"] = "a\nb"; return encode(m) }},
		{"metadata tab", func() []byte { m := valid(); m["metadata"] = "a\tb"; return encode(m) }},
		{"metadata del", func() []byte { m := valid(); m["metadata"] = "a\x7fb"; return encode(m) }},
		{"metadata not string", func() []byte { m := valid(); m["metadata"] = nil; return encode(m) }},
		{"files not object", func() []byte { m := valid(); m["files"] = []string{}; return encode(m) }},
		{"files null", func() []byte { m := valid(); m["files"] = nil; return encode(m) }},
		{"file hash uppercase", func() []byte {
			m := valid()
			f := m["files"].(map[string]string)
			f["server/game"] = strings.ToUpper(f["server/game"])
			return encode(m)
		}},
		{"file hash short", func() []byte {
			m := valid()
			f := m["files"].(map[string]string)
			f["server/game"] = "abcd"
			return encode(m)
		}},
		{"file hash non hex", func() []byte {
			m := valid()
			f := m["files"].(map[string]string)
			f["server/game"] = strings.Repeat("g", 64)
			return encode(m)
		}},
		{"file hash not string", func() []byte {
			m := valid()
			m["files"] = map[string]any{"server/game": 1}
			return encode(m)
		}},
		{"duplicate files path", func() []byte {
			return []byte(`{"schema":1,"commit":"unknown","metadata":"","files":{"server/game":"` +
				archiveTestSHA("a") + `","server/game":"` + archiveTestSHA("a") + `"}}`)
		}},
		{"case duplicate files path", func() []byte {
			m := valid()
			f := m["files"].(map[string]string)
			f["server/GAME"] = f["server/game"]
			return encode(m)
		}},
		{"path absolute", func() []byte { return archiveTestManifestWithPath(t, "/server/game") }},
		{"path dotdot", func() []byte { return archiveTestManifestWithPath(t, "server/../game") }},
		{"path dot", func() []byte { return archiveTestManifestWithPath(t, "server/./game") }},
		{"path space", func() []byte { return archiveTestManifestWithPath(t, "server/my game") }},
		{"path trailing slash", func() []byte { return archiveTestManifestWithPath(t, "server/game/") }},
		{"path double slash", func() []byte { return archiveTestManifestWithPath(t, "server//game") }},
		{"path too deep", func() []byte {
			p := "server/a/b/c/d/e/f/g/h"
			return archiveTestManifestWithPath(t, p)
		}},
		{"path other top", func() []byte { return archiveTestManifestWithPath(t, "game") }},
		{"path release json", func() []byte { return archiveTestManifestWithPath(t, "release.json") }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseManifest(tc.data())
			if err == nil {
				t.Fatal("ParseManifest succeeded, want rejection")
			}
			if !errors.Is(err, ErrRejected) {
				t.Fatalf("error %v does not wrap ErrRejected", err)
			}
		})
	}
}

func archiveTestManifestWithPath(t *testing.T, p string) []byte {
	t.Helper()
	b, err := json.Marshal(map[string]any{
		"schema": 1, "commit": "unknown", "metadata": "",
		"files": map[string]string{p: archiveTestSHA("x")},
	})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

type archiveTestEntry struct {
	name     string
	typeflag byte
	body     []byte
	linkname string
}

func archiveTestTarBytes(t *testing.T, entries []archiveTestEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, e := range entries {
		tf := e.typeflag
		if tf == 0 {
			tf = tar.TypeReg
		}
		hdr := &tar.Header{
			Name:     e.name,
			Typeflag: tf,
			Mode:     0o644,
			Size:     int64(len(e.body)),
			ModTime:  time.Unix(0, 0).UTC(),
			Linkname: e.linkname,
			Uid:      0,
			Gid:      0,
		}
		if tf != tar.TypeReg && tf != tar.TypeRegA {
			hdr.Size = int64(len(e.body))
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("write header %q: %v", e.name, err)
		}
		if len(e.body) > 0 {
			if _, err := tw.Write(e.body); err != nil {
				t.Fatalf("write body %q: %v", e.name, err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func archiveTestGzipBytes(t *testing.T, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// archiveTestEntries builds a normal archive from files, with release.json
// first (or last when manifestLast is true).
func archiveTestEntries(files map[string]string, manifest []byte, manifestLast bool) []archiveTestEntry {
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	entries := make([]archiveTestEntry, 0, len(files)+1)
	if !manifestLast {
		entries = append(entries, archiveTestEntry{name: archiveManifestName, typeflag: tar.TypeReg, body: manifest})
	}
	for _, name := range names {
		entries = append(entries, archiveTestEntry{name: name, typeflag: tar.TypeReg, body: []byte(files[name])})
	}
	if manifestLast {
		entries = append(entries, archiveTestEntry{name: archiveManifestName, typeflag: tar.TypeReg, body: manifest})
	}
	return entries
}

func TestVerifyRelease(t *testing.T) {
	files := map[string]string{
		"server/game":    "bin",
		"web/index.html": "html",
	}
	mf := archiveTestManifestBytes(t, files)
	cfg := &Config{Web: true}
	p := NewPaths(filepath.Join(t.TempDir(), "root"))
	if err := p.EnsureLayout(); err != nil {
		t.Fatal(err)
	}
	id := idA
	writeRelease := func() {
		dir := p.Release(id)
		_ = os.RemoveAll(dir)
		if err := os.MkdirAll(filepath.Join(dir, "server"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(dir, "web"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, archiveManifestName), mf, 0o644); err != nil {
			t.Fatal(err)
		}
		for name, body := range files {
			if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(name)), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	writeRelease()
	if err := VerifyRelease(p, cfg, id); err != nil {
		t.Fatalf("VerifyRelease(good) = %v", err)
	}
	if err := VerifyRelease(p, cfg, "bad"); err == nil {
		t.Fatal("VerifyRelease accepted bad id")
	}
	if err := VerifyRelease(p, cfg, idC); err == nil {
		t.Fatal("VerifyRelease accepted missing release")
	}

	t.Run("web disabled", func(t *testing.T) {
		if err := VerifyRelease(p, &Config{Web: false}, id); err == nil {
			t.Fatal("VerifyRelease accepted web files with web=false")
		}
	})
	t.Run("web index required", func(t *testing.T) {
		writeRelease()
		if err := os.Remove(filepath.Join(p.Web(id), "index.html")); err != nil {
			t.Fatal(err)
		}
		if err := VerifyRelease(p, cfg, id); err == nil {
			t.Fatal("VerifyRelease accepted missing web/index.html")
		}
	})
	t.Run("changed file", func(t *testing.T) {
		writeRelease()
		if err := os.WriteFile(filepath.Join(p.Server(id), "game"), []byte("changed"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := VerifyRelease(p, cfg, id); err == nil {
			t.Fatal("VerifyRelease accepted changed file")
		}
	})
	t.Run("missing file", func(t *testing.T) {
		writeRelease()
		if err := os.Remove(filepath.Join(p.Server(id), "game")); err != nil {
			t.Fatal(err)
		}
		if err := VerifyRelease(p, cfg, id); err == nil {
			t.Fatal("VerifyRelease accepted missing file")
		}
	})
	t.Run("extra file", func(t *testing.T) {
		writeRelease()
		if err := os.WriteFile(filepath.Join(p.Server(id), "extra"), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := VerifyRelease(p, cfg, id); err == nil {
			t.Fatal("VerifyRelease accepted extra file")
		}
	})
	t.Run("symlink file", func(t *testing.T) {
		writeRelease()
		target := filepath.Join(p.Server(id), "game")
		if err := os.Remove(target); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(p.Web(id), "index.html"), target); err != nil {
			t.Fatal(err)
		}
		if err := VerifyRelease(p, cfg, id); err == nil {
			t.Fatal("VerifyRelease accepted symlink file")
		}
	})
	t.Run("symlink extra", func(t *testing.T) {
		writeRelease()
		if err := os.Symlink("/etc/passwd", filepath.Join(p.Server(id), "link")); err != nil {
			t.Fatal(err)
		}
		if err := VerifyRelease(p, cfg, id); err == nil {
			t.Fatal("VerifyRelease accepted symlink")
		}
	})
	t.Run("manifest symlink", func(t *testing.T) {
		writeRelease()
		mp := p.ReleaseJSON(id)
		if err := os.Remove(mp); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(p.Web(id), "index.html"), mp); err != nil {
			t.Fatal(err)
		}
		if err := VerifyRelease(p, cfg, id); err == nil {
			t.Fatal("VerifyRelease accepted symlink manifest")
		}
	})
	t.Run("missing manifest", func(t *testing.T) {
		writeRelease()
		if err := os.Remove(p.ReleaseJSON(id)); err != nil {
			t.Fatal(err)
		}
		if err := VerifyRelease(p, cfg, id); err == nil {
			t.Fatal("VerifyRelease accepted missing manifest")
		}
	})
	t.Run("bad manifest", func(t *testing.T) {
		writeRelease()
		if err := os.WriteFile(p.ReleaseJSON(id), []byte(`{"schema":1}`), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := VerifyRelease(p, cfg, id); err == nil {
			t.Fatal("VerifyRelease accepted invalid manifest")
		}
	})
	t.Run("changed manifest hash", func(t *testing.T) {
		writeRelease()
		bad := strings.Replace(string(mf), archiveTestSHA("bin"), strings.Repeat("0", 64), 1)
		if err := os.WriteFile(p.ReleaseJSON(id), []byte(bad), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := VerifyRelease(p, cfg, id); err == nil {
			t.Fatal("VerifyRelease accepted manifest hash mismatch")
		}
	})
}

func TestArchiveRejectsHiddenSegments(t *testing.T) {
	for _, p := range []string{"server/.hidden", "server/a/.b/c", "server/..", "server/./a"} {
		if err := archiveValidatePath(p); err == nil {
			t.Errorf("archiveValidatePath(%q) accepted", p)
		}
	}
}
