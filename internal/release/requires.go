package release

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

const (
	maxRequireForms       = 64
	maxRequireFormVersion = 1_000_000
)

var (
	semverCorePattern    = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)
	requireFormIDPattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
)

// Requires declares what a release needs from the Peekaboo service.
type Requires struct {
	AddonVersion string        `json:"addon_version"`
	Forms        []RequireForm `json:"forms"`
}

// RequireForm names one feedback form version the release expects to be
// registered when it is staged.
type RequireForm struct {
	ID      string `json:"id"`
	Version int    `json:"version"`
}

type versionCore struct {
	major, minor, patch uint64
}

func parseSemverCore(s string) (versionCore, bool) {
	if !semverCorePattern.MatchString(s) {
		return versionCore{}, false
	}
	parts := strings.Split(s, ".")
	var out versionCore
	var nums [3]uint64
	for i, p := range parts {
		n, err := strconv.ParseUint(p, 10, 64)
		if err != nil {
			return versionCore{}, false
		}
		nums[i] = n
	}
	out.major, out.minor, out.patch = nums[0], nums[1], nums[2]
	return out, true
}

func (v versionCore) compare(other versionCore) int {
	switch {
	case v.major != other.major:
		if v.major < other.major {
			return -1
		}
		return 1
	case v.minor != other.minor:
		if v.minor < other.minor {
			return -1
		}
		return 1
	case v.patch != other.patch:
		if v.patch < other.patch {
			return -1
		}
		return 1
	}
	return 0
}

// ValidateRequires checks a requires object and returns a descriptive error.
func ValidateRequires(r *Requires) error {
	if r == nil {
		return fmt.Errorf("requires is nil")
	}
	if _, ok := parseSemverCore(r.AddonVersion); !ok {
		return fmt.Errorf("addon_version must be x.y.z")
	}
	if len(r.Forms) > maxRequireForms {
		return fmt.Errorf("forms exceeds %d entries", maxRequireForms)
	}
	seen := make(map[string]bool, len(r.Forms))
	for _, f := range r.Forms {
		if !requireFormIDPattern.MatchString(f.ID) {
			return fmt.Errorf("form id %q is invalid", f.ID)
		}
		if seen[f.ID] {
			return fmt.Errorf("duplicate form id %q", f.ID)
		}
		seen[f.ID] = true
		if f.Version < 1 || f.Version > maxRequireFormVersion {
			return fmt.Errorf("form %q version %d must be between 1 and %d", f.ID, f.Version, maxRequireFormVersion)
		}
	}
	return nil
}

// normalizeRequires validates a copy of r and sorts its forms by id so packed
// output is deterministic. It returns nil when r is nil and sets an empty
// non-nil forms list when no forms are required.
func normalizeRequires(r *Requires) (*Requires, error) {
	if r == nil {
		return nil, nil
	}
	if err := ValidateRequires(r); err != nil {
		return nil, err
	}
	out := &Requires{AddonVersion: r.AddonVersion, Forms: make([]RequireForm, len(r.Forms))}
	copy(out.Forms, r.Forms)
	sort.Slice(out.Forms, func(i, j int) bool { return out.Forms[i].ID < out.Forms[j].ID })
	return out, nil
}

func archiveJSONRequires(dec *json.Decoder) (*Requires, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, archiveReject("manifest requires: %v", err)
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return nil, archiveReject("manifest requires must be an object")
	}
	r := &Requires{Forms: make([]RequireForm, 0)}
	seen := make(map[string]bool)
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return nil, archiveReject("manifest requires: %v", err)
		}
		key, ok := kt.(string)
		if !ok {
			return nil, archiveReject("manifest requires key is not a string")
		}
		if seen[key] {
			return nil, archiveReject("manifest requires: duplicate key %q", key)
		}
		seen[key] = true
		switch key {
		case "addon_version":
			s, err := archiveJSONString(dec)
			if err != nil {
				return nil, archiveReject("manifest requires addon_version: %v", err)
			}
			r.AddonVersion = s
		case "forms":
			forms, err := archiveJSONRequireForms(dec)
			if err != nil {
				return nil, err
			}
			r.Forms = forms
		default:
			return nil, archiveReject("manifest requires: unknown key %q", key)
		}
	}
	end, err := dec.Token()
	if err != nil {
		return nil, archiveReject("manifest requires: %v", err)
	}
	if d, ok := end.(json.Delim); !ok || d != '}' {
		return nil, archiveReject("manifest requires: malformed object")
	}
	for _, k := range []string{"addon_version", "forms"} {
		if !seen[k] {
			return nil, archiveReject("manifest requires: missing %q", k)
		}
	}
	if err := ValidateRequires(r); err != nil {
		return nil, archiveReject("manifest requires: %v", err)
	}
	return r, nil
}

func archiveJSONRequireForms(dec *json.Decoder) ([]RequireForm, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, archiveReject("manifest requires forms: %v", err)
	}
	if d, ok := tok.(json.Delim); !ok || d != '[' {
		return nil, archiveReject("manifest requires forms must be an array")
	}
	forms := make([]RequireForm, 0)
	for dec.More() {
		if len(forms) >= maxRequireForms {
			return nil, archiveReject("manifest requires forms exceeds %d entries", maxRequireForms)
		}
		form, err := archiveJSONRequireForm(dec)
		if err != nil {
			return nil, err
		}
		forms = append(forms, form)
	}
	end, err := dec.Token()
	if err != nil {
		return nil, archiveReject("manifest requires forms: %v", err)
	}
	if d, ok := end.(json.Delim); !ok || d != ']' {
		return nil, archiveReject("manifest requires forms: malformed array")
	}
	return forms, nil
}

func archiveJSONRequireForm(dec *json.Decoder) (RequireForm, error) {
	var f RequireForm
	tok, err := dec.Token()
	if err != nil {
		return f, archiveReject("manifest requires form: %v", err)
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return f, archiveReject("manifest requires form must be an object")
	}
	seen := make(map[string]bool)
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return f, archiveReject("manifest requires form: %v", err)
		}
		key, ok := kt.(string)
		if !ok {
			return f, archiveReject("manifest requires form key is not a string")
		}
		if seen[key] {
			return f, archiveReject("manifest requires form: duplicate key %q", key)
		}
		seen[key] = true
		switch key {
		case "id":
			s, err := archiveJSONString(dec)
			if err != nil {
				return f, archiveReject("manifest requires form id: %v", err)
			}
			f.ID = s
		case "version":
			n, err := archiveJSONInt(dec)
			if err != nil {
				return f, archiveReject("manifest requires form version: %v", err)
			}
			f.Version = n
		default:
			return f, archiveReject("manifest requires form: unknown key %q", key)
		}
	}
	end, err := dec.Token()
	if err != nil {
		return f, archiveReject("manifest requires form: %v", err)
	}
	if d, ok := end.(json.Delim); !ok || d != '}' {
		return f, archiveReject("manifest requires form: malformed object")
	}
	for _, k := range []string{"id", "version"} {
		if !seen[k] {
			return f, archiveReject("manifest requires form: missing %q", k)
		}
	}
	return f, nil
}
