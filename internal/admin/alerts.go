package admin

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/ammunoz/peekaboo/internal/config"
	"github.com/ammunoz/peekaboo/internal/hub"
	"github.com/ammunoz/peekaboo/internal/store"
)

func jsonObject(raw string) map[string]any {
	out := map[string]any{}
	if strings.TrimSpace(raw) == "" {
		return out
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil || out == nil {
		return map[string]any{}
	}
	return out
}

func alertView(a store.Alert) map[string]any {
	return map[string]any{
		"alert_id":        a.AlertID,
		"game_id":         a.GameID,
		"server_id":       a.ServerID,
		"kind":            a.Kind,
		"severity":        a.Severity,
		"state":           a.State,
		"message":         a.Message,
		"value":           a.Value,
		"context":         jsonObject(a.Context),
		"opened_at":       a.OpenedAt,
		"fired_at":        a.FiredAt,
		"acknowledged_at": a.AcknowledgedAt,
		"acknowledged_by": a.AckBy,
		"resolved_at":     a.ResolvedAt,
	}
}

func alertRuleView(r store.AlertRule) map[string]any {
	return map[string]any{
		"game_id":   r.GameID,
		"server_id": r.ServerID,
		"kind":      r.Kind,
		"enabled":   r.Enabled,
		"params":    jsonObject(r.Params),
		"for_s":     r.ForS,
		"hold_s":    r.HoldS,
	}
}

func (s *Server) publishAlert(a store.Alert, from, to, actor string, at int64) {
	if s.hub == nil {
		return
	}
	s.hub.Publish(hub.Event{
		Type:     "alert",
		GameID:   a.GameID,
		ServerID: a.ServerID,
		At:       at,
		Data: map[string]any{
			"alert":      alertView(a),
			"alert_id":   a.AlertID,
			"kind":       a.Kind,
			"state":      a.State,
			"from_state": from,
			"to_state":   to,
			"actor":      actor,
			"server_id":  a.ServerID,
			"severity":   a.Severity,
		},
	})
}

func (s *Server) handleAlertsList(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r)
	gameID := r.PathValue("g")
	if _, ok := s.authorizeGame(w, r, p, gameID, config.RoleViewer, "alerts.list"); !ok {
		return
	}
	q := r.URL.Query()
	state := strings.TrimSpace(q.Get("state"))
	switch state {
	case "", store.AlertPending, store.AlertFiring, store.AlertAcknowledged, store.AlertResolved:
	default:
		writeError(w, http.StatusBadRequest, "invalid_state")
		return
	}
	serverID := strings.TrimSpace(q.Get("server"))
	alerts, err := s.st.ListAlerts(r.Context(), gameID, state, serverID)
	if err != nil {
		s.logger.Error("list alerts", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	out := make([]map[string]any, 0, len(alerts))
	for _, a := range alerts {
		out = append(out, alertView(a))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"game_id": gameID,
		"source":  "raw",
		"alerts":  out,
	})
}

func (s *Server) handleAlertAck(w http.ResponseWriter, r *http.Request) {
	s.handleAlertTransition(w, r, "ack")
}

func (s *Server) handleAlertResolve(w http.ResponseWriter, r *http.Request) {
	s.handleAlertTransition(w, r, "resolve")
}

func (s *Server) handleAlertTransition(w http.ResponseWriter, r *http.Request, action string) {
	p := principalFrom(r)
	gameID := r.PathValue("g")
	auditAction := "alert." + action
	if _, ok := s.authorizeGame(w, r, p, gameID, config.RoleModerator, auditAction); !ok {
		return
	}
	alertID := strings.TrimSpace(r.PathValue("id"))
	if alertID == "" {
		writeError(w, http.StatusNotFound, "not_found")
		return
	}
	ctx := r.Context()
	a, err := s.st.GetAlert(ctx, gameID, alertID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found")
			return
		}
		s.logger.Error("get alert", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	nowMS := s.nowMS()
	if action == "ack" {
		if a.State == store.AlertResolved {
			writeError(w, http.StatusConflict, "alert_resolved")
			return
		}
		if a.State != store.AlertAcknowledged {
			from := a.State
			a.State = store.AlertAcknowledged
			a.AckBy = p.login
			ackAt := nowMS
			a.AcknowledgedAt = &ackAt
			if err := s.st.TransitionAlert(ctx, *a, from, nowMS, p.login); err != nil {
				s.logger.Error("ack alert", "err", err)
				writeError(w, http.StatusInternalServerError, "internal_error")
				return
			}
			s.publishAlert(*a, from, a.State, p.login, nowMS)
			s.auditOK(r, p, auditAction, gameID, a.ServerID, a.AlertID,
				map[string]any{"kind": a.Kind, "from_state": from, "to_state": a.State})
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "alert": alertView(*a)})
		return
	}
	// resolve
	if a.State != store.AlertResolved {
		from := a.State
		a.State = store.AlertResolved
		resAt := nowMS
		a.ResolvedAt = &resAt
		a.ClearSince = nil
		if err := s.st.TransitionAlert(ctx, *a, from, nowMS, p.login); err != nil {
			s.logger.Error("resolve alert", "err", err)
			writeError(w, http.StatusInternalServerError, "internal_error")
			return
		}
		s.publishAlert(*a, from, a.State, p.login, nowMS)
		s.auditOK(r, p, auditAction, gameID, a.ServerID, a.AlertID,
			map[string]any{"kind": a.Kind, "from_state": from, "to_state": a.State})
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "alert": alertView(*a)})
}

func (s *Server) handleAlertRulesList(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r)
	gameID := r.PathValue("g")
	if _, ok := s.authorizeGame(w, r, p, gameID, config.RoleViewer, "alert_rules.list"); !ok {
		return
	}
	serverID := strings.TrimSpace(r.URL.Query().Get("server"))
	if serverID != "" {
		if _, err := s.st.GetServer(r.Context(), gameID, serverID); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				writeError(w, http.StatusNotFound, "not_found")
				return
			}
			s.logger.Error("get server", "err", err)
			writeError(w, http.StatusInternalServerError, "internal_error")
			return
		}
	}
	rules, err := s.st.ListAlertRules(r.Context(), gameID, serverID)
	if err != nil {
		s.logger.Error("list alert rules", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	out := make([]map[string]any, 0, len(rules))
	for _, rule := range rules {
		out = append(out, alertRuleView(rule))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"game_id": gameID,
		"source":  "raw",
		"rules":   out,
	})
}

type alertRuleBody struct {
	Enabled *bool           `json:"enabled"`
	Params  json.RawMessage `json:"params"`
	ForS    *int64          `json:"for_s"`
	HoldS   *int64          `json:"hold_s"`
}

func (s *Server) handleAlertRuleUpdate(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r)
	gameID := r.PathValue("g")
	if _, ok := s.authorizeGame(w, r, p, gameID, config.RoleOperator, "alert_rule.update"); !ok {
		return
	}
	kind := strings.TrimSpace(r.PathValue("rule_id"))
	if !store.IsAlertKind(kind) {
		writeError(w, http.StatusNotFound, "not_found")
		return
	}
	ctx := r.Context()
	serverID := strings.TrimSpace(r.URL.Query().Get("server"))
	if serverID == "" {
		servers, err := s.st.ListServers(ctx, gameID)
		if err != nil {
			s.logger.Error("list servers", "err", err)
			writeError(w, http.StatusInternalServerError, "internal_error")
			return
		}
		if len(servers) == 1 {
			serverID = servers[0].ServerID
		} else {
			writeError(w, http.StatusBadRequest, "invalid_server")
			return
		}
	}
	srv, err := s.st.GetServer(ctx, gameID, serverID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found")
			return
		}
		s.logger.Error("get server", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	rule, err := s.st.GetAlertRule(ctx, gameID, serverID, kind)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found")
			return
		}
		s.logger.Error("get alert rule", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	var body alertRuleBody
	if !decodeBody(w, r, &body) {
		return
	}
	if body.Enabled != nil {
		rule.Enabled = *body.Enabled
	}
	if body.ForS != nil {
		if *body.ForS < 0 || *body.ForS > 7*86400 {
			writeError(w, http.StatusBadRequest, "invalid_for_s")
			return
		}
		rule.ForS = *body.ForS
	}
	if body.HoldS != nil {
		if *body.HoldS < 0 || *body.HoldS > 7*86400 {
			writeError(w, http.StatusBadRequest, "invalid_hold_s")
			return
		}
		rule.HoldS = *body.HoldS
	}
	if len(body.Params) > 0 && string(body.Params) != "null" {
		var provided map[string]any
		if err := json.Unmarshal(body.Params, &provided); err != nil || provided == nil {
			writeError(w, http.StatusBadRequest, "invalid_params")
			return
		}
		merged := jsonObject(rule.Params)
		for k, v := range provided {
			merged[k] = v
		}
		mb, _ := json.Marshal(merged)
		validated, err := store.ValidateAlertParams(kind, srv.Kind, string(mb))
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid_params")
			return
		}
		rule.Params = validated
	}
	if err := s.st.UpdateAlertRule(ctx, *rule); err != nil {
		s.logger.Error("update alert rule", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	s.auditOK(r, p, "alert_rule.update", gameID, serverID, kind, map[string]any{
		"enabled": rule.Enabled, "params": jsonObject(rule.Params),
		"for_s": rule.ForS, "hold_s": rule.HoldS,
	})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "rule": alertRuleView(*rule)})
}
