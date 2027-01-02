package release

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"
)

// ErrRejected marks an archive that failed validation. Errors that do not
// wrap ErrRejected are internal failures.
var ErrRejected = errors.New("release archive rejected")

const (
	archiveSchema          = 1
	archiveManifestName    = "release.json"
	archiveMaxManifestSize = 1 << 20
	archiveMaxDepth        = 8
	archiveMetadataBytes   = 1024
)

// Manifest is the parsed release.json stored in every release archive.
type Manifest struct {
	Schema   int               `json:"schema"`
	Commit   string            `json:"commit"`
	Metadata string            `json:"metadata"`
	Requires *Requires         `json:"requires,omitempty"`
	Files    map[string]string `json:"files"`
}

func archiveReject(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrRejected, fmt.Sprintf(format, args...))
}

// ParseManifest strictly decodes a release.json manifest. Unknown keys,
// duplicate keys, invalid values and invalid paths are rejected.
func ParseManifest(data []byte) (*Manifest, error) {
	if !utf8.Valid(data) {
		return nil, archiveReject("manifest is not valid UTF-8")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()

	tok, err := dec.Token()
	if err != nil {
		return nil, archiveReject("manifest: %v", err)
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return nil, archiveReject("manifest must be a JSON object")
	}

	m := &Manifest{}
	seen := make(map[string]bool)
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return nil, archiveReject("manifest: %v", err)
		}
		key, ok := kt.(string)
		if !ok {
			return nil, archiveReject("manifest key is not a string")
		}
		if seen[key] {
			return nil, archiveReject("manifest: duplicate key %q", key)
		}
		seen[key] = true
		switch key {
		case "schema":
			n, err := archiveJSONInt(dec)
			if err != nil {
				return nil, archiveReject("manifest schema: %v", err)
			}
			m.Schema = n
		case "commit":
			s, err := archiveJSONString(dec)
			if err != nil {
				return nil, archiveReject("manifest commit: %v", err)
			}
			m.Commit = s
		case "metadata":
			s, err := archiveJSONString(dec)
			if err != nil {
				return nil, archiveReject("manifest metadata: %v", err)
			}
			m.Metadata = s
		case "requires":
			req, err := archiveJSONRequires(dec)
			if err != nil {
				return nil, err
			}
			m.Requires = req
		case "files":
			files, err := archiveJSONFiles(dec)
			if err != nil {
				return nil, err
			}
			m.Files = files
		default:
			return nil, archiveReject("manifest: unknown key %q", key)
		}
	}
	end, err := dec.Token()
	if err != nil {
		return nil, archiveReject("manifest: %v", err)
	}
	if d, ok := end.(json.Delim); !ok || d != '}' {
		return nil, archiveReject("manifest: malformed object")
	}
	if _, err := dec.Token(); err != io.EOF {
		if err == nil {
			return nil, archiveReject("manifest: trailing data")
		}
		return nil, archiveReject("manifest: trailing data: %v", err)
	}

	for _, k := range []string{"schema", "commit", "metadata", "files"} {
		if !seen[k] {
			return nil, archiveReject("manifest: missing %q", k)
		}
	}
	if m.Schema != archiveSchema {
		return nil, archiveReject("manifest: unsupported schema %d", m.Schema)
	}
	if err := archiveValidateCommit(m.Commit); err != nil {
		return nil, archiveReject("manifest: %v", err)
	}
	if err := archiveValidateMetadata(m.Metadata); err != nil {
		return nil, archiveReject("manifest: %v", err)
	}
	if m.Files == nil {
		return nil, archiveReject("manifest: files must be an object")
	}
	return m, nil
}

func archiveJSONString(dec *json.Decoder) (string, error) {
	tok, err := dec.Token()
	if err != nil {
		return "", err
	}
	s, ok := tok.(string)
	if !ok {
		return "", fmt.Errorf("must be a string")
	}
	return s, nil
}

func archiveJSONInt(dec *json.Decoder) (int, error) {
	tok, err := dec.Token()
	if err != nil {
		return 0, err
	}
	num, ok := tok.(json.Number)
	if !ok {
		return 0, fmt.Errorf("must be an integer")
	}
	s := num.String()
	if strings.ContainsAny(s, ".eE") {
		return 0, fmt.Errorf("must be an integer")
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Errorf("must be an integer")
	}
	return n, nil
}

func archiveJSONFiles(dec *json.Decoder) (map[string]string, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, archiveReject("manifest files: %v", err)
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return nil, archiveReject("manifest files must be an object")
	}
	files := make(map[string]string)
	seenLower := make(map[string]string)
	for dec.More() {
		nameTok, err := dec.Token()
		if err != nil {
			return nil, archiveReject("manifest files: %v", err)
		}
		name, ok := nameTok.(string)
		if !ok {
			return nil, archiveReject("manifest files key is not a string")
		}
		if _, dup := files[name]; dup {
			return nil, archiveReject("manifest files: duplicate path %q", name)
		}
		lower := strings.ToLower(name)
		if prev, dup := seenLower[lower]; dup {
			return nil, archiveReject("manifest files: paths %q and %q differ only in case", prev, name)
		}
		hash, err := archiveJSONString(dec)
		if err != nil {
			return nil, archiveReject("manifest files: %s: %v", name, err)
		}
		if err := archiveValidateManifestPath(name); err != nil {
			return nil, archiveReject("manifest files: %v", err)
		}
		if err := archiveValidateHash(hash); err != nil {
			return nil, archiveReject("manifest files: %s: %v", name, err)
		}
		files[name] = hash
		seenLower[lower] = name
	}
	end, err := dec.Token()
	if err != nil {
		return nil, archiveReject("manifest files: %v", err)
	}
	if d, ok := end.(json.Delim); !ok || d != '}' {
		return nil, archiveReject("manifest files: malformed object")
	}
	return files, nil
}

func archiveValidateCommit(s string) error {
	if s == "unknown" {
		return nil
	}
	if len(s) < 7 || len(s) > 64 {
		return fmt.Errorf("commit must be \"unknown\" or 7 to 64 hex characters")
	}
	for i := 0; i < len(s); i++ {
		if !archiveIsHex(s[i]) {
			return fmt.Errorf("commit must be \"unknown\" or 7 to 64 hex characters")
		}
	}
	return nil
}

func archiveValidateMetadata(s string) error {
	if len(s) > archiveMetadataBytes {
		return fmt.Errorf("metadata exceeds %d bytes", archiveMetadataBytes)
	}
	if !utf8.ValidString(s) {
		return fmt.Errorf("metadata is not valid UTF-8")
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return fmt.Errorf("metadata contains control characters")
		}
	}
	return nil
}

func archiveValidateHash(s string) error {
	if len(s) != 64 {
		return fmt.Errorf("sha256 must be 64 lowercase hex characters")
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return fmt.Errorf("sha256 must be 64 lowercase hex characters")
		}
	}
	return nil
}

func archiveIsHex(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

func archiveValidatePath(p string) error {
	if p == "" {
		return fmt.Errorf("empty path")
	}
	if strings.ContainsRune(p, 0) {
		return fmt.Errorf("path contains NUL")
	}
	if strings.HasPrefix(p, "/") {
		return fmt.Errorf("absolute path %q", p)
	}
	parts := strings.Split(p, "/")
	if len(parts) > archiveMaxDepth {
		return fmt.Errorf("path %q exceeds depth %d", p, archiveMaxDepth)
	}
	for _, part := range parts {
		if part == "" || part[0] == '.' {
			return fmt.Errorf("invalid path %q", p)
		}
		for i := 0; i < len(part); i++ {
			c := part[i]
			ok := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') ||
				(c >= '0' && c <= '9') || c == '.' || c == '_' || c == '-'
			if !ok {
				return fmt.Errorf("invalid path %q", p)
			}
		}
	}
	return nil
}

func archiveValidateManifestPath(p string) error {
	if err := archiveValidatePath(p); err != nil {
		return err
	}
	if !strings.HasPrefix(p, "server/") && !strings.HasPrefix(p, "web/") {
		return fmt.Errorf("path %q must be under server/ or web/", p)
	}
	return nil
}

// archiveFileSHA256 returns the lowercase hex SHA-256 of r.
func archiveFileSHA256(r io.Reader) (string, error) {
	h := sha256.New()
	if _, err := io.Copy(h, r); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// VerifyRelease checks that every file in releases/<id> matches its
// release.json, with no extra files, links, missing or changed files.
func VerifyRelease(p Paths, cfg *Config, id string) error {
	if !ValidReleaseID(id) {
		return fmt.Errorf("verify release: invalid id %q", id)
	}
	if cfg == nil {
		return fmt.Errorf("verify release: nil config")
	}
	dir := p.Release(id)
	info, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("verify release %s: %w", id, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("verify release %s: release is not a directory", id)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("verify release %s: %w", id, err)
	}
	defer root.Close()

	mf, err := archiveVerifyReadManifest(root)
	if err != nil {
		return fmt.Errorf("verify release %s: %w", id, err)
	}
	if err := archiveVerifyManifestRules(cfg, mf); err != nil {
		return fmt.Errorf("verify release %s: %w", id, err)
	}

	seen := make(map[string]bool)
	err = fs.WalkDir(root.FS(), ".", func(name string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if name == "." {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return archiveReject("link %q", name)
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			return archiveReject("special file %q", name)
		}
		if name == archiveManifestName {
			return nil
		}
		want, ok := mf.Files[name]
		if !ok {
			return archiveReject("extra file %q", name)
		}
		f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
		if err != nil {
			return archiveReject("open %q: %v", name, err)
		}
		fi, err := f.Stat()
		if err != nil {
			f.Close()
			return fmt.Errorf("stat %q: %w", name, err)
		}
		if !fi.Mode().IsRegular() {
			f.Close()
			return archiveReject("%q is not a regular file", name)
		}
		got, err := archiveFileSHA256(f)
		closeErr := f.Close()
		if err != nil {
			return fmt.Errorf("hash %q: %w", name, err)
		}
		if closeErr != nil {
			return fmt.Errorf("close %q: %w", name, closeErr)
		}
		if got != want {
			return archiveReject("%q hash mismatch", name)
		}
		seen[name] = true
		return nil
	})
	if err != nil {
		return fmt.Errorf("verify release %s: %w", id, err)
	}
	for name := range mf.Files {
		if !seen[name] {
			return fmt.Errorf("verify release %s: %w", id, archiveReject("missing file %q", name))
		}
	}
	return nil
}

func archiveVerifyReadManifest(root *os.Root) (*Manifest, error) {
	f, err := root.OpenFile(archiveManifestName, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, archiveReject("missing %s: %v", archiveManifestName, err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat %s: %w", archiveManifestName, err)
	}
	if !fi.Mode().IsRegular() {
		return nil, archiveReject("%s is not a regular file", archiveManifestName)
	}
	data, err := io.ReadAll(io.LimitReader(f, archiveMaxManifestSize+1))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", archiveManifestName, err)
	}
	if len(data) > archiveMaxManifestSize {
		return nil, archiveReject("%s exceeds %d bytes", archiveManifestName, archiveMaxManifestSize)
	}
	return ParseManifest(data)
}

// LoadReleaseManifest reads and strictly parses the release.json of a staged
// release without verifying the release files.
func LoadReleaseManifest(cfg *Config, id string) (*Manifest, error) {
	if cfg == nil {
		return nil, fmt.Errorf("load release manifest: nil config")
	}
	if !ValidReleaseID(id) {
		return nil, fmt.Errorf("load release manifest: invalid id %q", id)
	}
	root, err := os.OpenRoot(NewPaths(cfg.Root).Release(id))
	if err != nil {
		return nil, fmt.Errorf("load release manifest %s: %w", id, err)
	}
	defer root.Close()
	mf, err := archiveVerifyReadManifest(root)
	if err != nil {
		return nil, fmt.Errorf("load release manifest %s: %w", id, err)
	}
	return mf, nil
}

func archiveVerifyManifestRules(cfg *Config, mf *Manifest) error {
	serverFiles := 0
	for name := range mf.Files {
		if strings.HasPrefix(name, "server/") {
			serverFiles++
		}
		if strings.HasPrefix(name, "web/") {
			if !cfg.Web {
				return archiveReject("web file %q but web is disabled", name)
			}
		}
	}
	if serverFiles == 0 {
		return archiveReject("no server/ files")
	}
	if cfg.Web {
		if _, ok := mf.Files["web/index.html"]; !ok {
			return archiveReject("web/index.html is required")
		}
	}
	return nil
}
