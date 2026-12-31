package release

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func stageTestConfig(t *testing.T) *Config {
	t.Helper()
	root := filepath.Join(t.TempDir(), "root")
	return &Config{
		GameID:   "my-game",
		ServerID: "prod-1",
		Root:     root,
		LockFile: filepath.Join(root, "lock"),
		HoldFile: filepath.Join(root, "hold"),
		Keep:     3,
		Web:      true,
		Limits: Limits{
			ArchiveBytes: 8 << 20,
			FileBytes:    2 << 20,
			Files:        16,
		},
	}
}

func stageTestNow() time.Time {
	return time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
}

func stageTestArchive(t *testing.T, files map[string]string, gzip bool) []byte {
	t.Helper()
	manifest := archiveTestManifestBytes(t, files)
	entries := archiveTestEntries(files, manifest, false)
	raw := archiveTestTarBytes(t, entries)
	if gzip {
		return archiveTestGzipBytes(t, raw)
	}
	return raw
}

func stageTestArchiveWithManifest(t *testing.T, files map[string]string, manifest []byte, manifestLast, gzip bool) []byte {
	t.Helper()
	entries := archiveTestEntries(files, manifest, manifestLast)
	raw := archiveTestTarBytes(t, entries)
	if gzip {
		return archiveTestGzipBytes(t, raw)
	}
	return raw
}

func stageTestGOpts() StageOptions {
	return StageOptions{Now: stageTestNow, LockTimeout: 2 * time.Second}
}

func stageTestIncomingNames(t *testing.T, p Paths) []string {
	t.Helper()
	entries, err := os.ReadDir(p.Incoming())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		t.Fatal(err)
	}
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

func stageTestReleasesNames(t *testing.T, p Paths) []string {
	t.Helper()
	entries, err := os.ReadDir(p.Releases())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		t.Fatal(err)
	}
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.Name())
	}
	sort.Strings(out)
	return out
}

func stageTestMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("lstat %s: %v", path, err)
	}
	if info.Mode().Perm() != want {
		t.Errorf("%s mode = %o, want %o", path, info.Mode().Perm(), want)
	}
}

func TestStageValidPlainAndGzip(t *testing.T) {
	for _, gz := range []bool{false, true} {
		name := "plain"
		if gz {
			name = "gzip"
		}
		t.Run(name, func(t *testing.T) {
			cfg := stageTestConfig(t)
			files := map[string]string{
				"server/game":     "game binary",
				"server/sub/data": "data",
				"web/index.html":  "<html>",
			}
			archive := stageTestArchive(t, files, gz)
			sum := sha256.Sum256(archive)
			sha := hex.EncodeToString(sum[:])

			ref, err := Stage(context.Background(), cfg, bytes.NewReader(archive), stageTestGOpts())
			if err != nil {
				t.Fatalf("Stage = %v", err)
			}
			wantID := "20261230T120000Z-" + sha[:12]
			if ref.ID != wantID {
				t.Fatalf("id = %q, want %q", ref.ID, wantID)
			}
			if ref.Commit != "abc1234" || ref.Metadata != "test metadata" || ref.StagedAt != "2026-12-30T12:00:00Z" {
				t.Fatalf("ref = %+v", ref)
			}
			p := NewPaths(cfg.Root)
			if names := stageTestIncomingNames(t, p); len(names) != 0 {
				t.Fatalf("incoming leftovers: %v", names)
			}
			stageTestMode(t, p.Release(ref.ID), 0o755)
			stageTestMode(t, p.Server(ref.ID), 0o755)
			stageTestMode(t, filepath.Join(p.Server(ref.ID), "game"), 0o755)
			stageTestMode(t, filepath.Join(p.Server(ref.ID), "sub"), 0o755)
			stageTestMode(t, filepath.Join(p.Server(ref.ID), "sub", "data"), 0o755)
			stageTestMode(t, p.Web(ref.ID), 0o755)
			stageTestMode(t, filepath.Join(p.Web(ref.ID), "index.html"), 0o644)
			stageTestMode(t, p.ReleaseJSON(ref.ID), 0o644)

			for name, body := range files {
				got, err := os.ReadFile(filepath.Join(p.Release(ref.ID), filepath.FromSlash(name)))
				if err != nil {
					t.Fatal(err)
				}
				if string(got) != body {
					t.Errorf("%s = %q, want %q", name, got, body)
				}
			}
			st, err := LoadState(p)
			if err != nil {
				t.Fatal(err)
			}
			if st.Waiting == nil || *st.Waiting != *ref {
				t.Fatalf("waiting = %+v, want %+v", st.Waiting, ref)
			}
			if st.Current != nil || st.Previous != nil || st.Transaction != nil {
				t.Fatalf("unexpected state = %+v", st)
			}
			if err := VerifyRelease(p, cfg, ref.ID); err != nil {
				t.Fatalf("VerifyRelease = %v", err)
			}
		})
	}
}

func TestStageManifestLastZeroPaddingAndMetaHeaders(t *testing.T) {
	files := map[string]string{"server/game": "bin", "web/index.html": "html"}
	manifest := archiveTestManifestBytes(t, files)

	t.Run("manifest last", func(t *testing.T) {
		cfg := stageTestConfig(t)
		archive := stageTestArchiveWithManifest(t, files, manifest, true, false)
		if _, err := Stage(context.Background(), cfg, bytes.NewReader(archive), stageTestGOpts()); err != nil {
			t.Fatalf("Stage = %v", err)
		}
	})
	t.Run("zero padding", func(t *testing.T) {
		cfg := stageTestConfig(t)
		archive := append(stageTestArchive(t, files, false), make([]byte, 1024)...)
		if _, err := Stage(context.Background(), cfg, bytes.NewReader(archive), stageTestGOpts()); err != nil {
			t.Fatalf("Stage = %v", err)
		}
	})
	t.Run("pax global header", func(t *testing.T) {
		cfg := stageTestConfig(t)
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		if err := tw.WriteHeader(&tar.Header{
			Typeflag:   tar.TypeXGlobalHeader,
			PAXRecords: map[string]string{"comment": "ignored"},
		}); err != nil {
			t.Fatal(err)
		}
		writeFile := func(name string, body []byte) {
			hdr := &tar.Header{
				Name: name, Typeflag: tar.TypeReg, Mode: 0o644,
				Size: int64(len(body)), ModTime: time.Unix(0, 0).UTC(),
			}
			if err := tw.WriteHeader(hdr); err != nil {
				t.Fatal(err)
			}
			if _, err := tw.Write(body); err != nil {
				t.Fatal(err)
			}
		}
		writeFile("release.json", manifest)
		for name, body := range files {
			writeFile(name, []byte(body))
		}
		if err := tw.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := Stage(context.Background(), cfg, bytes.NewReader(buf.Bytes()), stageTestGOpts()); err != nil {
			t.Fatalf("Stage = %v", err)
		}
	})
	t.Run("gnu long name", func(t *testing.T) {
		cfg := stageTestConfig(t)
		cfg.Web = false
		longName := "server/" + strings.Repeat("a", 120)
		longFiles := map[string]string{longName: "long"}
		longManifest := archiveTestManifestBytes(t, longFiles)
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		write := func(name string, body []byte) {
			hdr := &tar.Header{
				Name: name, Typeflag: tar.TypeReg, Mode: 0o644,
				Size: int64(len(body)), ModTime: time.Unix(0, 0).UTC(),
				Format: tar.FormatGNU,
			}
			if err := tw.WriteHeader(hdr); err != nil {
				t.Fatal(err)
			}
			if _, err := tw.Write(body); err != nil {
				t.Fatal(err)
			}
		}
		write("release.json", longManifest)
		write(longName, []byte("long"))
		if err := tw.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := Stage(context.Background(), cfg, bytes.NewReader(buf.Bytes()), stageTestGOpts()); err != nil {
			t.Fatalf("Stage = %v", err)
		}
	})
}

func TestStageRejectsBadArchives(t *testing.T) {
	goodFiles := map[string]string{"server/game": "x", "web/index.html": "html"}
	goodManifest := archiveTestManifestBytes(t, goodFiles)
	goodPlain := stageTestArchive(t, goodFiles, false)
	goodGzip := stageTestArchive(t, goodFiles, true)

	paxGlobal := func() []byte {
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		if err := tw.WriteHeader(&tar.Header{
			Typeflag:   tar.TypeXGlobalHeader,
			PAXRecords: map[string]string{"comment": "x"},
		}); err != nil {
			t.Fatal(err)
		}
		write := func(name string, body []byte) {
			hdr := &tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(body))}
			if err := tw.WriteHeader(hdr); err != nil {
				t.Fatal(err)
			}
			if _, err := tw.Write(body); err != nil {
				t.Fatal(err)
			}
		}
		write("release.json", goodManifest)
		for name, body := range goodFiles {
			write(name, []byte(body))
		}
		if err := tw.Close(); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}

	tests := []struct {
		name  string
		cfg   func(cfg *Config)
		build func(t *testing.T, cfg *Config) []byte
	}{
		{
			name: "gzip header corrupt",
			build: func(t *testing.T, cfg *Config) []byte {
				return []byte{0x1f, 0x8b, 0x08, 0x00, 0xff}
			},
		},
		{
			name: "random garbage",
			build: func(t *testing.T, cfg *Config) []byte {
				return bytes.Repeat([]byte("garbage!!"), 200)
			},
		},
		{
			name: "gzip trailing garbage",
			build: func(t *testing.T, cfg *Config) []byte {
				return append(append([]byte{}, goodGzip...), []byte("junk")...)
			},
		},
		{
			name: "gzip concatenated stream",
			build: func(t *testing.T, cfg *Config) []byte {
				return append(append([]byte{}, goodGzip...), goodGzip...)
			},
		},
		{
			name: "plain trailing nonzero",
			build: func(t *testing.T, cfg *Config) []byte {
				return append(append([]byte{}, goodPlain...), 1)
			},
		},
		{
			name: "truncated plain archive",
			build: func(t *testing.T, cfg *Config) []byte {
				return append([]byte{}, goodPlain[:len(goodPlain)/2]...)
			},
		},
		{
			name: "missing manifest",
			build: func(t *testing.T, cfg *Config) []byte {
				return archiveTestTarBytes(t, []archiveTestEntry{{name: "server/game", body: []byte("x")}})
			},
		},
		{
			name: "invalid manifest",
			build: func(t *testing.T, cfg *Config) []byte {
				return stageTestArchiveWithManifest(t, goodFiles,
					[]byte(`{"schema":1}`), false, false)
			},
		},
		{
			name: "manifest too large",
			cfg: func(cfg *Config) {
				cfg.Limits.ArchiveBytes = 4 << 20
				cfg.Limits.FileBytes = 2 << 20
				cfg.Limits.Files = 8
			},
			build: func(t *testing.T, cfg *Config) []byte {
				big := bytes.Repeat([]byte("x"), archiveMaxManifestSize+1)
				return archiveTestTarBytes(t, []archiveTestEntry{
					{name: "release.json", body: big},
				})
			},
		},
		{
			name: "manifest bad commit",
			build: func(t *testing.T, cfg *Config) []byte {
				m := archiveTestManifestMap(goodFiles)
				m["commit"] = "short"
				data := archiveTestJSON(t, m)
				return stageTestArchiveWithManifest(t, goodFiles, data, false, false)
			},
		},
		{
			name: "path absolute",
			build: func(t *testing.T, cfg *Config) []byte {
				entries := archiveTestEntries(map[string]string{"server/game": "x"}, archiveTestManifestBytes(t, map[string]string{"server/game": "x"}), false)
				entries = append(entries, archiveTestEntry{name: "/server/abs", body: []byte("y")})
				return archiveTestTarBytes(t, entries)
			},
		},
		{
			name: "path dotdot",
			build: func(t *testing.T, cfg *Config) []byte {
				files := map[string]string{"server/game": "x"}
				entries := archiveTestEntries(files, archiveTestManifestBytes(t, files), false)
				entries = append(entries, archiveTestEntry{name: "server/../escape", body: []byte("y")})
				return archiveTestTarBytes(t, entries)
			},
		},
		{
			name: "path invalid char",
			build: func(t *testing.T, cfg *Config) []byte {
				files := map[string]string{"server/game": "x"}
				entries := archiveTestEntries(files, archiveTestManifestBytes(t, files), false)
				entries = append(entries, archiveTestEntry{name: "server/bad name", body: []byte("y")})
				return archiveTestTarBytes(t, entries)
			},
		},
		{
			name: "path dot segment",
			build: func(t *testing.T, cfg *Config) []byte {
				files := map[string]string{"server/game": "x"}
				entries := archiveTestEntries(files, archiveTestManifestBytes(t, files), false)
				entries = append(entries, archiveTestEntry{name: "server/./game2", body: []byte("y")})
				return archiveTestTarBytes(t, entries)
			},
		},
		{
			name: "path too deep",
			build: func(t *testing.T, cfg *Config) []byte {
				files := map[string]string{"server/game": "x"}
				entries := archiveTestEntries(files, archiveTestManifestBytes(t, files), false)
				entries = append(entries, archiveTestEntry{name: "server/a/b/c/d/e/f/g/h", body: []byte("y")})
				return archiveTestTarBytes(t, entries)
			},
		},
		{
			name: "duplicate exact",
			build: func(t *testing.T, cfg *Config) []byte {
				files := map[string]string{"server/game": "x"}
				entries := archiveTestEntries(files, archiveTestManifestBytes(t, files), false)
				entries = append(entries, archiveTestEntry{name: "server/game", body: []byte("y")})
				return archiveTestTarBytes(t, entries)
			},
		},
		{
			name: "duplicate ignoring case",
			build: func(t *testing.T, cfg *Config) []byte {
				files := map[string]string{"server/game": "x"}
				entries := archiveTestEntries(files, archiveTestManifestBytes(t, files), false)
				entries = append(entries, archiveTestEntry{name: "server/Game", body: []byte("y")})
				return archiveTestTarBytes(t, entries)
			},
		},
		{
			name: "file then directory prefix",
			build: func(t *testing.T, cfg *Config) []byte {
				files := map[string]string{"server/a": "x", "server/a/b": "y"}
				entries := archiveTestEntries(files, archiveTestManifestBytes(t, files), false)
				return archiveTestTarBytes(t, entries)
			},
		},
		{
			name: "directory then file prefix",
			build: func(t *testing.T, cfg *Config) []byte {
				files := map[string]string{"server/a": "x", "server/a/b": "y"}
				manifest := archiveTestManifestBytes(t, files)
				return archiveTestTarBytes(t, []archiveTestEntry{
					{name: "release.json", body: manifest},
					{name: "server/a/b", body: []byte("y")},
					{name: "server/a", body: []byte("x")},
				})
			},
		},
		{
			name: "symlink",
			build: func(t *testing.T, cfg *Config) []byte {
				files := map[string]string{"server/link": "x"}
				manifest := archiveTestManifestBytes(t, files)
				return archiveTestTarBytes(t, []archiveTestEntry{
					{name: "release.json", body: manifest},
					{name: "server/link", typeflag: tar.TypeSymlink, linkname: "game"},
				})
			},
		},
		{
			name: "hardlink",
			build: func(t *testing.T, cfg *Config) []byte {
				files := map[string]string{"server/link": "x"}
				manifest := archiveTestManifestBytes(t, files)
				return archiveTestTarBytes(t, []archiveTestEntry{
					{name: "release.json", body: manifest},
					{name: "server/link", typeflag: tar.TypeLink, linkname: "game"},
				})
			},
		},
		{
			name: "fifo",
			build: func(t *testing.T, cfg *Config) []byte {
				files := map[string]string{"server/fifo": "x"}
				manifest := archiveTestManifestBytes(t, files)
				return archiveTestTarBytes(t, []archiveTestEntry{
					{name: "release.json", body: manifest},
					{name: "server/fifo", typeflag: tar.TypeFifo},
				})
			},
		},
		{
			name: "unsupported tar type",
			build: func(t *testing.T, cfg *Config) []byte {
				files := map[string]string{"server/char": "x"}
				manifest := archiveTestManifestBytes(t, files)
				return archiveTestTarBytes(t, []archiveTestEntry{
					{name: "release.json", body: manifest},
					{name: "server/char", typeflag: tar.TypeChar},
				})
			},
		},
		{
			name: "archive bytes limit",
			cfg: func(cfg *Config) {
				cfg.Limits.ArchiveBytes = 1024
				cfg.Limits.FileBytes = 1024
			},
			build: func(t *testing.T, cfg *Config) []byte {
				return stageTestArchive(t, map[string]string{"server/game": "x"}, false)
			},
		},
		{
			name: "file bytes limit",
			cfg: func(cfg *Config) {
				cfg.Limits.FileBytes = 10
			},
			build: func(t *testing.T, cfg *Config) []byte {
				return stageTestArchive(t, map[string]string{"server/game": strings.Repeat("x", 11)}, false)
			},
		},
		{
			name: "files limit",
			cfg: func(cfg *Config) {
				cfg.Limits.Files = 1
			},
			build: func(t *testing.T, cfg *Config) []byte {
				return stageTestArchive(t, map[string]string{"server/a": "x", "server/b": "y"}, false)
			},
		},
		{
			name: "entries limit",
			cfg: func(cfg *Config) {
				cfg.Limits.Files = 1
			},
			build: func(t *testing.T, cfg *Config) []byte {
				files := map[string]string{"server/game": "x"}
				entries := archiveTestEntries(files, archiveTestManifestBytes(t, files), false)
				entries = append(entries,
					archiveTestEntry{name: "server", typeflag: tar.TypeDir},
					archiveTestEntry{name: "server/d1", typeflag: tar.TypeDir},
					archiveTestEntry{name: "server/d2", typeflag: tar.TypeDir},
				)
				return archiveTestTarBytes(t, entries)
			},
		},
		{
			name: "gzip bomb unpacked total",
			cfg: func(cfg *Config) {
				cfg.Limits.ArchiveBytes = 3000
				cfg.Limits.FileBytes = 2000
				cfg.Limits.Files = 4
			},
			build: func(t *testing.T, cfg *Config) []byte {
				files := map[string]string{
					"server/a": strings.Repeat("a", 2000),
					"server/b": strings.Repeat("b", 2000),
				}
				return stageTestArchive(t, files, true)
			},
		},
		{
			name: "unexpected file",
			build: func(t *testing.T, cfg *Config) []byte {
				files := map[string]string{"server/game": "x"}
				entries := archiveTestEntries(files, archiveTestManifestBytes(t, files), false)
				entries = append(entries, archiveTestEntry{name: "server/extra", body: []byte("y")})
				return archiveTestTarBytes(t, entries)
			},
		},
		{
			name: "unexpected top path",
			build: func(t *testing.T, cfg *Config) []byte {
				files := map[string]string{"server/game": "x"}
				entries := archiveTestEntries(files, archiveTestManifestBytes(t, files), false)
				entries = append(entries, archiveTestEntry{name: "other/file", body: []byte("y")})
				return archiveTestTarBytes(t, entries)
			},
		},
		{
			name: "missing file from manifest",
			build: func(t *testing.T, cfg *Config) []byte {
				manifest := archiveTestManifestBytes(t, map[string]string{"server/game": "x", "server/other": "y"})
				return archiveTestTarBytes(t, []archiveTestEntry{
					{name: "release.json", body: manifest},
					{name: "server/game", body: []byte("x")},
				})
			},
		},
		{
			name: "hash mismatch",
			build: func(t *testing.T, cfg *Config) []byte {
				files := map[string]string{"server/game": "x"}
				manifest := archiveTestManifestBytes(t, files)
				return archiveTestTarBytes(t, []archiveTestEntry{
					{name: "release.json", body: manifest},
					{name: "server/game", body: []byte("y")},
				})
			},
		},
		{
			name: "no server files",
			build: func(t *testing.T, cfg *Config) []byte {
				files := map[string]string{"web/index.html": "x"}
				return stageTestArchive(t, files, false)
			},
		},
		{
			name: "web enabled missing index",
			build: func(t *testing.T, cfg *Config) []byte {
				return stageTestArchive(t, map[string]string{"server/game": "x"}, false)
			},
		},
		{
			name: "web disabled has web files",
			cfg: func(cfg *Config) {
				cfg.Web = false
			},
			build: func(t *testing.T, cfg *Config) []byte {
				return stageTestArchive(t, map[string]string{"server/game": "x", "web/index.html": "html"}, false)
			},
		},
		{
			name: "manifest is directory",
			build: func(t *testing.T, cfg *Config) []byte {
				files := map[string]string{"server/game": "x"}
				entries := archiveTestEntries(files, archiveTestManifestBytes(t, files), false)
				entries[0] = archiveTestEntry{name: "release.json", typeflag: tar.TypeDir}
				return archiveTestTarBytes(t, entries)
			},
		},
		{
			name: "pax global source sanity",
			build: func(t *testing.T, cfg *Config) []byte {
				// Make sure the helper archive is valid, then corrupt its manifest hash.
				data := paxGlobal()
				return bytes.Replace(data, []byte(`"abc1234"`), []byte(`"short"`), 1)
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := stageTestConfig(t)
			if tc.cfg != nil {
				tc.cfg(cfg)
			}
			archive := tc.build(t, cfg)
			_, err := Stage(context.Background(), cfg, bytes.NewReader(archive), stageTestGOpts())
			if err == nil {
				t.Fatal("Stage accepted bad archive")
			}
			if !errors.Is(err, ErrRejected) {
				t.Fatalf("Stage error = %v, want ErrRejected", err)
			}
			p := NewPaths(cfg.Root)
			if names := stageTestIncomingNames(t, p); len(names) != 0 {
				t.Fatalf("incoming leftovers after rejection: %v", names)
			}
			if names := stageTestReleasesNames(t, p); len(names) != 0 {
				t.Fatalf("releases created after rejection: %v", names)
			}
			if rootEntries, err := os.ReadDir(cfg.Root); err == nil {
				for _, e := range rootEntries {
					if e.Name() == "state.json" {
						t.Fatal("state written after rejection")
					}
				}
			}
		})
	}
}

func archiveTestJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestStageBadArchiveLeavesWaitingAndDiskUnchanged(t *testing.T) {
	cfg := stageTestConfig(t)
	good := stageTestArchive(t, map[string]string{"server/game": "one", "web/index.html": "html"}, false)
	ref, err := Stage(context.Background(), cfg, bytes.NewReader(good), stageTestGOpts())
	if err != nil {
		t.Fatalf("Stage(good) = %v", err)
	}
	p := NewPaths(cfg.Root)
	beforeState, err := os.ReadFile(p.State())
	if err != nil {
		t.Fatal(err)
	}
	beforeReleases := stageTestReleasesNames(t, p)
	beforeReleaseJSON, err := os.ReadFile(p.ReleaseJSON(ref.ID))
	if err != nil {
		t.Fatal(err)
	}
	badFiles := map[string]string{"server/game": "two", "web/index.html": "html"}
	bad := stageTestArchive(t, badFiles, false)
	// Break the hash while keeping the archive otherwise valid.
	bad = bytes.Replace(bad, []byte(archiveTestSHA("two")), []byte(strings.Repeat("0", 64)), 1)
	_, err = Stage(context.Background(), cfg, bytes.NewReader(bad), stageTestGOpts())
	if !errors.Is(err, ErrRejected) {
		t.Fatalf("Stage(bad) = %v, want ErrRejected", err)
	}
	afterState, err := os.ReadFile(p.State())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(beforeState, afterState) {
		t.Fatal("state changed after bad archive")
	}
	if !reflect.DeepEqual(beforeReleases, stageTestReleasesNames(t, p)) {
		t.Fatalf("releases changed: %v -> %v", beforeReleases, stageTestReleasesNames(t, p))
	}
	afterReleaseJSON, err := os.ReadFile(p.ReleaseJSON(ref.ID))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(beforeReleaseJSON, afterReleaseJSON) {
		t.Fatal("waiting release changed after bad archive")
	}
	if names := stageTestIncomingNames(t, p); len(names) != 0 {
		t.Fatalf("incoming leftovers: %v", names)
	}
}

func TestStageNewestWinsAndProtectedReleases(t *testing.T) {
	cfg := stageTestConfig(t)
	p := NewPaths(cfg.Root)
	if err := p.EnsureLayout(); err != nil {
		t.Fatal(err)
	}
	// Existing release folders for current and previous, plus a transaction.
	refCurrent := &ReleaseRef{ID: idB, Commit: "abc1234", StagedAt: "2026-12-30T13:00:00Z"}
	refPrev := &ReleaseRef{ID: idC, Commit: "abc1234", StagedAt: "2026-12-30T14:00:00Z"}
	for _, id := range []string{idB, idC} {
		if err := os.MkdirAll(p.Release(id), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p.Release(id), "marker"), []byte(id), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	first := stageTestArchive(t, map[string]string{"server/game": "one", "web/index.html": "html"}, false)
	refA, err := Stage(context.Background(), cfg, bytes.NewReader(first), stageTestGOpts())
	if err != nil {
		t.Fatalf("Stage(first) = %v", err)
	}
	st, err := LoadState(p)
	if err != nil {
		t.Fatal(err)
	}
	st.Current = refCurrent
	st.Previous = refPrev
	st.Transaction = &Transaction{Kind: "apply", From: refPrev, To: refCurrent, Attempts: 1}
	if err := SaveState(p, st); err != nil {
		t.Fatal(err)
	}
	second := stageTestArchive(t, map[string]string{"server/game": "two", "web/index.html": "html"}, false)
	refB2, err := Stage(context.Background(), cfg, bytes.NewReader(second), StageOptions{
		Now:         func() time.Time { return stageTestNow().Add(time.Minute) },
		LockTimeout: 2 * time.Second,
	})
	if err != nil {
		t.Fatalf("Stage(second) = %v", err)
	}
	st, err = LoadState(p)
	if err != nil {
		t.Fatal(err)
	}
	if st.Waiting == nil || st.Waiting.ID != refB2.ID {
		t.Fatalf("waiting = %+v, want %s", st.Waiting, refB2.ID)
	}
	if st.Current == nil || st.Current.ID != idB || st.Previous == nil || st.Previous.ID != idC || st.Transaction == nil {
		t.Fatalf("state lost current/previous/transaction: %+v", st)
	}
	if _, err := os.Lstat(p.Release(refA.ID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("replaced waiting release still exists: %v", err)
	}
	for _, id := range []string{idB, idC, refB2.ID} {
		if _, err := os.Lstat(p.Release(id)); err != nil {
			t.Fatalf("protected/current release %s missing: %v", id, err)
		}
	}

	// A waiting release that is also current must not be deleted.
	third := stageTestArchive(t, map[string]string{"server/game": "three", "web/index.html": "html"}, false)
	refC, err := Stage(context.Background(), cfg, bytes.NewReader(third), StageOptions{
		Now:         func() time.Time { return stageTestNow().Add(2 * time.Minute) },
		LockTimeout: 2 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	st, err = LoadState(p)
	if err != nil {
		t.Fatal(err)
	}
	st.Current = refC
	st.Transaction = nil
	if err := SaveState(p, st); err != nil {
		t.Fatal(err)
	}
	fourth := stageTestArchive(t, map[string]string{"server/game": "four", "web/index.html": "html"}, false)
	refD, err := Stage(context.Background(), cfg, bytes.NewReader(fourth), StageOptions{
		Now:         func() time.Time { return stageTestNow().Add(3 * time.Minute) },
		LockTimeout: 2 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	st, err = LoadState(p)
	if err != nil {
		t.Fatal(err)
	}
	if st.Waiting == nil || st.Waiting.ID != refD.ID {
		t.Fatalf("waiting = %+v", st.Waiting)
	}
	if _, err := os.Lstat(p.Release(refC.ID)); err != nil {
		t.Fatalf("current waiting release was deleted: %v", err)
	}
}

func TestStageSameSecondSameHashCollision(t *testing.T) {
	cfg := stageTestConfig(t)
	archive := stageTestArchive(t, map[string]string{"server/game": "same", "web/index.html": "html"}, false)
	first, err := Stage(context.Background(), cfg, bytes.NewReader(archive), stageTestGOpts())
	if err != nil {
		t.Fatalf("Stage(first) = %v", err)
	}
	second, err := Stage(context.Background(), cfg, bytes.NewReader(archive), stageTestGOpts())
	if err != nil {
		t.Fatalf("Stage(second) = %v", err)
	}
	if first.ID == second.ID {
		t.Fatalf("second got same id %s", second.ID)
	}
	if second.ID != "20261230T120001Z-"+first.ID[17:] {
		t.Fatalf("second id = %q, first = %q", second.ID, first.ID)
	}
	if second.StagedAt != "2026-12-30T12:00:01Z" {
		t.Fatalf("second staged_at = %q", second.StagedAt)
	}
	p := NewPaths(cfg.Root)
	if _, err := os.Lstat(p.Release(first.ID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("first collision folder still exists: %v", err)
	}
	if err := VerifyRelease(p, cfg, second.ID); err != nil {
		t.Fatalf("VerifyRelease(second) = %v", err)
	}
}

func TestStageStateWriteFailureRemovesPublishedFolder(t *testing.T) {
	cfg := stageTestConfig(t)
	p := NewPaths(cfg.Root)
	if err := p.EnsureLayout(); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(p.State(), 0o755); err != nil {
		t.Fatal(err)
	}
	archive := stageTestArchive(t, map[string]string{"server/game": "x", "web/index.html": "html"}, false)
	_, err := Stage(context.Background(), cfg, bytes.NewReader(archive), stageTestGOpts())
	if err == nil {
		t.Fatal("Stage succeeded with state path as directory")
	}
	if errors.Is(err, ErrRejected) {
		t.Fatalf("state failure wrapped ErrRejected: %v", err)
	}
	if names := stageTestReleasesNames(t, p); len(names) != 0 {
		t.Fatalf("published folder not removed after state failure: %v", names)
	}
	if names := stageTestIncomingNames(t, p); len(names) != 0 {
		t.Fatalf("incoming leftovers: %v", names)
	}
}

func TestStageTwoOverlappingUploads(t *testing.T) {
	cfg := stageTestConfig(t)
	p := NewPaths(cfg.Root)
	archive1 := stageTestArchive(t, map[string]string{"server/game": "one", "web/index.html": "html"}, false)
	archive2 := stageTestArchive(t, map[string]string{"server/game": "two", "web/index.html": "html"}, false)
	reader := &stageGateReader{
		data:    archive1,
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
	type result struct {
		ref *ReleaseRef
		err error
	}
	ch1 := make(chan result, 1)
	go func() {
		ref, err := Stage(context.Background(), cfg, reader, stageTestGOpts())
		ch1 <- result{ref, err}
	}()
	select {
	case <-reader.started:
	case <-time.After(5 * time.Second):
		t.Fatal("first upload did not start")
	}
	ref2, err := Stage(context.Background(), cfg, bytes.NewReader(archive2), stageTestGOpts())
	if err != nil {
		t.Fatalf("second overlapping upload failed: %v", err)
	}
	close(reader.release)
	var res1 result
	select {
	case res1 = <-ch1:
	case <-time.After(5 * time.Second):
		t.Fatal("first upload did not finish")
	}
	if res1.err != nil {
		t.Fatalf("first upload = %v", res1.err)
	}
	if res1.ref.ID == ref2.ID {
		t.Fatal("uploads got the same id")
	}
	st, err := LoadState(p)
	if err != nil {
		t.Fatal(err)
	}
	if st.Waiting == nil || st.Waiting.ID != res1.ref.ID {
		t.Fatalf("waiting = %+v, want first published %s", st.Waiting, res1.ref.ID)
	}
	if names := stageTestIncomingNames(t, p); len(names) != 0 {
		t.Fatalf("incoming leftovers: %v", names)
	}
	if len(stageTestReleasesNames(t, p)) != 1 {
		t.Fatalf("releases = %v", stageTestReleasesNames(t, p))
	}
}

type stageGateReader struct {
	data    []byte
	pos     int
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (r *stageGateReader) Read(p []byte) (int, error) {
	r.once.Do(func() {
		close(r.started)
		<-r.release
	})
	if r.pos >= len(r.data) {
		return 0, io.EOF
	}
	n := copy(p, r.data[r.pos:])
	r.pos += n
	return n, nil
}

type stageCancelReader struct {
	data   []byte
	pos    int
	cancel context.CancelFunc
	once   sync.Once
}

func (r *stageCancelReader) Read(p []byte) (int, error) {
	if r.pos >= len(r.data) {
		return 0, io.EOF
	}
	n := copy(p[:1], r.data[r.pos:])
	r.pos += n
	r.once.Do(r.cancel)
	return n, nil
}

func TestStageCancellation(t *testing.T) {
	archive := stageTestArchive(t, map[string]string{"server/game": "x", "web/index.html": "html"}, false)

	t.Run("already canceled", func(t *testing.T) {
		cfg := stageTestConfig(t)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := Stage(ctx, cfg, bytes.NewReader(archive), stageTestGOpts())
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Stage = %v, want context.Canceled", err)
		}
		p := NewPaths(cfg.Root)
		if names := stageTestIncomingNames(t, p); len(names) != 0 {
			t.Fatalf("incoming leftovers: %v", names)
		}
		if names := stageTestReleasesNames(t, p); len(names) != 0 {
			t.Fatalf("releases after cancel: %v", names)
		}
	})
	t.Run("during upload", func(t *testing.T) {
		cfg := stageTestConfig(t)
		ctx, cancel := context.WithCancel(context.Background())
		reader := &stageCancelReader{data: archive, cancel: cancel}
		_, err := Stage(ctx, cfg, reader, stageTestGOpts())
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Stage = %v, want context.Canceled", err)
		}
		p := NewPaths(cfg.Root)
		if names := stageTestIncomingNames(t, p); len(names) != 0 {
			t.Fatalf("incoming leftovers: %v", names)
		}
		if names := stageTestReleasesNames(t, p); len(names) != 0 {
			t.Fatalf("releases after cancel: %v", names)
		}
	})
	t.Run("waiting for lock", func(t *testing.T) {
		cfg := stageTestConfig(t)
		p := NewPaths(cfg.Root)
		if err := p.EnsureLayout(); err != nil {
			t.Fatal(err)
		}
		held, err := TryLock(cfg.LockFile)
		if err != nil {
			t.Fatal(err)
		}
		defer held.Release()
		ctx, cancel := context.WithCancel(context.Background())
		type result struct {
			ref *ReleaseRef
			err error
		}
		ch := make(chan result, 1)
		go func() {
			ref, err := Stage(ctx, cfg, bytes.NewReader(archive), StageOptions{
				Now:         stageTestNow,
				LockTimeout: 5 * time.Second,
			})
			ch <- result{ref, err}
		}()
		deadline := time.Now().Add(5 * time.Second)
		for {
			names := stageTestIncomingNames(t, p)
			if len(names) > 0 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("upload did not reach lock wait")
			}
			time.Sleep(5 * time.Millisecond)
		}
		cancel()
		var res result
		select {
		case res = <-ch:
		case <-time.After(5 * time.Second):
			t.Fatal("Stage did not return after cancel")
		}
		if !errors.Is(res.err, context.Canceled) {
			t.Fatalf("Stage = %v, want context.Canceled", res.err)
		}
		if names := stageTestIncomingNames(t, p); len(names) != 0 {
			t.Fatalf("incoming leftovers: %v", names)
		}
		if names := stageTestReleasesNames(t, p); len(names) != 0 {
			t.Fatalf("releases after cancel: %v", names)
		}
	})
}

func TestStageBusyLock(t *testing.T) {
	cfg := stageTestConfig(t)
	p := NewPaths(cfg.Root)
	if err := p.EnsureLayout(); err != nil {
		t.Fatal(err)
	}
	held, err := TryLock(cfg.LockFile)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()
	archive := stageTestArchive(t, map[string]string{"server/game": "x", "web/index.html": "html"}, false)
	_, err = Stage(context.Background(), cfg, bytes.NewReader(archive), StageOptions{
		Now:         stageTestNow,
		LockTimeout: 80 * time.Millisecond,
	})
	if !errors.Is(err, ErrBusy) {
		t.Fatalf("Stage = %v, want ErrBusy", err)
	}
	if names := stageTestIncomingNames(t, p); len(names) != 0 {
		t.Fatalf("incoming leftovers after busy: %v", names)
	}
	if names := stageTestReleasesNames(t, p); len(names) != 0 {
		t.Fatalf("releases after busy: %v", names)
	}
	if _, err := os.Lstat(p.State()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("state written after busy: %v", err)
	}
}

func TestStageUmask077(t *testing.T) {
	old := syscall.Umask(0o077)
	defer syscall.Umask(old)
	cfg := stageTestConfig(t)
	archive := stageTestArchive(t, map[string]string{"server/game": "x", "web/index.html": "html"}, false)
	ref, err := Stage(context.Background(), cfg, bytes.NewReader(archive), stageTestGOpts())
	if err != nil {
		t.Fatalf("Stage = %v", err)
	}
	p := NewPaths(cfg.Root)
	stageTestMode(t, p.Root(), 0o755)
	stageTestMode(t, p.Incoming(), 0o700)
	stageTestMode(t, p.Releases(), 0o755)
	stageTestMode(t, p.Release(ref.ID), 0o755)
	stageTestMode(t, p.ReleaseJSON(ref.ID), 0o644)
	stageTestMode(t, filepath.Join(p.Server(ref.ID), "game"), 0o755)
	stageTestMode(t, filepath.Join(p.Web(ref.ID), "index.html"), 0o644)
	stateInfo, err := os.Stat(p.State())
	if err != nil {
		t.Fatal(err)
	}
	if stateInfo.Mode().Perm() != 0o644 {
		t.Fatalf("state mode = %o, want 644", stateInfo.Mode().Perm())
	}
}

func TestCleanIncoming(t *testing.T) {
	p := NewPaths(filepath.Join(t.TempDir(), "root"))
	if err := p.EnsureLayout(); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(p.Incoming(), "upload-stale")
	live := filepath.Join(p.Incoming(), "upload-live")
	for _, d := range []string{stale, live} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "archive"), []byte("data"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	f, err := os.OpenFile(live, os.O_RDONLY|syscall.O_DIRECTORY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	if err := CleanIncoming(p); err != nil {
		t.Fatalf("CleanIncoming = %v", err)
	}
	if _, err := os.Lstat(stale); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale upload still present: %v", err)
	}
	if _, err := os.Lstat(live); err != nil {
		t.Fatalf("live upload removed: %v", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if err := CleanIncoming(p); err != nil {
		t.Fatalf("CleanIncoming(second) = %v", err)
	}
	if names := stageTestIncomingNames(t, p); len(names) != 0 {
		t.Fatalf("incoming not empty: %v", names)
	}
}

func TestStageRejectsCaseVariantsAndLongPadding(t *testing.T) {
	files := map[string]string{"server/Data/a": "x", "server/data/b": "y", "web/index.html": "html"}
	entries := archiveTestEntries(files, archiveTestManifestBytes(t, files), false)
	good := stageTestArchive(t, map[string]string{"server/game": "x", "web/index.html": "html"}, false)
	for name, archive := range map[string][]byte{
		"folders differ in case": archiveTestTarBytes(t, entries),
		"gzip padding over limit": archiveTestGzipBytes(t,
			append(append([]byte{}, good...), make([]byte, 2<<20)...)),
		"gzip data after tar": archiveTestGzipBytes(t, append(append([]byte{}, good...), 'x')),
	} {
		t.Run(name, func(t *testing.T) {
			cfg := stageTestConfig(t)
			cfg.Limits.ArchiveBytes = 1 << 20
			_, err := Stage(context.Background(), cfg, bytes.NewReader(archive), stageTestGOpts())
			if !errors.Is(err, ErrRejected) {
				t.Fatalf("Stage = %v, want ErrRejected", err)
			}
		})
	}
}

func TestStageUploadsSurviveConcurrentCleanup(t *testing.T) {
	p := NewPaths(stageTestConfig(t).Root)
	if err := p.EnsureLayout(); err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
				_ = CleanIncoming(p)
			}
		}
	}()
	for i := 0; i < 200; i++ {
		dir, lock, err := stageUploadDir(p)
		if err != nil {
			t.Errorf("stageUploadDir: %v", err)
			break
		}
		if err := os.WriteFile(filepath.Join(dir, "f"), nil, 0o600); err != nil {
			t.Errorf("locked upload folder was removed: %v", err)
			lock.Close()
			break
		}
		lock.Close()
	}
	close(stop)
	<-done
}

func TestStageFilesLimitCountsPayloadOnly(t *testing.T) {
	cfg := stageTestConfig(t)
	cfg.Limits.Files = 1
	cfg.Web = false
	files := map[string]string{"server/game": "x"}
	archive := stageTestArchiveWithManifest(t, files, archiveTestManifestBytes(t, files), false, false)
	if _, err := Stage(context.Background(), cfg, bytes.NewReader(archive), stageTestGOpts()); err != nil {
		t.Fatalf("one file with files=1: %v", err)
	}
	cfg2 := stageTestConfig(t)
	cfg2.Limits.Files = 1
	files2 := map[string]string{"server/game": "x", "web/index.html": "html"}
	archive2 := stageTestArchiveWithManifest(t, files2, archiveTestManifestBytes(t, files2), false, false)
	if _, err := Stage(context.Background(), cfg2, bytes.NewReader(archive2), stageTestGOpts()); !errors.Is(err, ErrRejected) {
		t.Fatalf("two files with files=1: %v", err)
	}
}
