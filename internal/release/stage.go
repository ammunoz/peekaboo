package release

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
)

const (
	stageFreeBeforeBytes = 64 << 20
	stageDefaultTimeout  = 10 * time.Second
)

// StageOptions controls archive staging.
type StageOptions struct {
	SHA256      string
	Now         func() time.Time
	LockTimeout time.Duration
}

// Stage copies, validates and extracts an archive from in into a new release,
// then records it as the waiting release under the release lock.
func Stage(ctx context.Context, cfg *Config, in io.Reader, opts StageOptions) (*ReleaseRef, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if cfg == nil {
		return nil, fmt.Errorf("release stage: nil config")
	}
	if in == nil {
		return nil, fmt.Errorf("release stage: nil input")
	}
	if cfg.Root == "" {
		return nil, fmt.Errorf("release stage: empty root")
	}
	if cfg.Limits.ArchiveBytes <= 0 || cfg.Limits.FileBytes <= 0 || cfg.Limits.Files <= 0 {
		return nil, fmt.Errorf("release stage: invalid limits")
	}
	expectedSHA := strings.ToLower(strings.TrimSpace(opts.SHA256))
	if expectedSHA != "" {
		if err := archiveValidateHash(expectedSHA); err != nil {
			return nil, fmt.Errorf("release stage: sha256: %w", err)
		}
	}

	p := NewPaths(cfg.Root)
	if err := p.EnsureLayout(); err != nil {
		return nil, err
	}
	if err := stageCheckFreeBefore(p, cfg.Limits.ArchiveBytes); err != nil {
		return nil, err
	}

	uploadDir, uploadLock, err := stageUploadDir(p)
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = syscall.Flock(int(uploadLock.Fd()), syscall.LOCK_UN)
		_ = uploadLock.Close()
		_ = os.RemoveAll(uploadDir)
	}()

	archivePath := filepath.Join(uploadDir, "archive.tar")
	size, sha, err := stageCopyInput(ctx, in, archivePath, cfg.Limits.ArchiveBytes)
	if err != nil {
		return nil, err
	}
	if expectedSHA != "" && expectedSHA != sha {
		return nil, archiveReject("archive sha256 does not match")
	}
	if err := stageCheckFreeAfter(p, size); err != nil {
		return nil, err
	}

	stageDir := filepath.Join(uploadDir, "stage")
	if err := os.Mkdir(stageDir, 0o755); err != nil {
		return nil, fmt.Errorf("release stage: create stage dir: %w", err)
	}
	if err := stageSetDir(stageDir, 0o755); err != nil {
		return nil, err
	}
	manifest, err := stageExtract(ctx, stageDir, archivePath, cfg)
	if err != nil {
		return nil, err
	}
	if err := stageSyncTree(stageDir); err != nil {
		return nil, err
	}

	lockPath := cfg.LockFile
	if lockPath == "" {
		lockPath = filepath.Join(cfg.Root, "lock")
	}
	timeout := opts.LockTimeout
	if timeout <= 0 {
		timeout = stageDefaultTimeout
	}
	lockCtx, cancel := context.WithTimeout(ctx, timeout)
	lock, err := AcquireLock(lockCtx, lockPath)
	cancel()
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	}
	defer lock.Release()

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := CleanIncoming(p); err != nil {
		return nil, err
	}

	// Fail on an unreadable state before anything is published.
	if _, err := LoadState(p); err != nil {
		return nil, err
	}

	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn().UTC()
	var id string
	for i := 0; ; i++ {
		id, err = NewReleaseID(now, sha)
		if err != nil {
			return nil, err
		}
		occupied, err := stageReleasePathExists(p, id)
		if err != nil {
			return nil, err
		}
		if !occupied {
			break
		}
		now = now.Add(time.Second)
		if i > 366*24*60*60 {
			return nil, fmt.Errorf("release stage: could not find a free release id")
		}
	}
	ref := &ReleaseRef{
		ID:       id,
		Commit:   manifest.Commit,
		Metadata: manifest.Metadata,
		StagedAt: now.Format(time.RFC3339),
	}

	releaseDir := p.Release(id)
	if err := os.Rename(stageDir, releaseDir); err != nil {
		return nil, fmt.Errorf("release stage: rename into releases: %w", err)
	}
	if err := syncDir(p.Releases()); err != nil {
		_ = os.RemoveAll(releaseDir)
		_ = syncDir(p.Releases())
		return nil, err
	}
	if err := publishStaged(p, ref); err != nil {
		// The write may have landed even though it reported an error. Keep the
		// folder unless the state certainly doesn't name it.
		if st, loadErr := LoadState(p); loadErr == nil && (st.Waiting == nil || st.Waiting.ID != ref.ID) {
			_ = os.RemoveAll(releaseDir)
			_ = syncDir(p.Releases())
		}
		return nil, err
	}
	return ref, nil
}

// stageUploadDir creates and locks a private upload folder. Another command's
// CleanIncoming may remove the folder before it is locked, so that is retried.
func stageUploadDir(p Paths) (string, *os.File, error) {
	var lastErr error
	for i := 0; i < 5; i++ {
		dir, err := os.MkdirTemp(p.Incoming(), "upload-")
		if err != nil {
			return "", nil, fmt.Errorf("release stage: create upload dir: %w", err)
		}
		f, err := stageLockUploadDir(dir)
		if err == nil {
			return dir, f, nil
		}
		_ = os.RemoveAll(dir)
		lastErr = err
	}
	return "", nil, lastErr
}

func stageLockUploadDir(dir string) (*os.File, error) {
	f, err := os.OpenFile(dir, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("release stage: open upload dir: %w", err)
	}
	if err := stageFlock(f); err != nil {
		_ = f.Close()
		return nil, err
	}
	if err := stageSetDir(dir, 0o700); err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

func stageReleasePathExists(p Paths, id string) (bool, error) {
	_, err := os.Lstat(p.Release(id))
	if err == nil {
		return true, nil
	}
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return false, fmt.Errorf("release stage: stat release %s: %w", id, err)
}

// publishStaged records ref as the waiting release and then removes the
// release it replaced, unless that release is still protected by the state.
func publishStaged(p Paths, ref *ReleaseRef) error {
	if ref == nil || !ValidReleaseID(ref.ID) {
		return fmt.Errorf("release stage: invalid release ref")
	}
	st, err := LoadState(p)
	if err != nil {
		return err
	}
	old := st.Waiting
	st.WaitingAttempts = 0
	st.Waiting = ref
	if err := SaveState(p, st); err != nil {
		return err
	}
	if old != nil && old.ID != ref.ID && !stageProtectedRelease(st, old.ID) {
		if err := os.RemoveAll(p.Release(old.ID)); err == nil {
			_ = syncDir(p.Releases())
		}
	}
	return nil
}

func stageProtectedRelease(st *State, id string) bool {
	if st.Current != nil && st.Current.ID == id {
		return true
	}
	if st.Previous != nil && st.Previous.ID == id {
		return true
	}
	if st.Transaction != nil {
		if st.Transaction.From != nil && st.Transaction.From.ID == id {
			return true
		}
		if st.Transaction.To != nil && st.Transaction.To.ID == id {
			return true
		}
	}
	return false
}

// CleanIncoming removes upload folders in incoming whose flock is free.
// Folders locked by live uploads are left alone.
func CleanIncoming(p Paths) error {
	entries, err := os.ReadDir(p.Incoming())
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("release incoming: read: %w", err)
	}
	removed := false
	for _, de := range entries {
		name := de.Name()
		full := filepath.Join(p.Incoming(), name)
		fi, err := os.Lstat(full)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return fmt.Errorf("release incoming: stat %s: %w", name, err)
		}
		if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
			continue
		}
		fd, err := syscall.Open(full, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
		if err != nil {
			if errors.Is(err, syscall.ENOENT) {
				continue
			}
			return fmt.Errorf("release incoming: open %s: %w", name, err)
		}
		f := os.NewFile(uintptr(fd), full)
		var flockErr error
		for {
			flockErr = syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB)
			if !errors.Is(flockErr, syscall.EINTR) {
				break
			}
		}
		if flockErr != nil {
			_ = f.Close()
			if errors.Is(flockErr, syscall.EWOULDBLOCK) || errors.Is(flockErr, syscall.EAGAIN) {
				continue
			}
			return fmt.Errorf("release incoming: lock %s: %w", name, flockErr)
		}
		rmErr := os.RemoveAll(full)
		_ = syscall.Flock(fd, syscall.LOCK_UN)
		_ = f.Close()
		if rmErr != nil {
			return fmt.Errorf("release incoming: remove %s: %w", name, rmErr)
		}
		removed = true
	}
	if removed {
		if err := syncDir(p.Incoming()); err != nil {
			return err
		}
	}
	return nil
}

func stageSetDir(dir string, mode os.FileMode) error {
	if err := os.Chmod(dir, mode); err != nil {
		return fmt.Errorf("release stage: chmod %s: %w", dir, err)
	}
	if os.Geteuid() == 0 {
		if err := os.Chown(dir, 0, 0); err != nil {
			return fmt.Errorf("release stage: chown %s: %w", dir, err)
		}
	}
	return nil
}

func stageFlock(f *os.File) error {
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return nil
		}
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		return fmt.Errorf("release stage: lock upload dir: %w", err)
	}
}

func stageFreeBytes(dir string) (uint64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, fmt.Errorf("release stage: statfs %s: %w", dir, err)
	}
	return uint64(st.Bavail) * uint64(st.Bsize), nil
}

func stageCheckFreeBefore(p Paths, archiveLimit int64) error {
	avail, err := stageFreeBytes(p.Incoming())
	if err != nil {
		return err
	}
	need := uint64(stageFreeBeforeBytes)
	if uint64(archiveLimit) < need {
		need = uint64(archiveLimit)
	}
	if avail < need {
		return fmt.Errorf("release stage: not enough free space: have %d bytes, need %d", avail, need)
	}
	return nil
}

func stageCheckFreeAfter(p Paths, archiveSize int64) error {
	avail, err := stageFreeBytes(p.Incoming())
	if err != nil {
		return err
	}
	need := uint64(archiveSize) * 2
	if avail <= need {
		return fmt.Errorf("release stage: not enough free space after copy: have %d bytes, need more than %d", avail, need)
	}
	return nil
}

func stageCopyInput(ctx context.Context, in io.Reader, dstPath string, limit int64) (int64, string, error) {
	f, err := os.OpenFile(dstPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		return 0, "", fmt.Errorf("release stage: create archive file: %w", err)
	}
	ok := false
	defer func() {
		if !ok {
			_ = f.Close()
		}
	}()
	if err := f.Chmod(0o600); err != nil {
		return 0, "", fmt.Errorf("release stage: chmod archive file: %w", err)
	}
	if os.Geteuid() == 0 {
		if err := f.Chown(0, 0); err != nil {
			return 0, "", fmt.Errorf("release stage: chown archive file: %w", err)
		}
	}
	h := sha256.New()
	buf := make([]byte, 32<<10)
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return 0, "", err
		}
		n, rerr := in.Read(buf)
		if n > 0 {
			total += int64(n)
			if total > limit {
				return 0, "", archiveReject("archive exceeds archive_bytes limit")
			}
			if _, werr := f.Write(buf[:n]); werr != nil {
				return 0, "", fmt.Errorf("release stage: write archive file: %w", werr)
			}
			h.Write(buf[:n])
		}
		if rerr != nil {
			if rerr == io.EOF {
				break
			}
			if ctx.Err() != nil {
				return 0, "", ctx.Err()
			}
			return 0, "", fmt.Errorf("release stage: read archive input: %w", rerr)
		}
	}
	if err := f.Sync(); err != nil {
		return 0, "", fmt.Errorf("release stage: sync archive file: %w", err)
	}
	if err := f.Close(); err != nil {
		return 0, "", fmt.Errorf("release stage: close archive file: %w", err)
	}
	ok = true
	return total, hex.EncodeToString(h.Sum(nil)), nil
}

func stageExtract(ctx context.Context, stageDir, archivePath string, cfg *Config) (*Manifest, error) {
	f, err := os.Open(archivePath)
	if err != nil {
		return nil, fmt.Errorf("release stage: open archive: %w", err)
	}
	defer f.Close()
	br := bufio.NewReaderSize(f, 64<<10)
	magic, peekErr := br.Peek(2)
	if peekErr != nil && peekErr != io.EOF {
		return nil, fmt.Errorf("release stage: read archive: %w", peekErr)
	}
	isGzip := len(magic) == 2 && magic[0] == 0x1f && magic[1] == 0x8b
	var tr *tar.Reader
	var gz *gzip.Reader
	if isGzip {
		gz, err = gzip.NewReader(br)
		if err != nil {
			return nil, archiveReject("gzip: %v", err)
		}
		gz.Multistream(false)
		tr = tar.NewReader(gz)
	} else {
		tr = tar.NewReader(br)
	}

	root, err := os.OpenRoot(stageDir)
	if err != nil {
		return nil, fmt.Errorf("release stage: open stage root: %w", err)
	}
	defer root.Close()

	maxEntries := cfg.Limits.Files * 4
	filesSeen := make(map[string]bool)
	dirsSeen := make(map[string]string) // lower-case path to the path created
	explicitSeen := make(map[string]bool)
	extracted := make(map[string]string)
	var manifest *Manifest
	entryCount := 0
	fileCount := 0
	var totalBytes int64
	buf := make([]byte, 32<<10)

	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, archiveReject("tar: %v", err)
		}
		switch h.Typeflag {
		case tar.TypeXGlobalHeader, tar.TypeXHeader:
			if h.Size > 0 {
				if totalBytes+h.Size > cfg.Limits.ArchiveBytes {
					return nil, archiveReject("unpacked bytes exceed archive_bytes limit")
				}
				if _, err := io.CopyN(io.Discard, tr, h.Size); err != nil {
					return nil, archiveReject("tar metadata header: %v", err)
				}
				totalBytes += h.Size
			}
			continue
		case tar.TypeReg, tar.TypeRegA, tar.TypeDir:
		default:
			return nil, archiveReject("unsupported tar entry type %d for %q", h.Typeflag, h.Name)
		}

		entryCount++
		if entryCount > maxEntries {
			return nil, archiveReject("too many archive entries")
		}
		isDir := h.Typeflag == tar.TypeDir
		name := h.Name
		if isDir {
			name = strings.TrimSuffix(name, "/")
		} else if strings.HasSuffix(name, "/") {
			return nil, archiveReject("invalid file path %q", h.Name)
		}
		if err := archiveValidatePath(name); err != nil {
			return nil, archiveReject("%v", err)
		}
		lower := strings.ToLower(name)
		if explicitSeen[lower] {
			return nil, archiveReject("duplicate entry %q", name)
		}
		explicitSeen[lower] = true

		if name == archiveManifestName {
			if isDir {
				return nil, archiveReject("%s must be a regular file", archiveManifestName)
			}
		} else if name == "server" || name == "web" {
			if !isDir {
				return nil, archiveReject("%q must be a directory", name)
			}
		} else if !strings.HasPrefix(name, "server/") && !strings.HasPrefix(name, "web/") {
			return nil, archiveReject("unexpected path %q", name)
		}

		parts := strings.Split(name, "/")
		for i := 1; i < len(parts); i++ {
			anc := strings.ToLower(strings.Join(parts[:i], "/"))
			if filesSeen[anc] {
				return nil, archiveReject("path %q is both a file and a directory", anc)
			}
		}

		if isDir {
			if filesSeen[lower] {
				return nil, archiveReject("path %q is both a file and a directory", name)
			}
			if h.Size != 0 {
				return nil, archiveReject("directory %q has non-zero size", name)
			}
			if err := stageEnsureDirs(root, parts, true, dirsSeen, &entryCount, maxEntries); err != nil {
				return nil, err
			}
			continue
		}

		if dirsSeen[lower] != "" {
			return nil, archiveReject("path %q is both a file and a directory", name)
		}
		if err := stageEnsureDirs(root, parts[:len(parts)-1], false, dirsSeen, &entryCount, maxEntries); err != nil {
			return nil, err
		}
		filesSeen[lower] = true

		if h.Size < 0 {
			return nil, archiveReject("negative size for %q", name)
		}
		if name == archiveManifestName {
			if h.Size > archiveMaxManifestSize {
				return nil, archiveReject("%s exceeds %d bytes", archiveManifestName, archiveMaxManifestSize)
			}
			if totalBytes+h.Size > cfg.Limits.ArchiveBytes {
				return nil, archiveReject("unpacked bytes exceed archive_bytes limit")
			}
			data := make([]byte, h.Size)
			if err := stageReadExact(ctx, tr, data); err != nil {
				return nil, err
			}
			m, err := ParseManifest(data)
			if err != nil {
				return nil, err
			}
			manifest = m
			if err := stageWriteBytes(root, name, data, 0o644); err != nil {
				return nil, err
			}
			totalBytes += h.Size
			continue
		}

		fileCount++
		if fileCount > cfg.Limits.Files {
			return nil, archiveReject("too many files")
		}
		if h.Size > cfg.Limits.FileBytes {
			return nil, archiveReject("file %q exceeds file_bytes limit", name)
		}
		if totalBytes+h.Size > cfg.Limits.ArchiveBytes {
			return nil, archiveReject("unpacked bytes exceed archive_bytes limit")
		}
		mode := os.FileMode(0o644)
		if strings.HasPrefix(name, "server/") {
			mode = 0o755
		}
		target, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, mode)
		if err != nil {
			if errors.Is(err, fs.ErrExist) {
				return nil, archiveReject("duplicate entry %q", name)
			}
			return nil, fmt.Errorf("release stage: create %s: %w", name, err)
		}
		if err := target.Chmod(mode); err != nil {
			_ = target.Close()
			return nil, fmt.Errorf("release stage: chmod %s: %w", name, err)
		}
		if os.Geteuid() == 0 {
			if err := target.Chown(0, 0); err != nil {
				_ = target.Close()
				return nil, fmt.Errorf("release stage: chown %s: %w", name, err)
			}
		}
		hsh := sha256.New()
		remaining := h.Size
		for remaining > 0 {
			if err := ctx.Err(); err != nil {
				_ = target.Close()
				return nil, err
			}
			want := int64(len(buf))
			if remaining < want {
				want = remaining
			}
			n, rerr := tr.Read(buf[:want])
			if n > 0 {
				if _, werr := target.Write(buf[:n]); werr != nil {
					_ = target.Close()
					return nil, fmt.Errorf("release stage: write %s: %w", name, werr)
				}
				hsh.Write(buf[:n])
				remaining -= int64(n)
				totalBytes += int64(n)
				if totalBytes > cfg.Limits.ArchiveBytes {
					_ = target.Close()
					return nil, archiveReject("unpacked bytes exceed archive_bytes limit")
				}
			}
			if rerr != nil {
				if rerr == io.EOF {
					if remaining > 0 {
						_ = target.Close()
						return nil, archiveReject("truncated entry %q", name)
					}
					break
				}
				_ = target.Close()
				return nil, archiveReject("tar entry %q: %v", name, rerr)
			}
		}
		if err := target.Sync(); err != nil {
			_ = target.Close()
			return nil, fmt.Errorf("release stage: sync %s: %w", name, err)
		}
		if err := target.Close(); err != nil {
			return nil, fmt.Errorf("release stage: close %s: %w", name, err)
		}
		extracted[name] = hex.EncodeToString(hsh.Sum(nil))
	}

	if gz != nil {
		if err := stageCheckPadding(ctx, gz, cfg.Limits.ArchiveBytes); err != nil {
			return nil, err
		}
		if err := gz.Close(); err != nil {
			return nil, archiveReject("gzip: %v", err)
		}
		if _, err := br.Peek(1); err == nil {
			return nil, archiveReject("trailing data after gzip stream")
		} else if !errors.Is(err, io.EOF) {
			return nil, archiveReject("gzip trailing data: %v", err)
		}
	} else {
		if err := stageCheckPadding(ctx, br, cfg.Limits.ArchiveBytes); err != nil {
			return nil, err
		}
	}

	if manifest == nil {
		return nil, archiveReject("missing %s", archiveManifestName)
	}
	if err := archiveVerifyManifestRules(cfg, manifest); err != nil {
		return nil, err
	}
	if len(extracted) != len(manifest.Files) {
		for name := range manifest.Files {
			if _, ok := extracted[name]; !ok {
				return nil, archiveReject("missing file %q", name)
			}
		}
		for name := range extracted {
			if _, ok := manifest.Files[name]; !ok {
				return nil, archiveReject("unexpected file %q", name)
			}
		}
		return nil, archiveReject("file list does not match manifest")
	}
	for name, want := range manifest.Files {
		got, ok := extracted[name]
		if !ok {
			return nil, archiveReject("missing file %q", name)
		}
		if got != want {
			return nil, archiveReject("hash mismatch for %q", name)
		}
	}
	for name := range extracted {
		if _, ok := manifest.Files[name]; !ok {
			return nil, archiveReject("unexpected file %q", name)
		}
	}
	return manifest, nil
}

// stageCheckPadding reads what follows the end of the tar. Zero padding is
// normal; anything else, or more than limit bytes, is rejected.
func stageCheckPadding(ctx context.Context, r io.Reader, limit int64) error {
	buf := make([]byte, 32<<10)
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, err := r.Read(buf)
		total += int64(n)
		if total > limit {
			return archiveReject("too much padding after tar end")
		}
		for _, b := range buf[:n] {
			if b != 0 {
				return archiveReject("non-zero data after tar end")
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return archiveReject("data after tar end: %v", err)
		}
	}
}

func stageEnsureDirs(root *os.Root, parts []string, explicitTarget bool, dirsSeen map[string]string, entryCount *int, maxEntries int) error {
	for i := range parts {
		name := strings.Join(parts[:i+1], "/")
		lower := strings.ToLower(name)
		isExplicitTarget := explicitTarget && i == len(parts)-1
		if created := dirsSeen[lower]; created != "" && created != name {
			return archiveReject("paths %q and %q differ only in case", created, name)
		} else if created == "" {
			if err := root.Mkdir(name, 0o755); err != nil {
				return fmt.Errorf("release stage: mkdir %s: %w", name, err)
			}
			if err := root.Chmod(name, 0o755); err != nil {
				return fmt.Errorf("release stage: chmod %s: %w", name, err)
			}
			if os.Geteuid() == 0 {
				if err := root.Chown(name, 0, 0); err != nil {
					return fmt.Errorf("release stage: chown %s: %w", name, err)
				}
			}
			dirsSeen[lower] = name
			if !isExplicitTarget {
				*entryCount = *entryCount + 1
				if *entryCount > maxEntries {
					return archiveReject("too many archive entries")
				}
			}
		} else if isExplicitTarget {
			if err := root.Chmod(name, 0o755); err != nil {
				return fmt.Errorf("release stage: chmod %s: %w", name, err)
			}
		}
	}
	return nil
}

func stageReadExact(ctx context.Context, tr *tar.Reader, data []byte) error {
	off := 0
	for off < len(data) {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, err := tr.Read(data[off:])
		off += n
		if err != nil {
			if err == io.EOF {
				if off < len(data) {
					return archiveReject("truncated manifest")
				}
				break
			}
			return archiveReject("manifest: %v", err)
		}
	}
	return nil
}

func stageWriteBytes(root *os.Root, name string, data []byte, mode os.FileMode) error {
	f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, mode)
	if err != nil {
		return fmt.Errorf("release stage: create %s: %w", name, err)
	}
	if err := f.Chmod(mode); err != nil {
		_ = f.Close()
		return fmt.Errorf("release stage: chmod %s: %w", name, err)
	}
	if os.Geteuid() == 0 {
		if err := f.Chown(0, 0); err != nil {
			_ = f.Close()
			return fmt.Errorf("release stage: chown %s: %w", name, err)
		}
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return fmt.Errorf("release stage: write %s: %w", name, err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("release stage: sync %s: %w", name, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("release stage: close %s: %w", name, err)
	}
	return nil
}

func stageSyncTree(dir string) error {
	var dirs []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			dirs = append(dirs, p)
			return nil
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("release stage: unexpected non-regular file %s", p)
		}
		f, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
		if err != nil {
			return fmt.Errorf("release stage: open %s: %w", p, err)
		}
		syncErr := f.Sync()
		closeErr := f.Close()
		if syncErr != nil {
			return fmt.Errorf("release stage: sync %s: %w", p, syncErr)
		}
		if closeErr != nil {
			return fmt.Errorf("release stage: close %s: %w", p, closeErr)
		}
		return nil
	})
	if err != nil {
		return err
	}
	sort.Sort(sort.Reverse(sort.StringSlice(dirs)))
	for _, d := range dirs {
		if err := syncDir(d); err != nil {
			return err
		}
	}
	return nil
}
