package admin

import (
	"net/http"
	"strings"
	"unicode"

	"github.com/ammunoz/peekaboo/internal/config"
	"github.com/ammunoz/peekaboo/internal/manifest"
)

var coreEventNames = map[string]bool{
	"player.joined":   true,
	"player.departed": true,
	"match.started":   true,
	"match.ended":     true,
	"round.started":   true,
	"round.finished":  true,
	"scores.recorded": true,
	"player.round":    true,
}

// exploreColumns maps event columns usable as filters/splits.
var exploreColumns = map[string]string{
	"player_ref": "player_ref",
	"room_id":    "room_id",
	"match_id":   "match_id",
	"round":      "round",
	"activity":   "activity",
	"release":    "release",
	"platform":   "platform",
	"server_id":  "server_id",
	"run_id":     "run_id",
}

// corePropWhitelist allows the declared core-event props carried in payload.props.
var corePropWhitelist = map[string]bool{
	"reason":              true,
	"away_ms":             true,
	"standing":            true,
	"planned_rounds":      true,
	"rounds_played":       true,
	"duration_ms":         true,
	"planned_duration_ms": true,
	"end_reason":          true,
	"flags":               true,
	"activity":            true,
	"rules_version":       true,
	"status":              true,
	"possible_ms":         true,
	"active_ms":           true,
	"actions":             true,
}

type exploreFilter struct {
	Prop  string `json:"prop"`
	Op    string `json:"op"`
	Value any    `json:"value"`
}

type exploreBody struct {
	Event   string          `json:"event"`
	Measure string          `json:"measure"`
	SplitBy string          `json:"split_by"`
	Filters []exploreFilter `json:"filters"`
	Range   string          `json:"range"`
	Bucket  string          `json:"bucket"`
}

func (s *Server) handleExplore(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r)
	gameID := r.PathValue("g")
	if _, ok := s.authorizeGame(w, r, p, gameID, config.RoleViewer, "explore.query"); !ok {
		return
	}
	var body exploreBody
	if !decodeBody(w, r, &body) {
		return
	}
	ctx := r.Context()
	g, err := s.st.GetGame(ctx, gameID)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found")
		return
	}
	m := s.moduleManifest(ctx, *g)

	event := strings.TrimSpace(body.Event)
	if event == "" {
		writeValidationError(w, "invalid_request", "event is required")
		return
	}
	var decl *manifest.EventDecl
	if strings.HasPrefix(event, "game.") {
		if m != nil {
			for i := range m.Events {
				if m.Events[i].Name == event {
					decl = &m.Events[i]
					break
				}
			}
		}
		if decl == nil {
			writeValidationError(w, "invalid_request", "event is not declared in the manifest: "+event)
			return
		}
	} else if !coreEventNames[event] {
		writeValidationError(w, "invalid_request", "unknown event: "+event)
		return
	}

	measure := strings.TrimSpace(body.Measure)
	if measure == "" {
		measure = "count"
	}
	switch measure {
	case "count", "unique_players":
	default:
		writeValidationError(w, "invalid_request", "measure must be count or unique_players")
		return
	}
	splitBy := strings.TrimSpace(body.SplitBy)
	if splitBy == "" {
		splitBy = "none"
	}
	switch splitBy {
	case "none", "release", "platform", "activity":
	default:
		writeValidationError(w, "invalid_request", "split_by must be none, release, platform or activity")
		return
	}
	bucket := strings.TrimSpace(body.Bucket)
	if bucket == "" {
		bucket = "day"
	}
	var bucketMS int64
	switch bucket {
	case "hour":
		bucketMS = 3600000
	case "day":
		bucketMS = 86400000
	default:
		writeValidationError(w, "invalid_request", "bucket must be hour or day")
		return
	}
	spec, err := parseModuleRange(body.Range, "7d", s.nowMS(), 366)
	if err != nil {
		writeValidationError(w, "invalid_request", "invalid range")
		return
	}

	propExpr := func(prop string) (string, []any, string) {
		if prop == "" {
			return "", nil, "prop is required"
		}
		if decl != nil {
			f, ok := decl.Props[prop]
			if !ok {
				return "", nil, "undeclared prop for " + event + ": " + prop
			}
			_ = f
			return "json_extract(payload, ?)", []any{"$.props." + prop}, ""
		}
		if col, ok := exploreColumns[prop]; ok {
			return col, nil, ""
		}
		if corePropWhitelist[prop] {
			return "json_extract(payload, ?)", []any{"$.props." + prop}, ""
		}
		return "", nil, "unknown prop: " + prop
	}

	var where []string
	var args []any
	// SELECT placeholders come first.
	args = append(args, bucketMS, bucketMS)
	where = append(where, "game_id = ?", "name = ?")
	args = append(args, gameID, event)
	if !spec.All {
		where = append(where, "occurred_at >= ?")
		args = append(args, spec.Since)
	}
	where = append(where, "occurred_at < ?")
	args = append(args, s.nowMS()+1)

	for _, f := range body.Filters {
		prop := strings.TrimSpace(f.Prop)
		expr, exprArgs, msg := propExpr(prop)
		if msg != "" {
			writeValidationError(w, "invalid_request", msg)
			return
		}
		op := strings.TrimSpace(f.Op)
		switch op {
		case "eq":
			v, ok := normalizeScalar(f.Value)
			if !ok {
				writeValidationError(w, "invalid_request", "eq filter value must be a string, number or boolean")
				return
			}
			args = append(args, exprArgs...)
			args = append(args, v)
			where = append(where, expr+" = ?")
		case "in":
			arr, ok := f.Value.([]any)
			if !ok || len(arr) == 0 || len(arr) > 100 {
				writeValidationError(w, "invalid_request", "in filter value must be a non-empty array of up to 100 scalars")
				return
			}
			vals := make([]any, 0, len(arr))
			for _, item := range arr {
				v, ok := normalizeScalar(item)
				if !ok {
					writeValidationError(w, "invalid_request", "in filter values must be strings, numbers or booleans")
					return
				}
				vals = append(vals, v)
			}
			args = append(args, exprArgs...)
			placeholders := make([]string, len(vals))
			for i, v := range vals {
				placeholders[i] = "?"
				args = append(args, v)
			}
			where = append(where, expr+" IN ("+strings.Join(placeholders, ",")+")")
		default:
			writeValidationError(w, "invalid_request", "filter op must be eq or in")
			return
		}
	}

	splitExpr := "''"
	if splitBy != "none" {
		splitExpr = exploreColumns[splitBy]
	}
	aggExpr := "count(*)"
	if measure == "unique_players" {
		aggExpr = "count(DISTINCT NULLIF(player_ref, ''))"
	}
	query := `SELECT ((occurred_at / ?) * ?) AS ts, ` + splitExpr + ` AS grp, ` + aggExpr + ` AS val
		FROM events WHERE ` + strings.Join(where, " AND ") + `
		GROUP BY ts, grp ORDER BY ts, grp LIMIT 1000`
	rows, err := s.st.ReadDB().QueryContext(ctx, query, args...)
	if err != nil {
		s.logger.Error("explore query", "err", err)
		writeValidationError(w, "invalid_request", "query failed")
		return
	}
	defer rows.Close()
	buckets := make([]map[string]any, 0)
	for rows.Next() {
		var ts, val int64
		var grp string
		if err := rows.Scan(&ts, &grp, &val); err != nil {
			s.logger.Error("explore scan", "err", err)
			writeError(w, http.StatusInternalServerError, "internal_error")
			return
		}
		item := map[string]any{"ts": ts, "value": val}
		if splitBy != "none" {
			item["group"] = grp
		}
		buckets = append(buckets, item)
	}
	if err := rows.Err(); err != nil {
		s.logger.Error("explore iterate", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"game_id":   gameID,
		"source":    "raw",
		"event":     event,
		"measure":   measure,
		"split_by":  splitBy,
		"bucket":    bucket,
		"bucket_ms": bucketMS,
		"buckets":   buckets,
	})
}

func normalizeScalar(v any) (any, bool) {
	switch x := v.(type) {
	case string:
		return x, true
	case float64:
		return x, true
	case bool:
		if x {
			return int64(1), true
		}
		return int64(0), true
	case int:
		return int64(x), true
	case int64:
		return x, true
	}
	return nil, false
}

// validPropName guards generated identifiers (defensive; props are never
// interpolated into SQL directly).
func validPropName(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !(unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '.' || r == '-') {
			return false
		}
	}
	return true
}
