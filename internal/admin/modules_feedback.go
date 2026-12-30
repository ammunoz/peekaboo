package admin

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"github.com/ammunoz/peekaboo/internal/audit"
	"github.com/ammunoz/peekaboo/internal/config"
	"github.com/ammunoz/peekaboo/internal/feedback"
	"github.com/ammunoz/peekaboo/internal/hub"
	"github.com/ammunoz/peekaboo/internal/manifest"
	"github.com/ammunoz/peekaboo/internal/store"
)

type feedbackFormListRow struct {
	FormID      string
	Version     int
	Definition  string
	FirstSeenAt int64
}

type feedbackResponseDetailRow struct {
	ID          int64
	ServerID    string
	FormID      string
	FormVersion int
	Source      string
	HasComment  bool
	ReviewedAt  sql.NullInt64
	ReviewedBy  string
	Activity    string
	Release     string
	Platform    string
	RoomID      string
	MatchID     string
	Round       sql.NullInt64
	PlayerRef   string
	OccurredAt  int64
}

type feedbackAnswerDetailRow struct {
	Key  string
	Num  sql.NullFloat64
	Text sql.NullString
}

func (s *Server) handleFeedbackForms(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r)
	gameID := r.PathValue("g")
	m, ok := s.authorizeModule(w, r, p, gameID, "feedback", "feedback.forms")
	if !ok {
		return
	}
	ctx := r.Context()
	rows, err := s.st.ReadDB().QueryContext(ctx, `
		SELECT form_id, version, definition, first_seen_at
		FROM feedback_forms
		WHERE game_id = ?
		ORDER BY form_id, version`, gameID)
	if err != nil {
		s.logger.Error("list feedback forms", "err", err, "game_id", gameID)
		writeError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	var list []feedbackFormListRow
	for rows.Next() {
		var row feedbackFormListRow
		if err := rows.Scan(&row.FormID, &row.Version, &row.Definition, &row.FirstSeenAt); err != nil {
			rows.Close()
			s.logger.Error("scan feedback form", "err", err, "game_id", gameID)
			writeError(w, http.StatusInternalServerError, "internal_error")
			return
		}
		list = append(list, row)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		s.logger.Error("iterate feedback forms", "err", err, "game_id", gameID)
		writeError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	rows.Close()

	counts := map[string]int64{}
	crows, err := s.st.ReadDB().QueryContext(ctx, `
		SELECT form_id, form_version, COUNT(*)
		FROM feedback_responses
		WHERE game_id = ?
		GROUP BY form_id, form_version`, gameID)
	if err != nil {
		s.logger.Error("count feedback responses", "err", err, "game_id", gameID)
		writeError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	for crows.Next() {
		var formID string
		var version int
		var n int64
		if err := crows.Scan(&formID, &version, &n); err != nil {
			crows.Close()
			s.logger.Error("scan feedback response count", "err", err, "game_id", gameID)
			writeError(w, http.StatusInternalServerError, "internal_error")
			return
		}
		counts[formID+"\x00"+strconv.Itoa(version)] = n
	}
	if err := crows.Err(); err != nil {
		crows.Close()
		s.logger.Error("iterate feedback response counts", "err", err, "game_id", gameID)
		writeError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	crows.Close()

	currentVersions := map[string]int{}
	if m != nil {
		for _, f := range m.Feedback {
			if f.Version > currentVersions[f.ID] {
				currentVersions[f.ID] = f.Version
			}
		}
	}

	type formGroup struct {
		id       string
		label    string
		versions []map[string]any
	}
	groups := []*formGroup{}
	byID := map[string]*formGroup{}
	for _, row := range list {
		group, ok := byID[row.FormID]
		if !ok {
			group = &formGroup{id: row.FormID, versions: []map[string]any{}}
			byID[row.FormID] = group
			groups = append(groups, group)
		}
		if parsed, err := feedback.ParseForm(row.Definition); err == nil {
			group.label = parsed.Label
		} else {
			s.logger.Error("parse feedback form definition", "err", err, "game_id", gameID, "form", row.FormID, "version", row.Version)
		}
		var definition any = row.Definition
		if json.Valid([]byte(row.Definition)) {
			definition = json.RawMessage(row.Definition)
		}
		group.versions = append(group.versions, map[string]any{
			"version":       row.Version,
			"current":       currentVersions[row.FormID] == row.Version,
			"definition":    definition,
			"responses":     counts[row.FormID+"\x00"+strconv.Itoa(row.Version)],
			"first_seen_at": row.FirstSeenAt,
		})
	}
	forms := make([]map[string]any, 0, len(groups))
	for _, group := range groups {
		forms = append(forms, map[string]any{
			"id":       group.id,
			"label":    group.label,
			"versions": group.versions,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"game_id": gameID,
		"forms":   forms,
	})
}

func parseFeedbackResponseID(raw string) (int64, bool) {
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		return 0, false
	}
	return id, true
}

func (s *Server) handleFeedbackResponseDetail(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r)
	gameID := r.PathValue("g")
	if _, ok := s.authorizeModule(w, r, p, gameID, "feedback", "feedback.get"); !ok {
		return
	}
	id, ok := parseFeedbackResponseID(r.PathValue("id"))
	if !ok {
		writeError(w, http.StatusNotFound, "not_found")
		return
	}
	view, err := s.feedbackResponseDetail(r.Context(), gameID, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found")
			return
		}
		s.logger.Error("get feedback response", "err", err, "game_id", gameID, "id", id)
		writeError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"game_id":  gameID,
		"source":   "raw",
		"response": view,
	})
}

func (s *Server) feedbackResponseDetail(ctx context.Context, gameID string, id int64) (map[string]any, error) {
	db := s.st.ReadDB()
	var row feedbackResponseDetailRow
	var hasComment int
	err := db.QueryRowContext(ctx, `
		SELECT id, server_id, form_id, form_version, source, has_comment,
			reviewed_at, reviewed_by, activity, release, platform, room_id,
			match_id, round, player_ref, occurred_at
		FROM feedback_responses
		WHERE game_id = ? AND id = ?`, gameID, id).Scan(
		&row.ID, &row.ServerID, &row.FormID, &row.FormVersion, &row.Source, &hasComment,
		&row.ReviewedAt, &row.ReviewedBy, &row.Activity, &row.Release, &row.Platform,
		&row.RoomID, &row.MatchID, &row.Round, &row.PlayerRef, &row.OccurredAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	row.HasComment = hasComment != 0

	arows, err := db.QueryContext(ctx, `
		SELECT a.question_key, a.num, a.text
		FROM feedback_answers a
		JOIN feedback_responses r ON r.id = a.response_id
		WHERE r.game_id = ? AND a.response_id = ?
		ORDER BY a.question_key`, gameID, id)
	if err != nil {
		return nil, err
	}
	var answerRows []feedbackAnswerDetailRow
	for arows.Next() {
		var a feedbackAnswerDetailRow
		if err := arows.Scan(&a.Key, &a.Num, &a.Text); err != nil {
			arows.Close()
			return nil, err
		}
		answerRows = append(answerRows, a)
	}
	if err := arows.Err(); err != nil {
		arows.Close()
		return nil, err
	}
	arows.Close()

	var form *manifest.FeedbackForm
	def, err := s.feedbackFormDefinition(ctx, gameID, row.FormID, row.FormVersion)
	switch {
	case err == nil:
		if parsed, perr := feedback.ParseForm(def); perr == nil {
			form = parsed
		} else {
			s.logger.Error("parse feedback form definition", "err", perr, "game_id", gameID, "form", row.FormID, "version", row.FormVersion)
		}
	case errors.Is(err, store.ErrNotFound):
		// Keep serving the response even if its form definition is missing.
	default:
		return nil, err
	}

	types := map[string]string{}
	anonymous := false
	if form != nil {
		anonymous = form.Anonymous
		for _, q := range form.Questions {
			types[q.Key] = q.Type
		}
	}
	answers := map[string]any{}
	for _, a := range answerRows {
		answers[a.Key] = feedbackAnswerValue(types[a.Key], a)
	}
	return feedbackResponseView(row, answers, anonymous), nil
}

func (s *Server) feedbackFormDefinition(ctx context.Context, gameID, formID string, version int) (string, error) {
	var definition string
	err := s.st.ReadDB().QueryRowContext(ctx, `
		SELECT definition FROM feedback_forms
		WHERE game_id = ? AND form_id = ? AND version = ?`,
		gameID, formID, version).Scan(&definition)
	if errors.Is(err, sql.ErrNoRows) {
		return "", store.ErrNotFound
	}
	return definition, err
}

func feedbackAnswerValue(qType string, a feedbackAnswerDetailRow) any {
	switch qType {
	case manifest.TypeBool:
		if a.Num.Valid {
			return a.Num.Float64 != 0
		}
		return false
	case manifest.TypeInt:
		if a.Num.Valid {
			return int64(a.Num.Float64)
		}
		return nil
	case manifest.TypeFloat:
		if a.Num.Valid {
			return a.Num.Float64
		}
		return nil
	case manifest.TypeString, manifest.TypeEnum:
		if a.Text.Valid {
			return a.Text.String
		}
		return ""
	}
	if a.Num.Valid {
		return a.Num.Float64
	}
	if a.Text.Valid {
		return a.Text.String
	}
	return nil
}

func feedbackResponseView(row feedbackResponseDetailRow, answers map[string]any, anonymous bool) map[string]any {
	var reviewedAt any
	if row.ReviewedAt.Valid {
		reviewedAt = row.ReviewedAt.Int64
	}
	return map[string]any{
		"id":          row.ID,
		"occurred_at": row.OccurredAt,
		"form":        row.FormID,
		"version":     row.FormVersion,
		"source":      row.Source,
		"answers":     answers,
		"has_comment": row.HasComment,
		"reviewed_at": reviewedAt,
		"reviewed_by": row.ReviewedBy,
		"activity":    row.Activity,
		"release":     row.Release,
		"platform":    row.Platform,
		"room_id":     row.RoomID,
		"match_id":    row.MatchID,
		"round":       nullIntPtr(row.Round),
		"player_ref":  row.PlayerRef,
		"anonymous":   anonymous,
	}
}

func (s *Server) feedbackResponseMeta(ctx context.Context, gameID string, id int64) (formID string, version int, serverID string, err error) {
	err = s.st.ReadDB().QueryRowContext(ctx, `
		SELECT form_id, form_version, server_id
		FROM feedback_responses
		WHERE game_id = ? AND id = ?`, gameID, id).Scan(&formID, &version, &serverID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", 0, "", store.ErrNotFound
	}
	return formID, version, serverID, err
}

func (s *Server) publishFeedbackChanged(gameID, serverID string) {
	if s.hub == nil {
		return
	}
	s.hub.Publish(hub.Event{Type: "feedback", GameID: gameID, ServerID: serverID})
}

func (s *Server) handleFeedbackReview(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r)
	gameID := r.PathValue("g")
	action := "feedback.review"
	role, ok := s.authorizeGame(w, r, p, gameID, config.RoleModerator, action)
	if !ok {
		return
	}
	if _, ok := s.authorizeModule(w, r, p, gameID, "feedback", action); !ok {
		return
	}
	var body struct {
		Reviewed *bool `json:"reviewed"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	if body.Reviewed == nil {
		writeError(w, http.StatusBadRequest, "invalid_body")
		return
	}
	id, ok := parseFeedbackResponseID(r.PathValue("id"))
	if !ok {
		writeError(w, http.StatusNotFound, "not_found")
		return
	}
	ctx := r.Context()
	formID, version, serverID, err := s.feedbackResponseMeta(ctx, gameID, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found")
			return
		}
		s.logger.Error("get feedback response meta", "err", err, "game_id", gameID, "id", id)
		writeError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	now := s.nowMS()
	entry, err := s.audit.Build(audit.Entry{
		At:        now,
		Actor:     p.login,
		Role:      role,
		Action:    action,
		GameID:    gameID,
		ServerID:  serverID,
		Target:    strconv.FormatInt(id, 10),
		Params:    map[string]any{"form": formID, "version": version, "reviewed": *body.Reviewed},
		Result:    "ok",
		Remote:    audit.RemoteHost(r),
		RequestID: requestIDFrom(r),
	})
	if err != nil {
		s.logger.Error("build feedback review audit", "err", err, "game_id", gameID, "id", id)
		writeError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if err := s.st.SetFeedbackReviewed(ctx, gameID, id, *body.Reviewed, p.login, now, entry); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found")
			return
		}
		s.logger.Error("set feedback reviewed", "err", err, "game_id", gameID, "id", id)
		writeError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	s.publishFeedbackChanged(gameID, serverID)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleFeedbackDelete(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r)
	gameID := r.PathValue("g")
	action := "feedback.delete"
	role, ok := s.authorizeGame(w, r, p, gameID, config.RoleModerator, action)
	if !ok {
		return
	}
	if _, ok := s.authorizeModule(w, r, p, gameID, "feedback", action); !ok {
		return
	}
	id, ok := parseFeedbackResponseID(r.PathValue("id"))
	if !ok {
		writeError(w, http.StatusNotFound, "not_found")
		return
	}
	ctx := r.Context()
	formID, version, serverID, err := s.feedbackResponseMeta(ctx, gameID, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found")
			return
		}
		s.logger.Error("get feedback response meta", "err", err, "game_id", gameID, "id", id)
		writeError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	now := s.nowMS()
	entry, err := s.audit.Build(audit.Entry{
		At:        now,
		Actor:     p.login,
		Role:      role,
		Action:    action,
		GameID:    gameID,
		ServerID:  serverID,
		Target:    strconv.FormatInt(id, 10),
		Params:    map[string]any{"form": formID, "version": version},
		Result:    "ok",
		Remote:    audit.RemoteHost(r),
		RequestID: requestIDFrom(r),
	})
	if err != nil {
		s.logger.Error("build feedback delete audit", "err", err, "game_id", gameID, "id", id)
		writeError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if err := s.st.DeleteFeedbackResponse(ctx, gameID, id, now, entry); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found")
			return
		}
		s.logger.Error("delete feedback response", "err", err, "game_id", gameID, "id", id)
		writeError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	s.publishFeedbackChanged(gameID, serverID)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
