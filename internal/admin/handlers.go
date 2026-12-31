package admin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/ammunoz/peekaboo/internal/audit"
	"github.com/ammunoz/peekaboo/internal/config"
	"github.com/ammunoz/peekaboo/internal/hub"
	"github.com/ammunoz/peekaboo/internal/manifest"
	"github.com/ammunoz/peekaboo/internal/store"
)

// --- /me and /nav ---

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r)
	grants := make([]map[string]string, 0, len(s.grants.ForLogin(p.login)))
	for _, g := range s.grants.ForLogin(p.login) {
		grants = append(grants, map[string]string{"game_id": g.Game, "role": g.Role})
	}
	http.SetCookie(w, &http.Cookie{
		Name:     CookieName,
		Value:    p.csrf,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   r.TLS != nil || (!s.dev && s.tailscale != "" && s.scheme == config.TailscaleProtocolHTTPS),
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"login":  p.login,
		"grants": grants,
		"csrf":   p.csrf,
	})
}

func (s *Server) handleNav(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r)
	games, err := s.st.ListGames(r.Context())
	if err != nil {
		s.logger.Error("list games", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	out := make([]map[string]any, 0, len(games))
	for _, g := range games {
		role := s.grants.EffectiveRole(p.login, g.GameID)
		if config.RoleRank(role) < config.RoleRank(config.RoleViewer) {
			continue
		}
		caps := s.manifestCapabilities(r.Context(), g)
		hasOps := config.RoleRank(role) >= config.RoleRank(config.RoleOperator) &&
			s.ops != nil && s.ops.HasDedicatedAdapter(r.Context(), g.GameID)
		screens := screensFor(role, caps, hasOps)
		servers := s.navServers(r.Context(), g.GameID)
		item := map[string]any{
			"game_id":      g.GameID,
			"display_name": g.DisplayName,
			"servers":      servers,
			"capabilities": caps,
			"screens":      screens,
		}
		for _, c := range caps {
			if c == "feedback" {
				if n, err := s.st.CountFeedbackToReview(r.Context(), g.GameID); err != nil {
					s.logger.Error("count feedback to review", "err", err, "game_id", g.GameID)
				} else {
					item["badges"] = map[string]any{"feedback": n}
				}
				break
			}
		}
		out = append(out, item)
	}
	writeJSON(w, http.StatusOK, map[string]any{"games": out})
}

func (s *Server) manifestCapabilities(ctx context.Context, g store.Game) []string {
	if g.CurrentManifestHash == "" {
		return []string{}
	}
	m, err := s.st.GetManifest(ctx, g.GameID, g.CurrentManifestHash)
	if err != nil {
		return []string{}
	}
	parsed, err := manifest.Parse([]byte(m.Body))
	if err != nil {
		return []string{}
	}
	caps := append([]string(nil), parsed.Capabilities...)
	if caps == nil {
		caps = []string{}
	}
	return caps
}

func (s *Server) navServers(ctx context.Context, gameID string) []map[string]any {
	servers, _ := s.st.ListServers(ctx, gameID)
	snaps := map[string]hub.State{}
	for _, st := range s.hub.ListGame(gameID) {
		snaps[st.ServerID] = st
	}
	out := make([]map[string]any, 0, len(servers))
	seen := map[string]bool{}
	for _, srv := range servers {
		seen[srv.ServerID] = true
		item := map[string]any{
			"server_id":   srv.ServerID,
			"kind":        srv.Kind,
			"health":      hub.HealthUnknown,
			"app_version": "",
		}
		if snap, ok := snaps[srv.ServerID]; ok {
			item["health"] = s.hub.HealthOf(snap)
			item["app_version"] = snap.Build.AppVersion
		}
		out = append(out, item)
	}
	for sid, snap := range snaps {
		if seen[sid] {
			continue
		}
		out = append(out, map[string]any{
			"server_id":   sid,
			"kind":        snap.Kind,
			"health":      s.hub.HealthOf(snap),
			"app_version": snap.Build.AppVersion,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i]["server_id"].(string) < out[j]["server_id"].(string)
	})
	return out
}

// --- /games/{g}/overview ---

func (s *Server) handleOverview(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r)
	gameID := r.PathValue("g")
	if _, ok := s.authorizeGame(w, r, p, gameID, config.RoleViewer, "overview.get"); !ok {
		return
	}
	ctx := r.Context()
	game, err := s.st.GetGame(ctx, gameID)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found")
		return
	}
	now := s.nowMS()
	since24 := now - 24*3600*1000
	servers := s.overviewServers(game)
	runs24, err := s.st.CountRunsSince(ctx, gameID, since24)
	if err != nil {
		s.logger.Error("count runs", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	errors24, err := s.st.CountErrorEventsSince(ctx, gameID, since24)
	if err != nil {
		s.logger.Error("count errors", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	openGroups, err := s.st.ListErrorGroupsFiltered(ctx, store.ErrorGroupFilter{
		GameID: gameID, Status: "open",
	})
	if err != nil {
		s.logger.Error("list error groups", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	recent := make([]map[string]any, 0, 10)
	for i, g := range openGroups {
		if i >= 10 {
			break
		}
		recent = append(recent, groupJSON(g))
	}
	release := map[string]any{
		"manifest_hash": game.CurrentManifestHash,
		"app_version":   "",
		"build_id":      "",
		"run_id":        "",
		"server_id":     "",
		"started_at":    int64(0),
	}
	if runs, err := s.st.ListRuns(ctx, gameID, 1); err == nil && len(runs) > 0 {
		run := runs[0]
		release["app_version"] = run.AppVersion
		release["build_id"] = run.BuildID
		release["run_id"] = run.RunID
		release["server_id"] = run.ServerID
		release["started_at"] = run.StartedAt
	}
	metricSet := map[string]bool{}
	for _, m := range s.history.Metrics(gameID) {
		metricSet[m] = true
	}
	for _, st := range s.hub.ListGame(gameID) {
		for m := range st.Gauges {
			metricSet[m] = true
		}
	}
	metrics := make([]string, 0, len(metricSet))
	for m := range metricSet {
		metrics = append(metrics, m)
	}
	sort.Strings(metrics)

	seriesPts, err := s.errorSeriesPoints(ctx, gameID, "", now-24*3600*1000, now, 3600*1000, true)
	if err != nil {
		s.logger.Error("error series", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	source := "mixed"
	writeJSON(w, http.StatusOK, map[string]any{
		"game_id":       gameID,
		"display_name":  game.DisplayName,
		"source":        source,
		"manifest_hash": game.CurrentManifestHash,
		"release":       release,
		"servers":       servers,
		"counts": map[string]any{
			"runs_24h":    runs24,
			"errors_24h":  errors24,
			"open_errors": len(openGroups),
		},
		"recent_errors": recent,
		"host":          readHostHealth(s.st.Path()),
		"metrics":       metrics,
		"series": map[string]any{
			"range":     "24h",
			"bucket_ms": 3600 * 1000,
			"points":    seriesPts,
		},
	})
}

func (s *Server) overviewServers(game *store.Game) []map[string]any {
	servers, _ := s.st.ListServers(context.Background(), game.GameID)
	snaps := map[string]hub.State{}
	for _, st := range s.hub.ListGame(game.GameID) {
		snaps[st.ServerID] = st
	}
	seen := map[string]bool{}
	out := make([]map[string]any, 0, len(servers)+len(snaps))
	add := func(srv store.Server, snap hub.State, haveSnap bool) {
		if seen[srv.ServerID] {
			return
		}
		seen[srv.ServerID] = true
		kind := srv.Kind
		if kind == "" {
			kind = snap.Kind
		}
		health := hub.HealthUnknown
		if haveSnap {
			health = s.hub.HealthOf(snap)
		}
		appVersion, buildID, addonVersion, addonCommit := "", "", "", ""
		if haveSnap {
			appVersion = snap.Build.AppVersion
			buildID = snap.Build.BuildID
			addonVersion = snap.AddonVersion
			addonCommit = snap.AddonCommit
		}
		drift := srv.Drift != 0
		if haveSnap && snap.ManifestHash != "" && game.CurrentManifestHash != "" && snap.ManifestHash != game.CurrentManifestHash {
			drift = true
		}
		gauges := map[string]float64{}
		connected := false
		runID := ""
		manifestHash := ""
		lastHeartbeat := int64(0)
		lastSeen := int64(0)
		if haveSnap {
			for k, v := range snap.Gauges {
				gauges[k] = v
			}
			connected = snap.Connected
			runID = snap.RunID
			manifestHash = snap.ManifestHash
			lastHeartbeat = snap.LastHeartbeat
			lastSeen = snap.LastSeen
		}
		if srv.LastSeenAt != nil {
			lastSeen = *srv.LastSeenAt
		}
		out = append(out, map[string]any{
			"server_id":      srv.ServerID,
			"kind":           kind,
			"health":         health,
			"connected":      connected,
			"app_version":    appVersion,
			"build_id":       buildID,
			"addon_version":  addonVersion,
			"addon_commit":   addonCommit,
			"manifest_hash":  manifestHash,
			"drift":          drift,
			"run_id":         runID,
			"last_seen_at":   lastSeen,
			"last_heartbeat": lastHeartbeat,
			"gauges":         gauges,
		})
	}
	for _, srv := range servers {
		snap, ok := snaps[srv.ServerID]
		add(srv, snap, ok)
	}
	for sid, snap := range snaps {
		if seen[sid] {
			continue
		}
		add(store.Server{GameID: game.GameID, ServerID: sid, Kind: snap.Kind}, snap, true)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i]["server_id"].(string) < out[j]["server_id"].(string)
	})
	return out
}

// --- /games/{g}/timeseries ---

func (s *Server) handleTimeseries(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r)
	gameID := r.PathValue("g")
	if _, ok := s.authorizeGame(w, r, p, gameID, config.RoleViewer, "timeseries.get"); !ok {
		return
	}
	q := r.URL.Query()
	metric := strings.TrimSpace(q.Get("metric"))
	if metric == "" {
		metric = "errors"
	}
	serverID := strings.TrimSpace(q.Get("server"))
	rangeStr := strings.TrimSpace(q.Get("range"))
	if rangeStr == "" {
		rangeStr = "1h"
	}
	dur, err := parseRangeDuration(rangeStr)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_range")
		return
	}
	now := s.nowMS()
	if metric == "errors" {
		bucket := int64(60 * 1000)
		switch {
		case dur <= time.Hour:
			bucket = 60 * 1000
		case dur <= 6*time.Hour:
			bucket = 5 * 60 * 1000
		default:
			bucket = 15 * 60 * 1000
		}
		pts, err := s.errorSeriesPoints(r.Context(), gameID, serverID, now-int64(dur/time.Millisecond), now, bucket, true)
		if err != nil {
			s.logger.Error("error series", "err", err)
			writeError(w, http.StatusInternalServerError, "internal_error")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"game_id":   gameID,
			"metric":    "errors",
			"server":    serverID,
			"range":     rangeStr,
			"source":    "aggregate",
			"bucket_ms": bucket,
			"points":    pts,
		})
		return
	}
	pts, source := s.history.Query(gameID, serverID, metric, dur, s.now())
	bucket := int64(0)
	if source != "raw" {
		bucket = 3600 * 1000
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"game_id":   gameID,
		"metric":    metric,
		"server":    serverID,
		"range":     rangeStr,
		"source":    source,
		"bucket_ms": bucket,
		"points":    pts,
	})
}

func (s *Server) errorSeriesPoints(ctx context.Context, gameID, serverID string, from, to, bucket int64, fill bool) ([]Point, error) {
	if bucket <= 0 {
		return []Point{}, nil
	}
	aligned := (from / bucket) * bucket
	buckets, err := s.st.ErrorCountSeries(ctx, gameID, serverID, aligned, to+1, bucket)
	if err != nil {
		return nil, err
	}
	counts := make(map[int64]int64, len(buckets))
	for _, b := range buckets {
		counts[b.TS] = b.Count
	}
	out := make([]Point, 0, len(buckets))
	if fill {
		for ts := aligned; ts <= to; ts += bucket {
			out = append(out, Point{TS: ts, Value: float64(counts[ts])})
		}
		return out, nil
	}
	for _, b := range buckets {
		out = append(out, Point{TS: b.TS, Value: float64(b.Count)})
	}
	return out, nil
}

// --- /games/{g}/servers ---

func (s *Server) handleServers(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r)
	gameID := r.PathValue("g")
	if _, ok := s.authorizeGame(w, r, p, gameID, config.RoleViewer, "servers.get"); !ok {
		return
	}
	ctx := r.Context()
	game, err := s.st.GetGame(ctx, gameID)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found")
		return
	}
	servers, err := s.st.ListServers(ctx, gameID)
	if err != nil {
		s.logger.Error("list servers", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	manifestCaps := s.manifestCapabilities(ctx, *game)
	snaps := map[string]hub.State{}
	for _, st := range s.hub.ListGame(gameID) {
		snaps[st.ServerID] = st
	}
	seen := map[string]bool{}
	out := make([]map[string]any, 0, len(servers))
	add := func(srv store.Server, snap hub.State, haveSnap bool) {
		if seen[srv.ServerID] {
			return
		}
		seen[srv.ServerID] = true
		kind := srv.Kind
		if kind == "" {
			kind = snap.Kind
		}
		health := hub.HealthUnknown
		connected, declared := false, false
		caps := []string{}
		manifestHash, runID, appVersion, buildID := "", "", "", ""
		addonVersion, addonCommit := "", ""
		gauges := map[string]float64{}
		lastHeartbeat := int64(0)
		if haveSnap {
			health = s.hub.HealthOf(snap)
			connected = snap.Connected
			declared = snap.Declared
			caps = sortedKeys(snap.Capabilities)
			manifestHash = snap.ManifestHash
			runID = snap.RunID
			appVersion = snap.Build.AppVersion
			buildID = snap.Build.BuildID
			addonVersion = snap.AddonVersion
			addonCommit = snap.AddonCommit
			lastHeartbeat = snap.LastHeartbeat
			for k, v := range snap.Gauges {
				gauges[k] = v
			}
		}
		drift := srv.Drift != 0
		if haveSnap && manifestHash != "" && game.CurrentManifestHash != "" && manifestHash != game.CurrentManifestHash {
			drift = true
		}
		out = append(out, map[string]any{
			"server_id":             srv.ServerID,
			"kind":                  kind,
			"health":                health,
			"connected":             connected,
			"declared":              declared,
			"capabilities":          caps,
			"manifest_capabilities": manifestCaps,
			"manifest_hash":         manifestHash,
			"current_manifest_hash": game.CurrentManifestHash,
			"drift":                 drift,
			"run_id":                runID,
			"app_version":           appVersion,
			"build_id":              buildID,
			"addon_version":         addonVersion,
			"addon_commit":          addonCommit,
			"last_seen_at":          srv.LastSeenAt,
			"last_heartbeat":        lastHeartbeat,
			"gauges":                gauges,
		})
	}
	for _, srv := range servers {
		snap, ok := snaps[srv.ServerID]
		add(srv, snap, ok)
	}
	for sid, snap := range snaps {
		if seen[sid] {
			continue
		}
		add(store.Server{GameID: gameID, ServerID: sid, Kind: snap.Kind}, snap, true)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i]["server_id"].(string) < out[j]["server_id"].(string)
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"game_id": gameID,
		"source":  "mixed",
		"servers": out,
	})
}

// --- errors ---

func groupJSON(g store.ErrorGroup) map[string]any {
	var sample any
	if strings.TrimSpace(g.Sample) == "" {
		sample = map[string]any{}
	} else if err := json.Unmarshal([]byte(g.Sample), &sample); err != nil {
		sample = g.Sample
	}
	return map[string]any{
		"group_id":    g.GroupID,
		"server_id":   g.ServerID,
		"scope":       g.Scope,
		"fingerprint": g.Fingerprint,
		"title":       g.Title,
		"status":      g.Status,
		"first_seen":  g.FirstSeen,
		"last_seen":   g.LastSeen,
		"count":       g.Count,
		"sample":      sample,
	}
}

func (s *Server) handleErrors(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r)
	gameID := r.PathValue("g")
	if _, ok := s.authorizeGame(w, r, p, gameID, config.RoleViewer, "errors.list"); !ok {
		return
	}
	q := r.URL.Query()
	status := strings.TrimSpace(q.Get("status"))
	if status != "" && status != "open" && status != "resolved" && status != "ignored" {
		writeError(w, http.StatusBadRequest, "invalid_status")
		return
	}
	serverID := strings.TrimSpace(q.Get("server"))
	var since int64
	rangeStr := strings.TrimSpace(q.Get("range"))
	if rangeStr != "" && rangeStr != "all" {
		dur, err := parseRangeDuration(rangeStr)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid_range")
			return
		}
		since = s.nowMS() - int64(dur/time.Millisecond)
	}
	groups, err := s.st.ListErrorGroupsFiltered(r.Context(), store.ErrorGroupFilter{
		GameID: gameID, Status: status, ServerID: serverID, Since: since,
	})
	if err != nil {
		s.logger.Error("list error groups", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	out := make([]map[string]any, 0, len(groups))
	for _, g := range groups {
		out = append(out, groupJSON(g))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"game_id": gameID,
		"source":  "raw",
		"errors":  out,
	})
}

func (s *Server) handleErrorDetail(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r)
	gameID := r.PathValue("g")
	groupID := r.PathValue("id")
	if _, ok := s.authorizeGame(w, r, p, gameID, config.RoleViewer, "errors.get"); !ok {
		return
	}
	ctx := r.Context()
	g, err := s.st.GetErrorGroup(ctx, gameID, groupID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found")
			return
		}
		s.logger.Error("get error group", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	events, err := s.st.ListErrorEvents(ctx, gameID, groupID, 50)
	if err != nil {
		s.logger.Error("list error events", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	samples := make([]map[string]any, 0, len(events))
	for _, e := range events {
		var detail any
		if strings.TrimSpace(e.Detail) == "" {
			detail = map[string]any{}
		} else if err := json.Unmarshal([]byte(e.Detail), &detail); err != nil {
			detail = e.Detail
		}
		samples = append(samples, map[string]any{
			"id":          e.ID,
			"group_id":    e.GroupID,
			"server_id":   e.ServerID,
			"run_id":      e.RunID,
			"at":          e.At,
			"received_at": e.ReceivedAt,
			"release":     e.Release,
			"platform":    e.Platform,
			"player_ref":  e.PlayerRef,
			"install_id":  e.InstallID,
			"detail":      detail,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"game_id": gameID,
		"source":  "raw",
		"error":   groupJSON(*g),
		"samples": samples,
	})
}

func (s *Server) handleErrorStatus(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r)
	gameID := r.PathValue("g")
	groupID := r.PathValue("id")
	if _, ok := s.authorizeGame(w, r, p, gameID, config.RoleModerator, "error.status"); !ok {
		return
	}
	var body struct {
		Status string `json:"status"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	status := strings.TrimSpace(body.Status)
	switch status {
	case "open", "resolved", "ignored":
	default:
		writeError(w, http.StatusBadRequest, "invalid_status")
		return
	}
	ctx := r.Context()
	if err := s.st.UpdateErrorGroupStatus(ctx, gameID, groupID, status); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found")
			return
		}
		s.logger.Error("update error status", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	s.auditOK(r, p, "error.status", gameID, "", groupID, map[string]any{"status": status})
	g, err := s.st.GetErrorGroup(ctx, gameID, groupID)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "group_id": groupID, "status": status})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "error": groupJSON(*g)})
}

// --- /audit ---

func (s *Server) handleAudit(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r)
	ctx := r.Context()
	q := r.URL.Query()
	gameID := strings.TrimSpace(q.Get("game_id"))
	limit := 100
	if raw := strings.TrimSpace(q.Get("limit")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			writeError(w, http.StatusBadRequest, "invalid_limit")
			return
		}
		if n > 500 {
			n = 500
		}
		limit = n
	}
	filter := store.AuditFilter{Limit: limit}
	if gameID != "" {
		if _, ok := s.authorizeGame(w, r, p, gameID, config.RoleOperator, "audit.list"); !ok {
			return
		}
		filter.GameID = gameID
	} else {
		if !s.grants.IsGlobalOwner(p.login) {
			s.auditDenied(r, p.login, "none", "audit.list", "", "/api/v1/audit", map[string]any{"reason": "owner_required"}, requestIDFrom(r))
			writeError(w, http.StatusForbidden, "forbidden")
			return
		}
		filter.All = true
	}
	rows, err := s.st.ListAuditRows(ctx, filter)
	if err != nil {
		s.logger.Error("list audit", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	entries := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		params, remote, rid := audit.SplitReserved(row.Params)
		entries = append(entries, map[string]any{
			"id":         row.ID,
			"at":         row.At,
			"actor":      row.Actor,
			"role":       row.Role,
			"action":     row.Action,
			"game_id":    row.GameID,
			"server_id":  row.ServerID,
			"target":     row.Target,
			"params":     params,
			"result":     row.Result,
			"remote":     remote,
			"request_id": rid,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"source":  "raw",
		"entries": entries,
	})
}

// --- SSE ---

func (s *Server) handleStream(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r)
	q := r.URL.Query()
	gameID := strings.TrimSpace(q.Get("game_id"))
	var allowedGame func(string) bool
	if gameID != "" {
		if _, ok := s.authorizeGame(w, r, p, gameID, config.RoleViewer, "stream.open"); !ok {
			return
		}
		allowedGame = func(g string) bool { return g == gameID }
	} else {
		if len(s.grants.ForLogin(p.login)) == 0 {
			s.auditDenied(r, p.login, "none", "stream.open", "", r.URL.Path, nil, "")
			writeError(w, http.StatusForbidden, "forbidden")
			return
		}
		allowedGame = func(g string) bool {
			return config.RoleRank(s.grants.EffectiveRole(p.login, g)) >= config.RoleRank(config.RoleViewer)
		}
	}
	topics := map[string]bool{}
	if raw := strings.TrimSpace(q.Get("topics")); raw != "" {
		for _, t := range strings.Split(raw, ",") {
			t = strings.TrimSpace(t)
			if t != "" {
				topics[t] = true
			}
		}
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming_unsupported")
		return
	}
	ch := make(chan hub.Event, 64)
	sub := s.hub.Subscribe(func(ev hub.Event) {
		select {
		case ch <- ev:
		default:
		}
	})
	defer s.hub.Unsubscribe(sub)

	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(": connected\n\n"))
	flusher.Flush()
	ticker := time.NewTicker(s.heartbeat)
	defer ticker.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
			if _, err := w.Write([]byte(": heartbeat\n\n")); err != nil {
				return
			}
			flusher.Flush()
		case ev := <-ch:
			if len(topics) > 0 && !topics[ev.Type] {
				continue
			}
			if !allowedGame(ev.GameID) {
				continue
			}
			data, err := json.Marshal(ev)
			if err != nil {
				continue
			}
			if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Type, data); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

// --- range parsing ---

func parseRangeDuration(s string) (time.Duration, error) {
	s = strings.TrimSpace(strings.ToLower(s))
	if s == "" {
		return 0, errors.New("empty range")
	}
	if s == "all" {
		return 0, errors.New("invalid range")
	}
	unit := s[len(s)-1]
	numStr := s[:len(s)-1]
	if numStr == "" {
		return 0, errors.New("invalid range")
	}
	n, err := strconv.Atoi(numStr)
	if err != nil || n <= 0 {
		return 0, errors.New("invalid range")
	}
	var mult time.Duration
	switch unit {
	case 'm':
		mult = time.Minute
	case 'h':
		mult = time.Hour
	case 'd':
		mult = 24 * time.Hour
	case 'w':
		mult = 7 * 24 * time.Hour
	default:
		return 0, errors.New("invalid range")
	}
	d := time.Duration(n) * mult
	if d > 24*time.Hour {
		return 0, errors.New("range too large")
	}
	return d, nil
}
