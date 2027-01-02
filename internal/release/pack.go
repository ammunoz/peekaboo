package release

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// PackOptions describes the inputs to Pack.
type PackOptions struct {
	ServerDir string
	WebDir    string
	Commit    string
	Metadata  string
	Requires  *Requires
	Out       io.Writer
	Gzip      bool
}

type packEntry struct {
	name  string
	path  string
	isDir bool
	size  int64
	hash  string
}

var packEpoch = time.Unix(0, 0).UTC()

// Pack writes a deterministic release archive containing release.json first,
// followed by sorted server/ and web/ entries. Only regular files and folders
// are accepted; symlinks and special files are errors.
func Pack(opts PackOptions) error {
	if opts.Out == nil {
		return fmt.Errorf("release pack: nil output")
	}
	if opts.ServerDir == "" {
		return fmt.Errorf("release pack: server directory is required")
	}
	commit := opts.Commit
	if commit == "" {
		commit = "unknown"
	}
	if err := archiveValidateCommit(commit); err != nil {
		return archiveReject("pack: %v", err)
	}
	if err := archiveValidateMetadata(opts.Metadata); err != nil {
		return archiveReject("pack: %v", err)
	}
	requires, err := normalizeRequires(opts.Requires)
	if err != nil {
		return archiveReject("pack: requires: %v", err)
	}

	entries := make([]packEntry, 0, 16)
	serverFiles := 0
	serverEntries, err := packCollect(opts.ServerDir, "server")
	if err != nil {
		return err
	}
	for _, e := range serverEntries {
		if !e.isDir {
			serverFiles++
		}
	}
	entries = append(entries, serverEntries...)
	if opts.WebDir != "" {
		webEntries, err := packCollect(opts.WebDir, "web")
		if err != nil {
			return err
		}
		entries = append(entries, webEntries...)
	}
	if serverFiles == 0 {
		return fmt.Errorf("release pack: server directory has no files")
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].name < entries[j].name })

	files := make(map[string]string)
	for _, e := range entries {
		if !e.isDir {
			files[e.name] = e.hash
		}
	}
	mf := &Manifest{
		Schema:   archiveSchema,
		Commit:   commit,
		Metadata: opts.Metadata,
		Requires: requires,
		Files:    files,
	}
	manifestData, err := json.Marshal(mf)
	if err != nil {
		return fmt.Errorf("release pack: encode manifest: %w", err)
	}
	manifestData = append(manifestData, '\n')
	if len(manifestData) > archiveMaxManifestSize {
		return fmt.Errorf("release pack: too many files: %s exceeds %d bytes", archiveManifestName, archiveMaxManifestSize)
	}
	// Refuse here what staging would refuse, such as names differing only in case.
	if _, err := ParseManifest(manifestData); err != nil {
		return fmt.Errorf("release pack: %w", err)
	}

	tw := tar.NewWriter(opts.Out)
	var gz *gzip.Writer
	if opts.Gzip {
		gz = gzip.NewWriter(opts.Out)
		tw = tar.NewWriter(gz)
	}
	closeAll := func() error {
		if err := tw.Close(); err != nil {
			if gz != nil {
				_ = gz.Close()
			}
			return fmt.Errorf("release pack: close tar: %w", err)
		}
		if gz != nil {
			if err := gz.Close(); err != nil {
				return fmt.Errorf("release pack: close gzip: %w", err)
			}
		}
		return nil
	}

	if err := packWriteManifest(tw, manifestData); err != nil {
		_ = tw.Close()
		if gz != nil {
			_ = gz.Close()
		}
		return err
	}
	for _, e := range entries {
		if e.isDir {
			hdr := &tar.Header{
				Name:     e.name,
				Typeflag: tar.TypeDir,
				Mode:     0o755,
				ModTime:  packEpoch,
			}
			if err := tw.WriteHeader(hdr); err != nil {
				_ = tw.Close()
				if gz != nil {
					_ = gz.Close()
				}
				return fmt.Errorf("release pack: write %s: %w", e.name, err)
			}
			continue
		}
		mode := int64(0o644)
		if strings.HasPrefix(e.name, "server/") {
			mode = 0o755
		}
		hdr := &tar.Header{
			Name:     e.name,
			Typeflag: tar.TypeReg,
			Mode:     mode,
			Size:     e.size,
			ModTime:  packEpoch,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			_ = tw.Close()
			if gz != nil {
				_ = gz.Close()
			}
			return fmt.Errorf("release pack: write %s: %w", e.name, err)
		}
		f, err := os.Open(e.path)
		if err != nil {
			_ = tw.Close()
			if gz != nil {
				_ = gz.Close()
			}
			return fmt.Errorf("release pack: open %s: %w", e.name, err)
		}
		h := sha256.New()
		n, copyErr := io.CopyN(io.MultiWriter(tw, h), f, e.size)
		closeErr := f.Close()
		if copyErr != nil || n != e.size {
			_ = tw.Close()
			if gz != nil {
				_ = gz.Close()
			}
			if copyErr != nil {
				return fmt.Errorf("release pack: read %s: %w", e.name, copyErr)
			}
			return fmt.Errorf("release pack: %s changed size during pack", e.name)
		}
		if closeErr != nil {
			_ = tw.Close()
			if gz != nil {
				_ = gz.Close()
			}
			return fmt.Errorf("release pack: close %s: %w", e.name, closeErr)
		}
		if hex.EncodeToString(h.Sum(nil)) != e.hash {
			_ = tw.Close()
			if gz != nil {
				_ = gz.Close()
			}
			return fmt.Errorf("release pack: %s changed during pack", e.name)
		}
	}
	return closeAll()
}

func packWriteManifest(tw *tar.Writer, data []byte) error {
	hdr := &tar.Header{
		Name:     archiveManifestName,
		Typeflag: tar.TypeReg,
		Mode:     0o644,
		Size:     int64(len(data)),
		ModTime:  packEpoch,
	}
	if err := tw.WriteHeader(hdr); err != nil {
		return fmt.Errorf("release pack: write manifest header: %w", err)
	}
	if _, err := tw.Write(data); err != nil {
		return fmt.Errorf("release pack: write manifest: %w", err)
	}
	return nil
}

func packCollect(root, prefix string) ([]packEntry, error) {
	info, err := os.Lstat(root)
	if err != nil {
		return nil, fmt.Errorf("release pack: %s: %w", prefix, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("release pack: %s is a symlink", root)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("release pack: %s is not a directory", root)
	}
	out := []packEntry{{name: prefix, path: root, isDir: true}}
	if err := packWalk(root, prefix, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func packWalk(dir, prefix string, out *[]packEntry) error {
	if err := archiveValidatePath(prefix); err != nil {
		return fmt.Errorf("release pack: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("release pack: read %s: %w", prefix, err)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	for _, de := range entries {
		name := path.Join(prefix, de.Name())
		if err := archiveValidatePath(name); err != nil {
			return fmt.Errorf("release pack: %v", err)
		}
		full := filepath.Join(dir, de.Name())
		info, err := os.Lstat(full)
		if err != nil {
			return fmt.Errorf("release pack: stat %s: %w", name, err)
		}
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			return fmt.Errorf("release pack: %s is a symlink", name)
		case info.IsDir():
			*out = append(*out, packEntry{name: name, path: full, isDir: true})
			if err := packWalk(full, name, out); err != nil {
				return err
			}
		case info.Mode().IsRegular():
			f, err := os.Open(full)
			if err != nil {
				return fmt.Errorf("release pack: open %s: %w", name, err)
			}
			hash, err := archiveFileSHA256(f)
			closeErr := f.Close()
			if err != nil {
				return fmt.Errorf("release pack: hash %s: %w", name, err)
			}
			if closeErr != nil {
				return fmt.Errorf("release pack: close %s: %w", name, closeErr)
			}
			*out = append(*out, packEntry{
				name:  name,
				path:  full,
				isDir: false,
				size:  info.Size(),
				hash:  hash,
			})
		default:
			return fmt.Errorf("release pack: %s is not a regular file or directory", name)
		}
	}
	return nil
}
