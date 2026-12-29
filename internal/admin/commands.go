package admin

import (
	"errors"
	"net/http"
	"strings"

	"github.com/ammunoz/peekaboo/internal/audit"
	"github.com/ammunoz/peekaboo/internal/commands"
)

func (s *Server) writeCommandError(w http.ResponseWriter, err error) {
	var ce *commands.Error
	if errors.As(err, &ce) {
		if ce.Status >= 500 {
			s.logger.Error("command request", "err", err, "code", ce.Code)
		}
		writeJSON(w, ce.Status, map[string]any{"error": ce.Code, "message": ce.Message})
		return
	}
	s.logger.Error("command request", "err", err)
	writeError(w, http.StatusInternalServerError, "internal_error")
}

func (s *Server) handleCommandsList(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r)
	gameID := r.PathValue("g")
	if _, ok := s.authorizeModule(w, r, p, gameID, "commands", "commands.list"); !ok {
		return
	}
	serverID := strings.TrimSpace(r.URL.Query().Get("server"))
	res, err := s.commands.List(r.Context(), gameID, serverID)
	if err != nil {
		s.writeCommandError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"game_id":   res.GameID,
		"server_id": res.ServerID,
		"source":    "mixed",
		"handlers":  res.Handlers,
		"commands":  res.Commands,
		"recent":    res.Recent,
	})
}

func (s *Server) handleCommandsGet(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r)
	gameID := r.PathValue("g")
	if _, ok := s.authorizeModule(w, r, p, gameID, "commands", "commands.get"); !ok {
		return
	}
	view, err := s.commands.Get(r.Context(), gameID, r.PathValue("id"))
	if err != nil {
		s.writeCommandError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"game_id": gameID,
		"source":  "raw",
		"command": view,
	})
}

func (s *Server) handleCommandsCreate(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r)
	gameID := r.PathValue("g")
	if _, ok := s.authorizeModule(w, r, p, gameID, "commands", "commands.create"); !ok {
		return
	}
	var req commands.InvokeRequest
	if !decodeBody(w, r, &req) {
		return
	}
	role := s.grants.EffectiveRole(p.login, gameID)
	view, idempotent, err := s.commands.Invoke(r.Context(), gameID, commands.Meta{
		Actor:     p.login,
		Role:      role,
		Remote:    audit.RemoteHost(r),
		RequestID: requestIDFrom(r),
	}, req)
	if err != nil {
		s.writeCommandError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"idempotent": idempotent,
		"command":    view,
	})
}
