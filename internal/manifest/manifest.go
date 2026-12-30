// Package manifest parses, validates, canonicalises and hashes peekaboo.json
// game manifests.
package manifest

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

// MaxSize is the largest manifest document accepted (256 KiB).
const MaxSize = 256 * 1024

// Field types, capabilities, roles and other closed vocabularies.
const (
	TypeBool   = "bool"
	TypeInt    = "int"
	TypeFloat  = "float"
	TypeString = "string"
	TypeEnum   = "enum"
)

// ValidationError is a manifest rejection with a dotted JSON pointer path.
type ValidationError struct {
	Path string
	Msg  string
}

func (e *ValidationError) Error() string {
	if e.Path == "" {
		return e.Msg
	}
	return e.Path + ": " + e.Msg
}

func valErr(path, msg string) *ValidationError {
	return &ValidationError{Path: path, Msg: msg}
}

// Manifest is the typed peekaboo.json document.
type Manifest struct {
	ManifestVersion  int               `json:"manifest_version"`
	GameID           string            `json:"game_id"`
	DisplayName      string            `json:"display_name"`
	Capabilities     []string          `json:"capabilities"`
	PlayerIdentity   string            `json:"player_identity"`
	Labels           map[string]string `json:"labels"`
	Activities       []Activity        `json:"activities"`
	RoundFlags       []RoundFlag       `json:"round_flags"`
	Metrics          []Metric          `json:"metrics"`
	Events           []EventDecl       `json:"events"`
	RoomFields       map[string]Field  `json:"room_fields"`
	PlayerFields     map[string]Field  `json:"player_fields"`
	Commands         []CommandDecl     `json:"commands"`
	StandardCommands []string          `json:"standard_commands"`
	Client           *Client           `json:"client"`
	Reports          []json.RawMessage `json:"reports"`
	Feedback         []FeedbackForm    `json:"feedback"`
}

// FeedbackForm is one versioned player feedback form declaration.
type FeedbackForm struct {
	ID        string             `json:"id"`
	Version   int                `json:"version"`
	Label     string             `json:"label,omitempty"`
	Headline  string             `json:"headline,omitempty"`
	Anonymous bool               `json:"anonymous,omitempty"`
	Questions []FeedbackQuestion `json:"questions"`
}

// FeedbackQuestion is one question in a feedback form.
type FeedbackQuestion struct {
	Key    string   `json:"key"`
	Type   string   `json:"type"`
	Label  string   `json:"label,omitempty"`
	Min    *int64   `json:"min,omitempty"`
	Max    *int64   `json:"max,omitempty"`
	MaxLen *int     `json:"max_len,omitempty"`
	Values []string `json:"values,omitempty"`
}

// Field is one declared field, event prop or command arg.
type Field struct {
	Type     string   `json:"type"`
	MaxLen   *int     `json:"max_len,omitempty"`
	Values   []string `json:"values,omitempty"`
	Label    string   `json:"label,omitempty"`
	Optional bool     `json:"optional,omitempty"`
}

// Stat is a declared per-activity stat.
type Stat struct {
	Key    string   `json:"key"`
	Label  string   `json:"label,omitempty"`
	Type   string   `json:"type"`
	MaxLen *int     `json:"max_len,omitempty"`
	Values []string `json:"values,omitempty"`
}

// Activity is one game activity declaration.
type Activity struct {
	ID             string `json:"id"`
	Label          string `json:"label,omitempty"`
	RulesVersion   string `json:"rules_version"`
	ScoreDirection string `json:"score_direction,omitempty"`
	Stats          []Stat `json:"stats,omitempty"`
}

// RoundFlag is a declared round-level flag.
type RoundFlag struct {
	Key   string `json:"key"`
	Label string `json:"label,omitempty"`
}

// Metric is a declared custom gauge metric.
type Metric struct {
	Key   string `json:"key"`
	Label string `json:"label,omitempty"`
	Unit  string `json:"unit,omitempty"`
}

// EventDecl is a declared custom `game.*` event.
type EventDecl struct {
	Name    string           `json:"name"`
	Version int              `json:"version"`
	Props   map[string]Field `json:"props,omitempty"`
}

// CommandDecl is a declared game command.
type CommandDecl struct {
	Name      string           `json:"name"`
	Label     string           `json:"label,omitempty"`
	Scope     string           `json:"scope"`
	Role      string           `json:"role"`
	Danger    string           `json:"danger,omitempty"`
	TimeoutMS int              `json:"timeout_ms,omitempty"`
	Args      map[string]Field `json:"args,omitempty"`
}

// Client holds the client-telemetry declarations.
type Client struct {
	Consent Consent     `json:"consent"`
	Screens []string    `json:"screens,omitempty"`
	Funnel  []string    `json:"funnel,omitempty"`
	Events  []EventDecl `json:"events,omitempty"`
}

// Consent holds the per-class defaults.
type Consent struct {
	Analytics   string `json:"analytics"`
	Diagnostics string `json:"diagnostics,omitempty"`
}

// ActivityDefinitions maps an activity to its definition hash.
type ActivityDefinitions map[string]string

// ActivityRulesKey is the map key used for (activity, rules_version).
func ActivityRulesKey(activity, rulesVersion string) string {
	return activity + "@" + rulesVersion
}

// Parse validates data and returns the typed manifest with defaults applied.
func Parse(data []byte) (*Manifest, error) {
	if err := Validate(data); err != nil {
		return nil, err
	}
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("manifest: decode: %w", err)
	}
	if m.PlayerIdentity == "" {
		m.PlayerIdentity = "seat"
	}
	for i := range m.Activities {
		if m.Activities[i].ScoreDirection == "" {
			m.Activities[i].ScoreDirection = "higher"
		}
	}
	for i := range m.Events {
		if m.Events[i].Version == 0 {
			m.Events[i].Version = 1
		}
	}
	for i := range m.Commands {
		if m.Commands[i].Danger == "" {
			m.Commands[i].Danger = "low"
		}
		if m.Commands[i].TimeoutMS == 0 {
			m.Commands[i].TimeoutMS = 10000
		}
	}
	if m.Client != nil {
		if m.Client.Consent.Diagnostics == "" {
			m.Client.Consent.Diagnostics = "opt_out"
		}
		for i := range m.Client.Events {
			if m.Client.Events[i].Version == 0 {
				m.Client.Events[i].Version = 1
			}
		}
	}
	return &m, nil
}

// Validate checks data against every manifest rule. The error, if any, is a
// *ValidationError.
func Validate(data []byte) error {
	if len(data) > MaxSize {
		return valErr("", fmt.Sprintf("manifest exceeds %d bytes", MaxSize))
	}
	v, err := decodeJSON(data)
	if err != nil {
		return valErr("", "invalid JSON: "+err.Error())
	}
	if ve := validateManifest(v); ve != nil {
		return ve
	}
	return nil
}

func decodeJSON(data []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		if err == nil {
			return nil, errors.New("trailing data after JSON value")
		}
		return nil, err
	}
	return v, nil
}

// Canonical returns the canonical JSON encoding: object keys sorted, no
// insignificant whitespace, strings unescaped except as JSON requires.
func Canonical(data []byte) ([]byte, error) {
	v, err := decodeJSON(data)
	if err != nil {
		return nil, err
	}
	return canonicalValue(v)
}

func canonicalValue(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// Hash returns "sha256:" + hex(sha256(canonical JSON)).
func Hash(data []byte) (string, error) {
	c, err := Canonical(data)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(c)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

// FeedbackForm returns the form with the given id and version, or nil.
func (m *Manifest) FeedbackForm(id string, version int) *FeedbackForm {
	for i := range m.Feedback {
		f := &m.Feedback[i]
		if f.ID == id && f.Version == version {
			return f
		}
	}
	return nil
}

// FeedbackDefinition returns the canonical JSON definition and its hash.
func FeedbackDefinition(f FeedbackForm) (definition, hash string, err error) {
	raw, err := json.Marshal(f)
	if err != nil {
		return "", "", err
	}
	c, err := Canonical(raw)
	if err != nil {
		return "", "", err
	}
	h, err := Hash(c)
	if err != nil {
		return "", "", err
	}
	return string(c), h, nil
}

// ActivityDefinitionHash hashes one activity definition canonically.
func ActivityDefinitionHash(a Activity) (string, error) {
	raw, err := json.Marshal(a)
	if err != nil {
		return "", err
	}
	return Hash(raw)
}

// CheckRulesVersion rejects an activity whose (activity, rules_version) pair
// was already registered with a different definition hash. The existing map
// is keyed by ActivityRulesKey(activity, rules_version).
func CheckRulesVersion(existing map[string]string, m *Manifest) error {
	if m == nil {
		return errors.New("manifest: nil manifest")
	}
	for _, a := range m.Activities {
		h, err := ActivityDefinitionHash(a)
		if err != nil {
			return err
		}
		key := ActivityRulesKey(a.ID, a.RulesVersion)
		if prev, ok := existing[key]; ok && prev != h {
			return fmt.Errorf("manifest: activity %q rules_version %q already registered with a different definition", a.ID, a.RulesVersion)
		}
	}
	return nil
}

// HasCapability reports whether the manifest declares capability c.
func (m *Manifest) HasCapability(c string) bool {
	for _, got := range m.Capabilities {
		if got == c {
			return true
		}
	}
	return false
}

// IsReservedKey reports whether key is one of the reserved PII keys from
// the reserved-key list (comparison is case-insensitive).
func IsReservedKey(key string) bool {
	switch strings.ToLower(key) {
	case "name", "player_name", "display_name", "username", "code", "lobby_code",
		"room_code", "ip", "ip_address", "address", "token", "session_token", "email":
		return true
	}
	return false
}
