package admin

import (
	"net/http"
	"strings"

	"github.com/ammunoz/peekaboo/internal/audit"
	"github.com/ammunoz/peekaboo/internal/config"
	"github.com/ammunoz/peekaboo/internal/ops"
)

type opsPreviewBody struct {
	ServerID string `json:"server_id"`
	Action   string `json:"action"`
	Force    bool   `json:"force"`
	Reason   string `json:"reason"`
}

type opsActionBody struct {
	ServerID       string `json:"server_id"`
	Action         string `json:"action"`
	Force          bool   `json:"force"`
	Reason         string `json:"reason"`
	ConfirmPhrase  string `json:"confirm_phrase"`
	IdempotencyKey string `json:"idempotency_key"`
}

func (s *Server) handleOpsGet(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r)
	gameID := r.PathValue("g")
	role, ok := s.authorizeGame(w, r, p, gameID, config.RoleOperator, "ops.get")
	if !ok {
		return
	}
	serverID := strings.TrimSpace(r.URL.Query().Get("server"))
	if serverID == "" {
		serverID = strings.TrimSpace(r.URL.Query().Get("server_id"))
	}
	overview, oe := s.ops.GetOverview(r.Context(), gameID, serverID)
	if oe != nil {
		if !oe.Audited {
			s.auditDenied(r, p.login, role, "ops.get", gameID, serverID, map[string]any{"code": oe.Code}, requestIDFrom(r))
		}
		s.writeOpsError(w, oe)
		return
	}
	writeJSON(w, http.StatusOK, overview)
}

func (s *Server) writeOpsError(w http.ResponseWriter, oe *ops.OpError) {
	status := oe.Status
	if status < 400 {
		status = http.StatusInternalServerError
	}
	writeJSON(w, status, map[string]any{
		"error":    oe.Code,
		"message":  oe.Message,
		"blockers": oe.Blockers,
	})
}

func (s *Server) handleOpsPreview(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r)
	gameID := r.PathValue("g")
	role, ok := s.authorizeGame(w, r, p, gameID, config.RoleOperator, "ops.preview")
	if !ok {
		return
	}
	var body opsPreviewBody
	if !decodeBody(w, r, &body) {
		s.auditDenied(r, p.login, role, "ops.preview", gameID, body.ServerID, map[string]any{"code": "invalid_body"}, requestIDFrom(r))
		return
	}
	meta := ops.Meta{
		Actor: p.login, Role: role, Remote: audit.RemoteHost(r), RequestID: requestIDFrom(r),
	}
	res, oe := s.ops.Preview(r.Context(), meta, gameID, body.ServerID, body.Action, body.Force)
	if oe != nil {
		if !oe.Audited {
			s.auditDenied(r, p.login, role, "ops.preview", gameID, body.ServerID, map[string]any{"code": oe.Code}, requestIDFrom(r))
		}
		s.writeOpsError(w, oe)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleOpsAction(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r)
	gameID := r.PathValue("g")
	role, ok := s.authorizeGame(w, r, p, gameID, config.RoleOperator, "ops.action")
	if !ok {
		return
	}
	var body opsActionBody
	if !decodeBody(w, r, &body) {
		s.auditDenied(r, p.login, role, "ops.action", gameID, body.ServerID, map[string]any{"code": "invalid_body"}, requestIDFrom(r))
		return
	}
	meta := ops.Meta{
		Actor: p.login, Role: role, Remote: audit.RemoteHost(r), RequestID: requestIDFrom(r),
	}
	job, idempotent, oe := s.ops.Execute(r.Context(), meta, gameID, ops.ExecuteRequest{
		ServerID:       body.ServerID,
		Action:         body.Action,
		Force:          body.Force,
		Reason:         body.Reason,
		ConfirmPhrase:  body.ConfirmPhrase,
		IdempotencyKey: body.IdempotencyKey,
	})
	if oe == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":         true,
			"idempotent": idempotent,
			"job":        job,
			"result":     job.Result,
		})
		return
	}
	if !oe.Audited {
		s.auditDenied(r, p.login, role, "ops.action", gameID, body.ServerID, map[string]any{"code": oe.Code}, requestIDFrom(r))
	}
	if oe.Status == http.StatusOK {
		// The action ran and failed (non-zero exit, timeout, probe failure).
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":       false,
			"error":    oe.Code,
			"message":  oe.Message,
			"blockers": oe.Blockers,
			"job":      job,
		})
		return
	}
	status := oe.Status
	if status < 400 {
		status = http.StatusInternalServerError
	}
	resp := map[string]any{
		"error":    oe.Code,
		"message":  oe.Message,
		"blockers": oe.Blockers,
	}
	if job.JobID != "" {
		resp["job_id"] = job.JobID
		resp["job"] = job
	}
	writeJSON(w, status, resp)
}

func (s *Server) handleOpsJob(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r)
	gameID := r.PathValue("g")
	role, ok := s.authorizeGame(w, r, p, gameID, config.RoleOperator, "ops.job")
	if !ok {
		return
	}
	job, oe := s.ops.GetJob(r.Context(), gameID, r.PathValue("id"))
	if oe != nil {
		if !oe.Audited {
			s.auditDenied(r, p.login, role, "ops.job", gameID, "", map[string]any{"code": oe.Code}, requestIDFrom(r))
		}
		s.writeOpsError(w, oe)
		return
	}
	writeJSON(w, http.StatusOK, job)
}
