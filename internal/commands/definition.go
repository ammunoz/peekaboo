// Package commands implements Peekaboo's command catalog, validation,
// delivery, retry and result handling.
package commands

import (
	"fmt"
	"math"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/ammunoz/peekaboo/internal/manifest"
)

var opaqueIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// ArgSpec describes one typed command argument.
type ArgSpec struct {
	Type     string   `json:"type"`
	MaxLen   *int     `json:"max_len,omitempty"`
	Values   []string `json:"values,omitempty"`
	Label    string   `json:"label,omitempty"`
	Optional bool     `json:"optional,omitempty"`
}

// Definition is one command offered by a server, as returned by the list API.
type Definition struct {
	Name        string             `json:"name"`
	Label       string             `json:"label,omitempty"`
	Description string             `json:"description,omitempty"`
	Scope       string             `json:"scope"`
	Scopes      []string           `json:"scopes,omitempty"`
	Role        string             `json:"role"`
	Danger      string             `json:"danger"`
	TimeoutMS   int                `json:"timeout_ms"`
	Args        map[string]ArgSpec `json:"args"`
	Source      string             `json:"source"`
	Available   bool               `json:"available"`
	Reason      string             `json:"reason,omitempty"`
}

func intPtr(v int) *int { return &v }

func standardCatalog() map[string]Definition {
	return map[string]Definition{
		"kick": {
			Name: "kick", Label: "Kick player",
			Description: "Remove a player from their room.",
			Scope:       "player", Role: "moderator", Danger: "high", TimeoutMS: 10000,
			Source: "standard",
			Args: map[string]ArgSpec{
				"reason": {Type: manifest.TypeString, MaxLen: intPtr(120), Optional: true},
			},
		},
		"message": {
			Name: "message", Label: "Send message",
			Description: "Show a message to the whole server, a room or a player.",
			Scope:       "server", Scopes: []string{"server", "room", "player"},
			Role: "moderator", Danger: "low", TimeoutMS: 10000,
			Source: "standard",
			Args: map[string]ArgSpec{
				"text": {Type: manifest.TypeString, MaxLen: intPtr(200)},
			},
		},
		"close_room": {
			Name: "close_room", Label: "Close room",
			Description: "Close a room and disconnect its players.",
			Scope:       "room", Role: "operator", Danger: "high", TimeoutMS: 10000,
			Source: "standard",
			Args: map[string]ArgSpec{
				"reason": {Type: manifest.TypeString, MaxLen: intPtr(120), Optional: true},
			},
		},
		"end_round": {
			Name: "end_round", Label: "End round",
			Description: "End the current round in a room early.",
			Scope:       "room", Role: "moderator", Danger: "medium", TimeoutMS: 10000,
			Source: "standard",
			Args:   map[string]ArgSpec{},
		},
		"drain": {
			Name: "drain", Label: "Set draining",
			Description: "Stop or resume accepting new rooms.",
			Scope:       "server", Role: "operator", Danger: "medium", TimeoutMS: 10000,
			Source: "standard",
			Args: map[string]ArgSpec{
				"enabled": {Type: manifest.TypeBool},
			},
		},
		"maintenance": {
			Name: "maintenance", Label: "Set maintenance mode",
			Description: "Turn maintenance mode on or off for new players.",
			Scope:       "server", Role: "operator", Danger: "high", TimeoutMS: 10000,
			Source: "standard",
			Args: map[string]ArgSpec{
				"enabled":    {Type: manifest.TypeBool},
				"message":    {Type: manifest.TypeString, MaxLen: intPtr(200), Optional: true},
				"ends_at_ms": {Type: manifest.TypeInt, Optional: true},
			},
		},
	}
}

// IsCatalogueStandard reports whether name is one of the built-in standard
// command names.
func IsCatalogueStandard(name string) bool {
	_, ok := standardCatalog()[name]
	return ok
}

// DeclaredDefinitions returns the commands declared by a manifest (in manifest
// order: standard_commands first, then custom commands), without availability.
func DeclaredDefinitions(m *manifest.Manifest) []Definition {
	if m == nil {
		return []Definition{}
	}
	catalog := standardCatalog()
	out := make([]Definition, 0, len(m.StandardCommands)+len(m.Commands))
	seen := map[string]bool{}
	for _, name := range m.StandardCommands {
		def, ok := catalog[name]
		if !ok || seen[name] {
			continue
		}
		seen[name] = true
		def.Args = cloneArgs(def.Args)
		out = append(out, def)
	}
	for _, c := range m.Commands {
		if seen[c.Name] {
			continue
		}
		seen[c.Name] = true
		d := Definition{
			Name: c.Name, Label: c.Label,
			Scope: c.Scope, Role: c.Role, Danger: c.Danger,
			TimeoutMS: c.TimeoutMS, Source: "custom",
			Args: map[string]ArgSpec{},
		}
		if d.Label == "" {
			d.Label = c.Name
		}
		if d.Danger == "" {
			d.Danger = "low"
		}
		if d.TimeoutMS == 0 {
			d.TimeoutMS = 10000
		}
		for k, f := range c.Args {
			spec := ArgSpec{Type: f.Type, Values: append([]string(nil), f.Values...), Label: f.Label, Optional: f.Optional}
			if f.MaxLen != nil {
				v := *f.MaxLen
				spec.MaxLen = &v
			}
			d.Args[k] = spec
		}
		out = append(out, d)
	}
	return out
}

func cloneArgs(in map[string]ArgSpec) map[string]ArgSpec {
	out := make(map[string]ArgSpec, len(in))
	for k, v := range in {
		cp := v
		cp.Values = append([]string(nil), v.Values...)
		if v.MaxLen != nil {
			n := *v.MaxLen
			cp.MaxLen = &n
		}
		out[k] = cp
	}
	return out
}

func findDefinition(defs []Definition, name string) (Definition, bool) {
	for _, d := range defs {
		if d.Name == name {
			return d, true
		}
	}
	return Definition{}, false
}

// scopesFor returns the allowed target scopes for a command.
func scopesFor(def Definition) []string {
	if len(def.Scopes) > 0 {
		return def.Scopes
	}
	return []string{def.Scope}
}

// validateArgs strictly validates args against the definition. Unknown keys,
// wrong types, over-length strings and unknown enum values are rejected.
func validateArgs(def Definition, args map[string]any) (map[string]any, *Error) {
	out := make(map[string]any, len(args))
	for k, v := range args {
		spec, ok := def.Args[k]
		if !ok {
			return nil, &Error{Status: 400, Code: "unknown_arg", Message: fmt.Sprintf("unknown argument %q", k)}
		}
		nv, e := validateArgValue(k, spec, v)
		if e != nil {
			return nil, e
		}
		if def.Name == "maintenance" && k == "ends_at_ms" {
			if iv, ok := nv.(int64); ok && iv < 0 {
				return nil, &Error{Status: 400, Code: "invalid_arg", Message: "ends_at_ms must be non-negative"}
			}
		}
		out[k] = nv
	}
	for k, spec := range def.Args {
		if _, present := args[k]; present {
			continue
		}
		if !spec.Optional {
			return nil, &Error{Status: 400, Code: "missing_arg", Message: fmt.Sprintf("argument %q is required", k)}
		}
	}
	return out, nil
}

func validateArgValue(key string, spec ArgSpec, v any) (any, *Error) {
	bad := func(msg string) (any, *Error) {
		return nil, &Error{Status: 400, Code: "invalid_arg", Message: fmt.Sprintf("argument %q %s", key, msg)}
	}
	switch spec.Type {
	case manifest.TypeBool:
		b, ok := v.(bool)
		if !ok {
			return bad("must be a boolean")
		}
		return b, nil
	case manifest.TypeInt:
		n, ok := toInt(v)
		if !ok {
			return bad("must be an integer")
		}
		return n, nil
	case manifest.TypeFloat:
		f, ok := toFloat(v)
		if !ok {
			return bad("must be a number")
		}
		return f, nil
	case manifest.TypeString:
		s, ok := v.(string)
		if !ok {
			return bad("must be a string")
		}
		if spec.MaxLen != nil && utf8.RuneCountInString(s) > *spec.MaxLen {
			return bad(fmt.Sprintf("must be at most %d characters", *spec.MaxLen))
		}
		return s, nil
	case manifest.TypeEnum:
		s, ok := v.(string)
		if !ok {
			return bad("must be a string")
		}
		for _, allowed := range spec.Values {
			if s == allowed {
				return s, nil
			}
		}
		return bad("must be one of the declared values")
	}
	return bad("has an unsupported type")
}

func toInt(v any) (int64, bool) {
	switch n := v.(type) {
	case int:
		return int64(n), true
	case int32:
		return int64(n), true
	case int64:
		return n, true
	case float32:
		f := float64(n)
		if math.IsNaN(f) || math.IsInf(f, 0) || f != math.Trunc(f) {
			return 0, false
		}
		return int64(f), true
	case float64:
		if math.IsNaN(n) || math.IsInf(n, 0) || n != math.Trunc(n) {
			return 0, false
		}
		if n < math.MinInt64 || n > math.MaxInt64 {
			return 0, false
		}
		return int64(n), true
	case interface{ Int64() (int64, error) }:
		i, err := n.Int64()
		return i, err == nil
	}
	return 0, false
}

func toFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case int:
		return float64(n), true
	case int32:
		return float64(n), true
	case int64:
		return float64(n), true
	case float32:
		f := float64(n)
		return f, !math.IsNaN(f) && !math.IsInf(f, 0)
	case float64:
		return n, !math.IsNaN(n) && !math.IsInf(n, 0)
	case interface{ Float64() (float64, error) }:
		f, err := n.Float64()
		return f, err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
	}
	return 0, false
}

func describeTarget(t map[string]any) string {
	if len(t) == 0 {
		return "{}"
	}
	parts := make([]string, 0, len(t))
	for k, v := range t {
		parts = append(parts, fmt.Sprintf("%s=%v", k, v))
	}
	return "{" + strings.Join(parts, ",") + "}"
}
