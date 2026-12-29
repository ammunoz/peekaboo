package config

import (
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"
)

// Role names ordered viewer < moderator < operator < owner.
const (
	RoleViewer    = "viewer"
	RoleModerator = "moderator"
	RoleOperator  = "operator"
	RoleOwner     = "owner"
	RoleNone      = "none"
)

// RoleRank maps a role to its ordering; unknown roles rank 0.
func RoleRank(role string) int {
	switch role {
	case RoleViewer:
		return 1
	case RoleModerator:
		return 2
	case RoleOperator:
		return 3
	case RoleOwner:
		return 4
	default:
		return 0
	}
}

// ValidRole reports whether role is a known role name.
func ValidRole(role string) bool {
	return RoleRank(role) > 0
}

// Grant is one roles.toml [[grant]] entry.
type Grant struct {
	Login string `toml:"login" json:"login"`
	Game  string `toml:"game" json:"game_id"`
	Role  string `toml:"role" json:"role"`
}

// Grants is a set of role grants.
type Grants []Grant

type rolesFile struct {
	Grant []Grant `toml:"grant"`
}

// LoadRoles reads a roles file. A missing file yields no grants (default deny).
func LoadRoles(path string) (Grants, error) {
	if strings.TrimSpace(path) == "" {
		return nil, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("roles: read %s: %w", path, err)
	}
	return ParseRoles(data)
}

// ParseRoles parses a roles.toml document.
func ParseRoles(data []byte) (Grants, error) {
	var f rolesFile
	if _, err := toml.Decode(string(data), &f); err != nil {
		return nil, fmt.Errorf("roles: decode: %w", err)
	}
	out, err := normalizeGrants(f.Grant)
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ParseDevGrant parses one dev grant: "login:role" (owner on "*") or
// "login:role@game" (role on that game). A login may contain '@' (email), so
// the last ':' splits login from the rest.
func ParseDevGrant(s string) (Grant, error) {
	s = strings.TrimSpace(s)
	idx := strings.LastIndex(s, ":")
	if idx <= 0 || idx == len(s)-1 {
		return Grant{}, fmt.Errorf("dev grant %q: expected login:role or login:role@game", s)
	}
	login := strings.TrimSpace(s[:idx])
	rest := strings.TrimSpace(s[idx+1:])
	role, game := rest, "*"
	if at := strings.LastIndex(rest, "@"); at >= 0 {
		role = strings.TrimSpace(rest[:at])
		game = strings.TrimSpace(rest[at+1:])
	}
	g := Grant{Login: login, Game: game, Role: role}
	if err := validateGrant(g); err != nil {
		return Grant{}, fmt.Errorf("dev grant %q: %w", s, err)
	}
	return g, nil
}

// ParseDevGrants parses a list of dev grant strings.
func ParseDevGrants(list []string) (Grants, error) {
	var out Grants
	for _, s := range list {
		if strings.TrimSpace(s) == "" {
			continue
		}
		g, err := ParseDevGrant(s)
		if err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return normalizeGrants(out)
}

func validateGrant(g Grant) error {
	if strings.TrimSpace(g.Login) == "" {
		return errors.New("login is required")
	}
	if strings.ContainsAny(g.Login, " \t\r\n") {
		return errors.New("login must not contain whitespace")
	}
	if g.Game == "*" {
		if g.Role != RoleOwner {
			return errors.New(`game "*" is only allowed with role owner`)
		}
	} else if !ValidGameID(g.Game) {
		return fmt.Errorf("invalid game %q", g.Game)
	}
	if !ValidRole(g.Role) {
		return fmt.Errorf("invalid role %q", g.Role)
	}
	return nil
}

// normalizeGrants validates grants and merges duplicate (login, game) entries
// keeping the highest role. Output is ordered by login, then game.
func normalizeGrants(in []Grant) (Grants, error) {
	type key struct{ login, game string }
	best := map[key]Grant{}
	for _, g := range in {
		g.Login = strings.TrimSpace(g.Login)
		g.Game = strings.TrimSpace(g.Game)
		g.Role = strings.ToLower(strings.TrimSpace(g.Role))
		if err := validateGrant(g); err != nil {
			return nil, err
		}
		k := key{g.Login, g.Game}
		if prev, ok := best[k]; !ok || RoleRank(g.Role) > RoleRank(prev.Role) {
			best[k] = g
		}
	}
	if len(best) == 0 {
		return nil, nil
	}
	out := make(Grants, 0, len(best))
	for _, g := range best {
		out = append(out, g)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Login != out[j].Login {
			return out[i].Login < out[j].Login
		}
		return out[i].Game < out[j].Game
	})
	return out, nil
}

// ForLogin returns the grants for one login, sorted by game.
func (gs Grants) ForLogin(login string) Grants {
	var out Grants
	for _, g := range gs {
		if g.Login == login {
			out = append(out, g)
		}
	}
	return out
}

// EffectiveRole returns the highest role login has on gameID. A wildcard
// grant ("*", owner only) matches every game. Empty string means no access.
func (gs Grants) EffectiveRole(login, gameID string) string {
	best := ""
	for _, g := range gs {
		if g.Login != login {
			continue
		}
		if g.Game != "*" && g.Game != gameID {
			continue
		}
		if RoleRank(g.Role) > RoleRank(best) {
			best = g.Role
		}
	}
	return best
}

// IsGlobalOwner reports whether login holds a wildcard owner grant.
func (gs Grants) IsGlobalOwner(login string) bool {
	for _, g := range gs {
		if g.Login == login && g.Game == "*" && g.Role == RoleOwner {
			return true
		}
	}
	return false
}

// CanRead reports whether login has any role on gameID.
func (gs Grants) CanRead(login, gameID string) bool {
	return RoleRank(gs.EffectiveRole(login, gameID)) >= RoleRank(RoleViewer)
}

// GameIDs returns the distinct game ids granted to login, excluding "*".
func (gs Grants) GameIDs(login string) []string {
	seen := map[string]bool{}
	var out []string
	for _, g := range gs {
		if g.Login != login || g.Game == "*" || seen[g.Game] {
			continue
		}
		seen[g.Game] = true
		out = append(out, g.Game)
	}
	sort.Strings(out)
	return out
}
