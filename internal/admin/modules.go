package admin

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/ammunoz/peekaboo/internal/config"
	"github.com/ammunoz/peekaboo/internal/manifest"
	"github.com/ammunoz/peekaboo/internal/store"
)

// moduleManifest loads the game's current parsed manifest (nil when the game
// has no manifest yet).
func (s *Server) moduleManifest(ctx context.Context, g store.Game) *manifest.Manifest {
	if g.CurrentManifestHash == "" {
		return nil
	}
	m, err := s.st.GetManifest(ctx, g.GameID, g.CurrentManifestHash)
	if err != nil {
		return nil
	}
	parsed, err := manifest.Parse([]byte(m.Body))
	if err != nil {
		return nil
	}
	return parsed
}

// authorizeModule checks viewer access plus the declared capability. Unknown
// games and games without the capability both return 404.
func (s *Server) authorizeModule(w http.ResponseWriter, r *http.Request, p *principal, gameID, capability, action string) (*manifest.Manifest, bool) {
	if _, ok := s.authorizeGame(w, r, p, gameID, config.RoleViewer, action); !ok {
		return nil, false
	}
	ctx := r.Context()
	g, err := s.st.GetGame(ctx, gameID)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found")
		return nil, false
	}
	m := s.moduleManifest(ctx, *g)
	if capability != "" && (m == nil || !m.HasCapability(capability)) {
		role := s.grants.EffectiveRole(p.login, gameID)
		s.auditDenied(r, p.login, role, action, gameID, gameID,
			map[string]any{"reason": "capability", "capability": capability}, requestIDFrom(r))
		writeError(w, http.StatusNotFound, "not_found")
		return nil, false
	}
	return m, true
}

func identityOf(m *manifest.Manifest) string {
	if m != nil && m.PlayerIdentity == "persistent" {
		return "persistent"
	}
	return "seat"
}

// screensFor builds the nav screen list per game: always overview/crashes/
// explore, optional module screens from declared capabilities, and audit for
// operator/owner.
func screensFor(role string, caps []string, hasOps bool) []string {
	screens := []string{"overview", "crashes", "explore"}
	has := func(c string) bool {
		for _, x := range caps {
			if x == c {
				return true
			}
		}
		return false
	}
	if has("rooms") {
		screens = append(screens, "live")
	}
	if has("matches") {
		screens = append(screens, "matches")
	}
	if has("scores") {
		screens = append(screens, "scores")
	}
	if has("participation") {
		screens = append(screens, "participation")
	}
	if has("players") {
		screens = append(screens, "players", "engagement")
	}
	if has("feedback") {
		screens = append(screens, "feedback")
	}
	// Audience, alerts and releases are core screens, always available.
	screens = append(screens, "audience", "alerts", "releases")
	if config.RoleRank(role) >= config.RoleRank(config.RoleOperator) {
		if hasOps {
			screens = append(screens, "operations")
		}
		screens = append(screens, "audit")
	}
	return screens
}

type rangeSpec struct {
	Raw   string
	Since int64
	All   bool
	Days  float64
}

// parseModuleRange parses Nm/Nh/Nd/Nw or "all" against the server clock.
func parseModuleRange(raw, def string, nowMS int64, maxDays int) (rangeSpec, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		s = def
	}
	if s == "all" {
		return rangeSpec{Raw: s, All: true, Days: float64(maxDays)}, nil
	}
	unit := s[len(s)-1]
	numStr := s[:len(s)-1]
	if numStr == "" {
		return rangeSpec{}, errors.New("invalid range")
	}
	n, err := strconv.Atoi(numStr)
	if err != nil || n <= 0 {
		return rangeSpec{}, errors.New("invalid range")
	}
	var d time.Duration
	switch unit {
	case 'm':
		d = time.Duration(n) * time.Minute
	case 'h':
		d = time.Duration(n) * time.Hour
	case 'd':
		d = time.Duration(n) * 24 * time.Hour
	case 'w':
		d = time.Duration(n) * 7 * 24 * time.Hour
	default:
		return rangeSpec{}, errors.New("invalid range")
	}
	days := d.Hours() / 24
	if days > float64(maxDays) {
		return rangeSpec{}, errors.New("range too large")
	}
	return rangeSpec{
		Raw:   s,
		Since: nowMS - d.Milliseconds(),
		Days:  days,
	}, nil
}

func writeValidationError(w http.ResponseWriter, code, message string) {
	writeJSON(w, http.StatusBadRequest, map[string]any{"error": code, "message": message})
}

func (s *Server) parseRangeOr400(w http.ResponseWriter, r *http.Request, def string) (rangeSpec, bool) {
	spec, err := parseModuleRange(r.URL.Query().Get("range"), def, s.nowMS(), 366)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_range")
		return rangeSpec{}, false
	}
	return spec, true
}

func (s *Server) manifestHashForActivity(m *manifest.Manifest, activityID string) (manifest.Activity, bool) {
	if m == nil {
		return manifest.Activity{}, false
	}
	for _, a := range m.Activities {
		if a.ID == activityID {
			return a, true
		}
	}
	return manifest.Activity{}, false
}

func (s *Server) statType(m *manifest.Manifest, activityID, key string) string {
	a, ok := s.manifestHashForActivity(m, activityID)
	if !ok {
		return ""
	}
	for _, st := range a.Stats {
		if st.Key == key {
			if st.Type == "flag" || st.Type == "bool" {
				return "flag"
			}
			return "number"
		}
	}
	return ""
}

func scoreDirection(m *manifest.Manifest, activityID string) string {
	if m == nil {
		return "higher"
	}
	for _, a := range m.Activities {
		if a.ID == activityID && a.ScoreDirection != "" {
			return a.ScoreDirection
		}
	}
	return "higher"
}

// quantileNearest computes q (0..1) on an already sorted slice using linear
// interpolation between neighbouring ranks.
func quantileSorted(sorted []float64, q float64) (float64, bool) {
	n := len(sorted)
	if n == 0 {
		return 0, false
	}
	if q < 0 {
		q = 0
	}
	if q > 1 {
		q = 1
	}
	pos := q * float64(n-1)
	lo := int(math.Floor(pos))
	hi := int(math.Ceil(pos))
	if lo < 0 {
		lo = 0
	}
	if hi >= n {
		hi = n - 1
	}
	if lo == hi {
		return sorted[lo], true
	}
	frac := pos - float64(lo)
	return sorted[lo] + (sorted[hi]-sorted[lo])*frac, true
}

func summarizeSorted(sorted []float64) map[string]any {
	n := len(sorted)
	out := map[string]any{
		"n":   n,
		"min": sorted[0],
		"max": sorted[n-1],
	}
	for _, pair := range []struct {
		k string
		q float64
	}{{"p01", 0.01}, {"p50", 0.5}, {"p99", 0.99}} {
		v, _ := quantileSorted(sorted, pair.q)
		out[pair.k] = v
	}
	return out
}

func parseStatsJSON(raw string) map[string]any {
	out := map[string]any{}
	if strings.TrimSpace(raw) == "" {
		return out
	}
	_ = json.Unmarshal([]byte(raw), &out)
	return out
}

func round2(v float64) float64 { return math.Round(v*100) / 100 }

func pct(part, total int64) float64 {
	if total <= 0 {
		return 0
	}
	return round2(float64(part) * 100 / float64(total))
}

// nullInt64 converts sql.NullInt64 to *int64 for JSON (nil -> null).
func nullIntPtr(v sql.NullInt64) *int64 {
	if !v.Valid {
		return nil
	}
	x := v.Int64
	return &x
}

func nullFloatPtr(v sql.NullFloat64) *float64 {
	if !v.Valid {
		return nil
	}
	x := v.Float64
	return &x
}

func rawOrAgg(spec rangeSpec, rawDays int) bool {
	if rawDays <= 0 {
		rawDays = 90
	}
	return spec.All || spec.Days > float64(rawDays)
}

func clampSeatRaw(spec rangeSpec, nowMS int64, rawDays int) rangeSpec {
	if rawDays <= 0 {
		rawDays = 90
	}
	minSince := nowMS - int64(rawDays)*86400000
	if spec.All || spec.Since < minSince {
		spec.Since = minSince
		spec.All = false
		spec.Days = float64(rawDays)
	}
	return spec
}

func sortFloatSlice(v []float64) []float64 {
	out := append([]float64(nil), v...)
	sort.Float64s(out)
	return out
}
