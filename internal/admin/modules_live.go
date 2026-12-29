package admin

import (
	"database/sql"
	"net/http"
	"strings"
)

func (s *Server) handleLive(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r)
	gameID := r.PathValue("g")
	if _, ok := s.authorizeModule(w, r, p, gameID, "rooms", "live.get"); !ok {
		return
	}
	serverFilter := strings.TrimSpace(r.URL.Query().Get("server"))
	servers := make([]map[string]any, 0)
	for _, snap := range s.hub.ListGame(gameID) {
		if serverFilter != "" && snap.ServerID != serverFilter {
			continue
		}
		rooms := make([]map[string]any, 0, len(snap.Rooms))
		for _, id := range sortedKeys(snap.Rooms) {
			rooms = append(rooms, map[string]any{
				"room_id": id,
				"state":   snap.Rooms[id],
			})
		}
		servers = append(servers, map[string]any{
			"server_id": snap.ServerID,
			"health":    s.hub.HealthOf(snap),
			"connected": snap.Connected,
			"rooms":     rooms,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"game_id": gameID,
		"source":  "raw",
		"servers": servers,
	})
}

func (s *Server) handleMatches(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r)
	gameID := r.PathValue("g")
	if _, ok := s.authorizeModule(w, r, p, gameID, "matches", "matches.list"); !ok {
		return
	}
	spec, ok := s.parseRangeOr400(w, r, "7d")
	if !ok {
		return
	}
	q := r.URL.Query()
	serverID := strings.TrimSpace(q.Get("server"))
	query := `SELECT m.server_id, m.match_id, m.room_id, m.started_at, m.ended_at, m.reason,
		(SELECT count(*) FROM rounds rd
		 WHERE rd.game_id = m.game_id AND rd.server_id = m.server_id AND rd.match_id = m.match_id) AS rounds,
		(SELECT count(DISTINCT rp.player_ref) FROM round_players rp
		 WHERE rp.game_id = m.game_id AND rp.server_id = m.server_id AND rp.match_id = m.match_id) AS players
		FROM matches m WHERE m.game_id = ?`
	args := []any{gameID}
	if serverID != "" {
		query += ` AND m.server_id = ?`
		args = append(args, serverID)
	}
	if !spec.All {
		query += ` AND m.started_at >= ?`
		args = append(args, spec.Since)
	}
	query += ` ORDER BY m.started_at DESC, m.match_id DESC LIMIT 200`
	rows, err := s.st.ReadDB().QueryContext(r.Context(), query, args...)
	if err != nil {
		s.logger.Error("list matches", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	defer rows.Close()
	matches := make([]map[string]any, 0)
	for rows.Next() {
		var server, matchID, room, reason string
		var started int64
		var ended sql.NullInt64
		var rounds, players int64
		if err := rows.Scan(&server, &matchID, &room, &started, &ended, &reason, &rounds, &players); err != nil {
			s.logger.Error("scan match", "err", err)
			writeError(w, http.StatusInternalServerError, "internal_error")
			return
		}
		var endedVal any
		if ended.Valid {
			endedVal = ended.Int64
		}
		matches = append(matches, map[string]any{
			"server_id":  server,
			"match_id":   matchID,
			"room_id":    room,
			"started_at": started,
			"ended_at":   endedVal,
			"reason":     reason,
			"rounds":     rounds,
			"players":    players,
		})
	}
	if err := rows.Err(); err != nil {
		s.logger.Error("iterate matches", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"game_id": gameID,
		"source":  "raw",
		"matches": matches,
	})
}
