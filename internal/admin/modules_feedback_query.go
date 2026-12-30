package admin

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/ammunoz/peekaboo/internal/feedback"
	"github.com/ammunoz/peekaboo/internal/manifest"
	"github.com/ammunoz/peekaboo/internal/store"
)

// FeedbackSummaryCap caps the number of responses read for each summary
// period. It is a variable so tests can lower it.
var FeedbackSummaryCap = 50000

const feedbackDayMS = int64(24 * 60 * 60 * 1000)

type feedbackFilter struct {
	gameID   string
	formID   string
	version  int
	form     *manifest.FeedbackForm
	spec     rangeSpec
	from     int64
	to       int64
	hasFrom  bool
	serverID string
	activity string
	release  string
	platform string
	answers  feedback.AnswerFilter
	keys     []string
}

func (s *Server) parseFeedbackFilters(w http.ResponseWriter, r *http.Request) (*feedbackFilter, bool) {
	q := r.URL.Query()
	formID := strings.TrimSpace(q.Get("form"))
	versionRaw := strings.TrimSpace(q.Get("version"))
	if formID == "" || versionRaw == "" {
		writeError(w, http.StatusNotFound, "not_found")
		return nil, false
	}
	version, err := strconv.Atoi(versionRaw)
	if err != nil || version <= 0 {
		writeError(w, http.StatusNotFound, "not_found")
		return nil, false
	}
	spec, ok := s.parseRangeOr400(w, r, "30d")
	if !ok {
		return nil, false
	}
	if !spec.All && !(strings.HasSuffix(spec.Raw, "d") || strings.HasSuffix(spec.Raw, "w")) {
		writeError(w, http.StatusBadRequest, "invalid_range")
		return nil, false
	}
	gameID := r.PathValue("g")
	ctx := r.Context()
	row, err := s.st.GetFeedbackForm(ctx, gameID, formID, version)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found")
			return nil, false
		}
		s.logger.Error("get feedback form definition", "err", err, "game_id", gameID, "form", formID, "version", version)
		writeError(w, http.StatusInternalServerError, "internal_error")
		return nil, false
	}
	form, err := feedback.ParseForm(row.Definition)
	if err != nil {
		s.logger.Error("parse feedback form definition", "err", err, "game_id", gameID, "form", formID, "version", version)
		writeError(w, http.StatusInternalServerError, "internal_error")
		return nil, false
	}
	f := &feedbackFilter{
		gameID:   gameID,
		formID:   formID,
		version:  version,
		form:     form,
		spec:     spec,
		serverID: strings.TrimSpace(q.Get("server")),
		activity: strings.TrimSpace(q.Get("activity")),
		release:  strings.TrimSpace(q.Get("release")),
		platform: strings.TrimSpace(q.Get("platform")),
		answers:  feedback.AnswerFilter{},
	}
	if spec.All {
		f.to = s.nowMS() + 1
	} else {
		duration := int64(spec.Days * float64(feedbackDayMS))
		f.from = spec.Since
		f.to = spec.Since + duration
		f.hasFrom = true
	}
	for _, raw := range q["answer"] {
		key, idxRaw, cut := strings.Cut(raw, ":")
		if !cut {
			writeError(w, http.StatusBadRequest, "invalid_filter")
			return nil, false
		}
		idx, err := strconv.Atoi(idxRaw)
		var question *manifest.FeedbackQuestion
		for i := range form.Questions {
			if form.Questions[i].Key == key {
				question = &form.Questions[i]
				break
			}
		}
		if err != nil || question == nil || question.Type == manifest.TypeString {
			writeError(w, http.StatusBadRequest, "invalid_filter")
			return nil, false
		}
		buckets := feedback.Buckets(*question)
		if idx < 0 || idx >= len(buckets) {
			writeError(w, http.StatusBadRequest, "invalid_filter")
			return nil, false
		}
		f.answers[key] = idx
	}
	for key := range f.answers {
		f.keys = append(f.keys, key)
	}
	sort.Strings(f.keys)
	return f, true
}

type feedbackSQLBuilder struct {
	conds []string
	args  []any
}

func (b *feedbackSQLBuilder) add(conds []string, args []any) {
	b.conds = append(b.conds, conds...)
	b.args = append(b.args, args...)
}

func (b *feedbackSQLBuilder) where() string {
	return strings.Join(b.conds, " AND ")
}

func feedbackBaseClause(f *feedbackFilter, alias string, hasFrom bool, from, to int64) ([]string, []any) {
	conds := []string{
		alias + ".game_id = ?",
		alias + ".form_id = ?",
		alias + ".form_version = ?",
	}
	args := []any{f.gameID, f.formID, f.version}
	if hasFrom {
		conds = append(conds, alias+".occurred_at >= ?")
		args = append(args, from)
	}
	conds = append(conds, alias+".occurred_at < ?")
	args = append(args, to)
	return conds, args
}

func feedbackContextFilters(f *feedbackFilter, alias string) ([]string, []any) {
	var conds []string
	var args []any
	if f.serverID != "" {
		conds = append(conds, alias+".server_id = ?")
		args = append(args, f.serverID)
	}
	if f.activity != "" {
		conds = append(conds, alias+".activity = ?")
		args = append(args, f.activity)
	}
	if f.release != "" {
		conds = append(conds, alias+".release = ?")
		args = append(args, f.release)
	}
	if f.platform != "" {
		conds = append(conds, alias+".platform = ?")
		args = append(args, f.platform)
	}
	return conds, args
}

func feedbackBucketSQL(q manifest.FeedbackQuestion, b feedback.Bucket) (string, []any) {
	if q.Type == manifest.TypeEnum {
		return "a.text = ?", []any{b.Text}
	}
	if b.Last {
		return "a.num >= ? AND a.num <= ?", []any{b.Lo, b.Hi}
	}
	return "a.num >= ? AND a.num < ?", []any{b.Lo, b.Hi}
}

func feedbackAnswerFilters(f *feedbackFilter, alias string) ([]string, []any) {
	var conds []string
	var args []any
	for _, key := range f.keys {
		idx := f.answers[key]
		var question manifest.FeedbackQuestion
		found := false
		for _, q := range f.form.Questions {
			if q.Key == key {
				question = q
				found = true
				break
			}
		}
		if !found {
			continue
		}
		buckets := feedback.Buckets(question)
		if idx < 0 || idx >= len(buckets) {
			continue
		}
		bucketCond, bucketArgs := feedbackBucketSQL(question, buckets[idx])
		conds = append(conds, "EXISTS (SELECT 1 FROM feedback_answers a WHERE a.response_id = "+alias+
			".id AND a.question_key = ? AND "+bucketCond+")")
		args = append(args, key)
		args = append(args, bucketArgs...)
	}
	return conds, args
}

func loadFeedbackRows(ctx context.Context, tx *sql.Tx, f *feedbackFilter, hasFrom bool, from, to int64, answerKeys []string) ([]feedback.Row, bool, error) {
	capN := FeedbackSummaryCap
	if capN < 0 {
		capN = 0
	}
	b := &feedbackSQLBuilder{}
	baseConds, baseArgs := feedbackBaseClause(f, "r", hasFrom, from, to)
	ctxConds, ctxArgs := feedbackContextFilters(f, "r")
	b.add(baseConds, baseArgs)
	b.add(ctxConds, ctxArgs)

	rows, err := tx.QueryContext(ctx, `
		SELECT r.id, r.occurred_at, r.activity, r.release, r.platform,
			r.has_comment, r.reviewed_at IS NOT NULL
		FROM feedback_responses r
		WHERE `+b.where()+`
		ORDER BY r.occurred_at DESC, r.id DESC
		LIMIT ?`, append(append([]any{}, b.args...), capN+1)...)
	if err != nil {
		return nil, false, err
	}
	var out []feedback.Row
	for rows.Next() {
		var row feedback.Row
		var hasComment, reviewed int
		if err := rows.Scan(&row.ID, &row.OccurredAt, &row.Activity, &row.Release, &row.Platform, &hasComment, &reviewed); err != nil {
			rows.Close()
			return nil, false, err
		}
		row.HasComment = hasComment != 0
		row.Reviewed = reviewed != 0
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, false, err
	}
	rows.Close()

	truncated := false
	if len(out) > capN {
		truncated = true
		out = out[:capN]
	}
	if len(out) == 0 || len(answerKeys) == 0 {
		return out, truncated, nil
	}
	byID := make(map[int64]int, len(out))
	for i := range out {
		byID[out[i].ID] = i
	}
	placeholders := make([]string, len(answerKeys))
	for i := range answerKeys {
		placeholders[i] = "?"
	}
	args := append([]any{}, b.args...)
	args = append(args, capN)
	for _, key := range answerKeys {
		args = append(args, key)
	}
	arows, err := tx.QueryContext(ctx, `
		SELECT a.response_id, a.question_key, a.num, a.text
		FROM feedback_answers a
		JOIN (
			SELECT r.id FROM feedback_responses r
			WHERE `+b.where()+`
			ORDER BY r.occurred_at DESC, r.id DESC
			LIMIT ?
		) sub ON sub.id = a.response_id
		WHERE a.question_key IN (`+strings.Join(placeholders, ", ")+`)`, args...)
	if err != nil {
		return nil, false, err
	}
	for arows.Next() {
		var responseID int64
		var key string
		var num sql.NullFloat64
		var text sql.NullString
		if err := arows.Scan(&responseID, &key, &num, &text); err != nil {
			arows.Close()
			return nil, false, err
		}
		idx, ok := byID[responseID]
		if !ok {
			continue
		}
		ans := store.FeedbackAnswer{Key: key}
		if num.Valid {
			v := num.Float64
			ans.Num = &v
		}
		if text.Valid {
			v := text.String
			ans.Text = &v
		}
		if out[idx].Answers == nil {
			out[idx].Answers = make(map[string]store.FeedbackAnswer)
		}
		out[idx].Answers[key] = ans
	}
	if err := arows.Err(); err != nil {
		arows.Close()
		return nil, false, err
	}
	arows.Close()
	return out, truncated, nil
}

func loadFeedbackPromptCounts(ctx context.Context, tx *sql.Tx, f *feedbackFilter, hasFrom bool, from, to int64) (int64, int64, error) {
	b := &feedbackSQLBuilder{}
	baseConds, baseArgs := feedbackBaseClause(f, "p", hasFrom, from, to)
	ctxConds, ctxArgs := feedbackContextFilters(f, "p")
	b.add(baseConds, baseArgs)
	b.add(ctxConds, ctxArgs)

	var prompts int64
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM feedback_prompts p WHERE `+b.where(), b.args...).Scan(&prompts); err != nil {
		return 0, 0, err
	}
	if prompts == 0 {
		return 0, 0, nil
	}
	var answered int64
	if err := tx.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM feedback_prompts p
		WHERE `+b.where()+`
		  AND EXISTS (
			SELECT 1 FROM feedback_responses r
			WHERE r.game_id = p.game_id AND r.prompt_id = p.prompt_id
			  AND r.form_id = p.form_id AND r.form_version = p.form_version
		  )`, b.args...).Scan(&answered); err != nil {
		return 0, 0, err
	}
	if answered > prompts {
		answered = prompts
	}
	return prompts, answered, nil
}

func loadFeedbackFacets(ctx context.Context, tx *sql.Tx, f *feedbackFilter) (map[string][]string, error) {
	b := &feedbackSQLBuilder{}
	baseConds, baseArgs := feedbackBaseClause(f, "r", f.hasFrom, f.from, f.to)
	b.add(baseConds, baseArgs)
	if f.serverID != "" {
		b.conds = append(b.conds, "r.server_id = ?")
		b.args = append(b.args, f.serverID)
	}
	ansConds, ansArgs := feedbackAnswerFilters(f, "r")
	b.add(ansConds, ansArgs)

	rows, err := tx.QueryContext(ctx, `
		SELECT DISTINCT r.activity, r.release, r.platform
		FROM feedback_responses r
		WHERE `+b.where(), b.args...)
	if err != nil {
		return nil, err
	}
	acts := map[string]struct{}{}
	rels := map[string]struct{}{}
	plats := map[string]struct{}{}
	for rows.Next() {
		var activity, release, platform string
		if err := rows.Scan(&activity, &release, &platform); err != nil {
			rows.Close()
			return nil, err
		}
		if activity != "" {
			acts[activity] = struct{}{}
		}
		if release != "" {
			rels[release] = struct{}{}
		}
		if platform != "" {
			plats[platform] = struct{}{}
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	sortedSet := func(set map[string]struct{}) []string {
		out := make([]string, 0, len(set))
		for v := range set {
			out = append(out, v)
		}
		sort.Strings(out)
		return out
	}
	return map[string][]string{
		"activity": sortedSet(acts),
		"release":  sortedSet(rels),
		"platform": sortedSet(plats),
	}, nil
}

func loadFeedbackReleases(ctx context.Context, tx *sql.Tx, f *feedbackFilter) ([]map[string]any, error) {
	var oldest sql.NullInt64
	if err := tx.QueryRowContext(ctx, `SELECT MIN(started_at) FROM runs WHERE game_id = ?`, f.gameID).Scan(&oldest); err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0)
	if !oldest.Valid {
		return out, nil
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT app_version, MIN(started_at)
		FROM runs
		WHERE game_id = ? AND app_version != ''
		GROUP BY app_version`, f.gameID)
	if err != nil {
		return nil, err
	}
	type releaseRow struct {
		release   string
		firstSeen int64
	}
	var list []releaseRow
	for rows.Next() {
		var r releaseRow
		if err := rows.Scan(&r.release, &r.firstSeen); err != nil {
			rows.Close()
			return nil, err
		}
		if r.firstSeen-oldest.Int64 < feedbackDayMS {
			continue
		}
		if !f.spec.All && (r.firstSeen < f.from || r.firstSeen >= f.to) {
			continue
		}
		if r.firstSeen >= f.to {
			continue
		}
		list = append(list, r)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	sort.Slice(list, func(i, j int) bool {
		if list[i].firstSeen != list[j].firstSeen {
			return list[i].firstSeen > list[j].firstSeen
		}
		return list[i].release < list[j].release
	})
	for _, r := range list {
		out = append(out, map[string]any{"release": r.release, "first_seen": r.firstSeen})
	}
	return out, nil
}

func feedbackActivityLabel(s *Server, m *manifest.Manifest, activityID string) string {
	if activity, ok := s.manifestHashForActivity(m, activityID); ok && activity.Label != "" {
		return activity.Label
	}
	return activityID
}

func (s *Server) handleFeedbackSummary(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r)
	gameID := r.PathValue("g")
	m, ok := s.authorizeModule(w, r, p, gameID, "feedback", "feedback.summary")
	if !ok {
		return
	}
	f, ok := s.parseFeedbackFilters(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	tx, err := s.st.ReadDB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		s.logger.Error("begin feedback summary tx", "err", err, "game_id", gameID)
		writeError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	defer tx.Rollback()

	nonStringKeys := make([]string, 0)
	for _, q := range f.form.Questions {
		if q.Type != manifest.TypeString {
			nonStringKeys = append(nonStringKeys, q.Key)
		}
	}
	current, truncated, err := loadFeedbackRows(ctx, tx, f, f.hasFrom, f.from, f.to, nonStringKeys)
	if err != nil {
		s.logger.Error("feedback summary rows", "err", err, "game_id", gameID, "form", f.formID, "version", f.version)
		writeError(w, http.StatusInternalServerError, "internal_error")
		return
	}

	hasPrevious := !f.spec.All
	var previous []feedback.Row
	truncatedPrevious := false
	if hasPrevious {
		duration := f.to - f.from
		prevFrom := f.from - duration
		prevTo := f.from
		prevKeys := make([]string, 0)
		if f.form.Headline != "" {
			prevKeys = append(prevKeys, f.form.Headline)
		}
		for _, key := range f.keys {
			if key != f.form.Headline {
				prevKeys = append(prevKeys, key)
			}
		}
		previous, truncatedPrevious, err = loadFeedbackRows(ctx, tx, f, true, prevFrom, prevTo, prevKeys)
		if err != nil {
			s.logger.Error("feedback summary previous rows", "err", err, "game_id", gameID, "form", f.formID, "version", f.version)
			writeError(w, http.StatusInternalServerError, "internal_error")
			return
		}
	}

	spec := feedback.TrendSpec{
		To:          f.to,
		StepDays:    feedback.StepDays(f.spec.Days),
		HasPrevious: hasPrevious,
	}
	if !f.spec.All {
		spec.From = f.from
	}
	summary := feedback.Summarize(f.form, current, previous, f.answers, spec)
	if truncated || truncatedPrevious {
		if summary.KPIs.Headline != nil {
			summary.KPIs.Headline.Delta = nil
		}
	}
	if summary.Breakdown != nil {
		for i := range summary.Breakdown.Activity {
			row := &summary.Breakdown.Activity[i]
			row.Label = feedbackActivityLabel(s, m, row.Key)
		}
		for i := range summary.Breakdown.Release {
			summary.Breakdown.Release[i].Label = summary.Breakdown.Release[i].Key
		}
		for i := range summary.Breakdown.Platform {
			summary.Breakdown.Platform[i].Label = summary.Breakdown.Platform[i].Key
		}
	}

	prompts, promptsAnswered, err := loadFeedbackPromptCounts(ctx, tx, f, f.hasFrom, f.from, f.to)
	if err != nil {
		s.logger.Error("feedback summary prompts", "err", err, "game_id", gameID, "form", f.formID, "version", f.version)
		writeError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	facets, err := loadFeedbackFacets(ctx, tx, f)
	if err != nil {
		s.logger.Error("feedback summary facets", "err", err, "game_id", gameID, "form", f.formID, "version", f.version)
		writeError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	releases, err := loadFeedbackReleases(ctx, tx, f)
	if err != nil {
		s.logger.Error("feedback summary releases", "err", err, "game_id", gameID, "form", f.formID, "version", f.version)
		writeError(w, http.StatusInternalServerError, "internal_error")
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"game_id":            gameID,
		"source":             "raw",
		"form":               f.formID,
		"version":            f.version,
		"range":              f.spec.Raw,
		"truncated":          truncated,
		"truncated_previous": truncatedPrevious,
		"kpis": map[string]any{
			"responses":            summary.KPIs.Responses,
			"responses_unfiltered": summary.KPIs.ResponsesUnfiltered,
			"prompts":              prompts,
			"prompts_answered":     promptsAnswered,
			"headline":             summary.KPIs.Headline,
			"comments":             summary.KPIs.Comments,
			"to_review":            summary.KPIs.ToReview,
		},
		"trend":     summary.Trend,
		"breakdown": summary.Breakdown,
		"questions": summary.Questions,
		"facets":    facets,
		"releases":  releases,
	})
}

type feedbackResponseListRow struct {
	ID          int64
	OccurredAt  int64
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
}

type feedbackCursor struct {
	occurredAt int64
	id         int64
}

func encodeFeedbackCursor(occurredAt, id int64) string {
	raw := strconv.FormatInt(occurredAt, 10) + ":" + strconv.FormatInt(id, 10)
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

func decodeFeedbackCursor(raw string) (feedbackCursor, bool) {
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return feedbackCursor{}, false
	}
	parts := strings.Split(string(b), ":")
	if len(parts) != 2 {
		return feedbackCursor{}, false
	}
	occurredAt, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil {
		return feedbackCursor{}, false
	}
	id, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || id <= 0 {
		return feedbackCursor{}, false
	}
	return feedbackCursor{occurredAt: occurredAt, id: id}, true
}

func escapeFeedbackLike(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch r {
		case '\\', '%', '_':
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

func feedbackFlag(q map[string][]string, key string) bool {
	v := strings.TrimSpace(firstQueryValue(q, key))
	return v == "1" || strings.EqualFold(v, "true") || strings.EqualFold(v, "yes")
}

func firstQueryValue(q map[string][]string, key string) string {
	if vals := q[key]; len(vals) > 0 {
		return vals[0]
	}
	return ""
}

func (s *Server) handleFeedbackResponses(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r)
	gameID := r.PathValue("g")
	if _, ok := s.authorizeModule(w, r, p, gameID, "feedback", "feedback.responses"); !ok {
		return
	}
	f, ok := s.parseFeedbackFilters(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	comments := feedbackFlag(q, "comments")
	toReview := feedbackFlag(q, "to_review")
	limit := 20
	if raw := strings.TrimSpace(q.Get("limit")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			writeError(w, http.StatusBadRequest, "invalid_limit")
			return
		}
		if n > 100 {
			n = 100
		}
		limit = n
	}
	var cursor *feedbackCursor
	if raw := strings.TrimSpace(q.Get("cursor")); raw != "" {
		c, ok := decodeFeedbackCursor(raw)
		if !ok {
			writeError(w, http.StatusBadRequest, "invalid_filter")
			return
		}
		cursor = &c
	}
	search := strings.TrimSpace(q.Get("q"))
	if utf8.RuneCountInString(search) > 100 {
		writeError(w, http.StatusBadRequest, "invalid_filter")
		return
	}

	b := &feedbackSQLBuilder{}
	baseConds, baseArgs := feedbackBaseClause(f, "r", f.hasFrom, f.from, f.to)
	ctxConds, ctxArgs := feedbackContextFilters(f, "r")
	ansConds, ansArgs := feedbackAnswerFilters(f, "r")
	b.add(baseConds, baseArgs)
	b.add(ctxConds, ctxArgs)
	b.add(ansConds, ansArgs)
	if comments {
		b.conds = append(b.conds, "r.has_comment = 1")
	}
	if toReview {
		b.conds = append(b.conds, "r.has_comment = 1", "r.reviewed_at IS NULL")
	}
	if search != "" {
		var stringKeys []string
		for _, question := range f.form.Questions {
			if question.Type == manifest.TypeString {
				stringKeys = append(stringKeys, question.Key)
			}
		}
		if len(stringKeys) == 0 {
			b.conds = append(b.conds, "0")
		} else {
			placeholders := make([]string, len(stringKeys))
			for i := range stringKeys {
				placeholders[i] = "?"
			}
			pattern := "%" + escapeFeedbackLike(search) + "%"
			b.conds = append(b.conds, "EXISTS (SELECT 1 FROM feedback_answers qa WHERE qa.response_id = r.id AND qa.question_key IN ("+
				strings.Join(placeholders, ", ")+") AND qa.text LIKE ? ESCAPE '\\')")
			for _, key := range stringKeys {
				b.args = append(b.args, key)
			}
			b.args = append(b.args, pattern)
		}
	}

	ctx := r.Context()
	tx, err := s.st.ReadDB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		s.logger.Error("begin feedback responses tx", "err", err, "game_id", gameID)
		writeError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	defer tx.Rollback()

	var total int64
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM feedback_responses r WHERE `+b.where(), b.args...).Scan(&total); err != nil {
		s.logger.Error("count feedback responses", "err", err, "game_id", gameID, "form", f.formID, "version", f.version)
		writeError(w, http.StatusInternalServerError, "internal_error")
		return
	}

	rowConds := append([]string{}, b.conds...)
	rowArgs := append([]any{}, b.args...)
	if cursor != nil {
		rowConds = append(rowConds, "(r.occurred_at < ? OR (r.occurred_at = ? AND r.id < ?))")
		rowArgs = append(rowArgs, cursor.occurredAt, cursor.occurredAt, cursor.id)
	}
	rowArgs = append(rowArgs, limit+1)
	rows, err := tx.QueryContext(ctx, `
		SELECT r.id, r.occurred_at, r.form_id, r.form_version, r.source, r.has_comment,
			r.reviewed_at, r.reviewed_by, r.activity, r.release, r.platform,
			r.room_id, r.match_id, r.round, r.player_ref
		FROM feedback_responses r
		WHERE `+strings.Join(rowConds, " AND ")+`
		ORDER BY r.occurred_at DESC, r.id DESC
		LIMIT ?`, rowArgs...)
	if err != nil {
		s.logger.Error("list feedback responses", "err", err, "game_id", gameID, "form", f.formID, "version", f.version)
		writeError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	var list []feedbackResponseListRow
	for rows.Next() {
		var row feedbackResponseListRow
		var hasComment int
		if err := rows.Scan(&row.ID, &row.OccurredAt, &row.FormID, &row.FormVersion, &row.Source,
			&hasComment, &row.ReviewedAt, &row.ReviewedBy, &row.Activity, &row.Release, &row.Platform,
			&row.RoomID, &row.MatchID, &row.Round, &row.PlayerRef); err != nil {
			rows.Close()
			s.logger.Error("scan feedback response", "err", err, "game_id", gameID)
			writeError(w, http.StatusInternalServerError, "internal_error")
			return
		}
		row.HasComment = hasComment != 0
		list = append(list, row)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		s.logger.Error("iterate feedback responses", "err", err, "game_id", gameID)
		writeError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	rows.Close()

	var nextCursor any
	if len(list) > limit {
		list = list[:limit]
		last := list[len(list)-1]
		nextCursor = encodeFeedbackCursor(last.OccurredAt, last.ID)
	}

	answersByID := make(map[int64]map[string]any, len(list))
	if len(list) > 0 {
		placeholders := make([]string, len(list))
		args := make([]any, len(list))
		idxByID := make(map[int64]int, len(list))
		for i, row := range list {
			placeholders[i] = "?"
			args[i] = row.ID
			idxByID[row.ID] = i
			answersByID[row.ID] = map[string]any{}
		}
		types := make(map[string]string, len(f.form.Questions))
		for _, question := range f.form.Questions {
			types[question.Key] = question.Type
		}
		arows, err := tx.QueryContext(ctx, `
			SELECT a.response_id, a.question_key, a.num, a.text
			FROM feedback_answers a
			WHERE a.response_id IN (`+strings.Join(placeholders, ", ")+`)
			ORDER BY a.response_id, a.question_key`, args...)
		if err != nil {
			s.logger.Error("list feedback answers", "err", err, "game_id", gameID)
			writeError(w, http.StatusInternalServerError, "internal_error")
			return
		}
		for arows.Next() {
			var responseID int64
			var key string
			var num sql.NullFloat64
			var text sql.NullString
			if err := arows.Scan(&responseID, &key, &num, &text); err != nil {
				arows.Close()
				s.logger.Error("scan feedback answer", "err", err, "game_id", gameID)
				writeError(w, http.StatusInternalServerError, "internal_error")
				return
			}
			if _, ok := idxByID[responseID]; !ok {
				continue
			}
			answersByID[responseID][key] = feedbackAnswerValue(types[key], feedbackAnswerDetailRow{
				Key: key, Num: num, Text: text,
			})
		}
		if err := arows.Err(); err != nil {
			arows.Close()
			s.logger.Error("iterate feedback answers", "err", err, "game_id", gameID)
			writeError(w, http.StatusInternalServerError, "internal_error")
			return
		}
		arows.Close()
	}

	views := make([]map[string]any, 0, len(list))
	for _, row := range list {
		detail := feedbackResponseDetailRow{
			ID:          row.ID,
			FormID:      row.FormID,
			FormVersion: row.FormVersion,
			Source:      row.Source,
			HasComment:  row.HasComment,
			ReviewedAt:  row.ReviewedAt,
			ReviewedBy:  row.ReviewedBy,
			Activity:    row.Activity,
			Release:     row.Release,
			Platform:    row.Platform,
			RoomID:      row.RoomID,
			MatchID:     row.MatchID,
			Round:       row.Round,
			PlayerRef:   row.PlayerRef,
			OccurredAt:  row.OccurredAt,
		}
		views = append(views, feedbackResponseView(detail, answersByID[row.ID], f.form.Anonymous))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"responses":   views,
		"next_cursor": nextCursor,
		"total":       total,
	})
}
