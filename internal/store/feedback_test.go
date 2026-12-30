package store

import (
	"context"
	"errors"
	"strings"
	"testing"
)

const (
	fbGameA = "game-a"
	fbGameB = "game-b"
)

func f32(v float64) *float64 { return &v }
func fstr(v string) *string  { return &v }

func fbResponse(gameID, serverID, recordID, promptID string, at int64) FeedbackResponse {
	return FeedbackResponse{
		FeedbackContext: FeedbackContext{
			GameID:      gameID,
			ServerID:    serverID,
			RecordID:    recordID,
			FormID:      "post_match",
			FormVersion: 1,
			Source:      "client",
			InstallID:   "install-1",
			PlayerRef:   "player-1",
			OccurredAt:  at,
			ReceivedAt:  at,
			PromptID:    promptID,
		},
	}
}

func fbPrompt(gameID, serverID, recordID, promptID string, at int64) FeedbackPrompt {
	return FeedbackPrompt{FeedbackContext: FeedbackContext{
		GameID:      gameID,
		ServerID:    serverID,
		RecordID:    recordID,
		FormID:      "post_match",
		FormVersion: 1,
		Source:      "client",
		InstallID:   "install-1",
		OccurredAt:  at,
		ReceivedAt:  at,
		PromptID:    promptID,
	}}
}

func validAudit(gameID, action string) AuditEntry {
	return AuditEntry{
		At: 1000, Actor: "mod", Role: "moderator", Action: action,
		GameID: gameID, Target: "1", Params: "{}", Result: "ok",
	}
}

func countRows(t *testing.T, s *Store, query string, args ...any) int {
	t.Helper()
	var n int
	if err := s.reader.QueryRowContext(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatalf("count query %q: %v", query, err)
	}
	return n
}

func TestFeedbackFormsRegisterGetListAndConflict(t *testing.T) {
	s, _ := openTest(t)
	ctx := context.Background()

	forms := []FeedbackFormRow{
		{FormID: "post_match", Version: 2, Hash: "h2", Definition: `{"v":2}`, FirstSeenAt: 20},
		{FormID: "post_match", Version: 1, Hash: "h1", Definition: `{"v":1}`, FirstSeenAt: 10},
		{FormID: "other", Version: 1, Hash: "oh1", Definition: `{}`, FirstSeenAt: 30},
	}
	if err := s.RegisterFeedbackForms(ctx, fbGameA, forms); err != nil {
		t.Fatalf("RegisterFeedbackForms: %v", err)
	}
	// Re-registering identical definitions is a no-op.
	if err := s.RegisterFeedbackForms(ctx, fbGameA, forms); err != nil {
		t.Fatalf("RegisterFeedbackForms same: %v", err)
	}

	got, err := s.GetFeedbackForm(ctx, fbGameA, "post_match", 1)
	if err != nil {
		t.Fatalf("GetFeedbackForm: %v", err)
	}
	if got.FormID != "post_match" || got.Version != 1 || got.Hash != "h1" ||
		got.Definition != `{"v":1}` || got.FirstSeenAt != 10 {
		t.Fatalf("GetFeedbackForm = %+v", got)
	}
	if _, err := s.GetFeedbackForm(ctx, fbGameA, "post_match", 9); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetFeedbackForm missing err = %v, want ErrNotFound", err)
	}
	if _, err := s.GetFeedbackForm(ctx, fbGameB, "post_match", 1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetFeedbackForm other game err = %v, want ErrNotFound", err)
	}

	list, err := s.ListFeedbackForms(ctx, fbGameA)
	if err != nil {
		t.Fatalf("ListFeedbackForms: %v", err)
	}
	if len(list) != 3 {
		t.Fatalf("ListFeedbackForms len = %d, want 3", len(list))
	}
	// Ordered by form_id, version.
	wantIDs := []string{"other", "post_match", "post_match"}
	wantVers := []int{1, 1, 2}
	for i := range list {
		if list[i].FormID != wantIDs[i] || list[i].Version != wantVers[i] {
			t.Fatalf("list[%d] = %s v%d, want %s v%d", i, list[i].FormID, list[i].Version, wantIDs[i], wantVers[i])
		}
	}
	if other, err := s.ListFeedbackForms(ctx, fbGameB); err != nil || len(other) != 0 {
		t.Fatalf("ListFeedbackForms other game = %v, %v; want empty", other, err)
	}

	// A conflict rolls back every form in the batch.
	err = s.RegisterFeedbackForms(ctx, fbGameA, []FeedbackFormRow{
		{FormID: "rollback_form", Version: 1, Hash: "rb", Definition: `{}`, FirstSeenAt: 40},
		{FormID: "post_match", Version: 1, Hash: "changed", Definition: `{"v":"changed"}`, FirstSeenAt: 40},
	})
	if !errors.Is(err, ErrFeedbackFormConflict) {
		t.Fatalf("conflict err = %v, want ErrFeedbackFormConflict", err)
	}
	if !strings.Contains(err.Error(), "post_match") || !strings.Contains(err.Error(), "1") {
		t.Fatalf("conflict err = %q, want form id and version", err)
	}
	if _, err := s.GetFeedbackForm(ctx, fbGameA, "rollback_form", 1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("rollback_form present after conflict: %v", err)
	}
	still, err := s.GetFeedbackForm(ctx, fbGameA, "post_match", 1)
	if err != nil || still.Hash != "h1" {
		t.Fatalf("existing form changed after conflict: %+v, %v", still, err)
	}

	// A new version of the same id is accepted.
	if err := s.RegisterFeedbackForms(ctx, fbGameA, []FeedbackFormRow{
		{FormID: "post_match", Version: 3, Hash: "h3", Definition: `{"v":3}`, FirstSeenAt: 50},
	}); err != nil {
		t.Fatalf("RegisterFeedbackForms new version: %v", err)
	}
}

func TestFeedbackInsertDuplicateAndSkipTombstoned(t *testing.T) {
	s, _ := openTest(t)
	ctx := context.Background()

	r := fbResponse(fbGameA, "srv", "rec-1", "prompt-1", 100)
	r.HasComment = true
	r.Answers = []FeedbackAnswer{
		{Key: "fun", Num: f32(4)},
		{Key: "again", Num: f32(1)},
		{Key: "comment", Text: fstr("hello")},
	}
	n, err := s.InsertFeedbackResponses(ctx, []FeedbackResponse{r})
	if err != nil || n != 1 {
		t.Fatalf("InsertFeedbackResponses = %d, %v; want 1", n, err)
	}
	// Duplicate with different answers must not be added.
	r2 := r
	r2.Answers = []FeedbackAnswer{{Key: "fun", Num: f32(1)}}
	n, err = s.InsertFeedbackResponses(ctx, []FeedbackResponse{r2})
	if err != nil || n != 0 {
		t.Fatalf("duplicate InsertFeedbackResponses = %d, %v; want 0", n, err)
	}
	if got := countRows(t, s, `SELECT count(*) FROM feedback_responses`); got != 1 {
		t.Fatalf("responses = %d, want 1", got)
	}
	if got := countRows(t, s, `SELECT count(*) FROM feedback_answers`); got != 3 {
		t.Fatalf("answers = %d, want 3", got)
	}
	var text string
	if err := s.reader.QueryRowContext(ctx,
		`SELECT text FROM feedback_answers WHERE question_key = 'comment'`).Scan(&text); err != nil || text != "hello" {
		t.Fatalf("stored comment text = %q, %v", text, err)
	}

	p := fbPrompt(fbGameA, "srv", "prompt-rec-1", "prompt-1", 100)
	n, err = s.InsertFeedbackPrompts(ctx, []FeedbackPrompt{p})
	if err != nil || n != 1 {
		t.Fatalf("InsertFeedbackPrompts = %d, %v; want 1", n, err)
	}
	n, err = s.InsertFeedbackPrompts(ctx, []FeedbackPrompt{p})
	if err != nil || n != 0 {
		t.Fatalf("duplicate InsertFeedbackPrompts = %d, %v; want 0", n, err)
	}
	if got := countRows(t, s, `SELECT count(*) FROM feedback_prompts`); got != 1 {
		t.Fatalf("prompts = %d, want 1", got)
	}
}

func TestFeedbackDeleteResponseAndPrompt(t *testing.T) {
	s, _ := openTest(t)
	ctx := context.Background()

	r := fbResponse(fbGameA, "srv", "rec-1", "shared-prompt", 100)
	r.Answers = []FeedbackAnswer{{Key: "comment", Text: fstr("secret")}}
	if n, err := s.InsertFeedbackResponses(ctx, []FeedbackResponse{r}); err != nil || n != 1 {
		t.Fatalf("InsertFeedbackResponses = %d, %v", n, err)
	}
	p := fbPrompt(fbGameA, "srv", "prompt-rec-1", "shared-prompt", 100)
	otherPrompt := fbPrompt(fbGameA, "srv", "prompt-rec-2", "other-prompt", 100)
	if n, err := s.InsertFeedbackPrompts(ctx, []FeedbackPrompt{p, otherPrompt}); err != nil || n != 2 {
		t.Fatalf("InsertFeedbackPrompts = %d, %v", n, err)
	}
	// Same prompt_id and record_id in another game must be untouched.
	br := fbResponse(fbGameB, "srv", "rec-1", "shared-prompt", 100)
	if _, err := s.InsertFeedbackResponses(ctx, []FeedbackResponse{br}); err != nil {
		t.Fatalf("InsertFeedbackResponses game B: %v", err)
	}
	bp := fbPrompt(fbGameB, "srv", "prompt-rec-1", "shared-prompt", 100)
	if _, err := s.InsertFeedbackPrompts(ctx, []FeedbackPrompt{bp}); err != nil {
		t.Fatalf("InsertFeedbackPrompts game B: %v", err)
	}

	// Another game's id gives ErrNotFound and writes no audit row.
	if err := s.DeleteFeedbackResponse(ctx, fbGameB, 1, 500, validAudit(fbGameB, "feedback.delete")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("DeleteFeedbackResponse wrong game err = %v, want ErrNotFound", err)
	}
	if got := countRows(t, s, `SELECT count(*) FROM audit_log`); got != 0 {
		t.Fatalf("audit rows after not found = %d, want 0", got)
	}

	if err := s.DeleteFeedbackResponse(ctx, fbGameA, 1, 500, validAudit(fbGameA, "feedback.delete")); err != nil {
		t.Fatalf("DeleteFeedbackResponse: %v", err)
	}
	if got := countRows(t, s, `SELECT count(*) FROM feedback_responses WHERE game_id = ?`, fbGameA); got != 0 {
		t.Fatalf("game A responses = %d, want 0", got)
	}
	if got := countRows(t, s, `SELECT count(*) FROM feedback_answers`); got != 0 {
		t.Fatalf("answers after delete = %d, want 0", got)
	}
	if got := countRows(t, s, `SELECT count(*) FROM feedback_prompts WHERE game_id = ?`, fbGameA); got != 1 {
		t.Fatalf("game A prompts = %d, want 1 (only other prompt)", got)
	}
	if got := countRows(t, s, `SELECT count(*) FROM feedback_prompts WHERE game_id = ? AND prompt_id = 'shared-prompt'`, fbGameA); got != 0 {
		t.Fatalf("deleted prompt remains = %d", got)
	}
	// Other game untouched.
	if got := countRows(t, s, `SELECT count(*) FROM feedback_responses WHERE game_id = ?`, fbGameB); got != 1 {
		t.Fatalf("game B responses = %d, want 1", got)
	}
	if got := countRows(t, s, `SELECT count(*) FROM feedback_prompts WHERE game_id = ?`, fbGameB); got != 1 {
		t.Fatalf("game B prompts = %d, want 1", got)
	}
	if got := countRows(t, s, `SELECT count(*) FROM audit_log WHERE action = 'feedback.delete'`); got != 1 {
		t.Fatalf("audit rows = %d, want 1", got)
	}

	// Tombstones exist for both the response and its prompt.
	if got := countRows(t, s, `SELECT count(*) FROM feedback_deleted WHERE game_id = ?`, fbGameA); got != 2 {
		t.Fatalf("game A tombstones = %d, want 2", got)
	}
	// Retries cannot restore the response or prompt.
	if n, err := s.InsertFeedbackResponses(ctx, []FeedbackResponse{r}); err != nil || n != 0 {
		t.Fatalf("retry response = %d, %v; want 0", n, err)
	}
	if n, err := s.InsertFeedbackPrompts(ctx, []FeedbackPrompt{p}); err != nil || n != 0 {
		t.Fatalf("retry prompt = %d, %v; want 0", n, err)
	}
	if got := countRows(t, s, `SELECT count(*) FROM feedback_responses WHERE game_id = ?`, fbGameA); got != 0 {
		t.Fatalf("response restored after retry: %d", got)
	}
	if got := countRows(t, s, `SELECT count(*) FROM feedback_prompts WHERE game_id = ? AND prompt_id = 'shared-prompt'`, fbGameA); got != 0 {
		t.Fatalf("prompt restored after retry: %d", got)
	}
	// The other game's records are still accepted / present (same record ids).
	if n, err := s.InsertFeedbackResponses(ctx, []FeedbackResponse{br}); err != nil || n != 0 {
		t.Fatalf("game B duplicate response = %d, %v; want 0", n, err)
	}

	// Response ids are never reused after a delete.
	rNew := fbResponse(fbGameA, "srv", "rec-2", "", 200)
	if _, err := s.InsertFeedbackResponses(ctx, []FeedbackResponse{rNew}); err != nil {
		t.Fatalf("InsertFeedbackResponses after delete: %v", err)
	}
	var newID int64
	if err := s.reader.QueryRowContext(ctx,
		`SELECT id FROM feedback_responses WHERE game_id = ? AND record_id = 'rec-2'`, fbGameA).Scan(&newID); err != nil {
		t.Fatalf("select new response id: %v", err)
	}
	if newID <= 1 {
		t.Fatalf("new response id = %d, want > 1", newID)
	}
}

func TestFeedbackDeleteAuditFailureRollsBack(t *testing.T) {
	s, _ := openTest(t)
	ctx := context.Background()

	r := fbResponse(fbGameA, "srv", "rec-1", "prompt-1", 100)
	r.Answers = []FeedbackAnswer{{Key: "comment", Text: fstr("keep")}}
	if _, err := s.InsertFeedbackResponses(ctx, []FeedbackResponse{r}); err != nil {
		t.Fatalf("InsertFeedbackResponses: %v", err)
	}
	if _, err := s.InsertFeedbackPrompts(ctx, []FeedbackPrompt{fbPrompt(fbGameA, "srv", "prompt-rec", "prompt-1", 100)}); err != nil {
		t.Fatalf("InsertFeedbackPrompts: %v", err)
	}

	bad := AuditEntry{At: 1000, Actor: "", Role: "moderator", Action: "feedback.delete"}
	if err := s.DeleteFeedbackResponse(ctx, fbGameA, 1, 500, bad); err == nil {
		t.Fatal("DeleteFeedbackResponse with invalid audit succeeded")
	}
	if got := countRows(t, s, `SELECT count(*) FROM feedback_responses WHERE game_id = ?`, fbGameA); got != 1 {
		t.Fatalf("responses after failed delete = %d, want 1", got)
	}
	if got := countRows(t, s, `SELECT count(*) FROM feedback_answers`); got != 1 {
		t.Fatalf("answers after failed delete = %d, want 1", got)
	}
	if got := countRows(t, s, `SELECT count(*) FROM feedback_prompts WHERE game_id = ?`, fbGameA); got != 1 {
		t.Fatalf("prompts after failed delete = %d, want 1", got)
	}
	if got := countRows(t, s, `SELECT count(*) FROM feedback_deleted`); got != 0 {
		t.Fatalf("tombstones after failed delete = %d, want 0", got)
	}
}

func TestFeedbackReviewAndCount(t *testing.T) {
	s, _ := openTest(t)
	ctx := context.Background()

	r1 := fbResponse(fbGameA, "srv", "rec-1", "", 100)
	r1.HasComment = true
	r2 := fbResponse(fbGameA, "srv", "rec-2", "", 100)
	r2.HasComment = true
	r3 := fbResponse(fbGameA, "srv", "rec-3", "", 100)
	if _, err := s.InsertFeedbackResponses(ctx, []FeedbackResponse{r1, r2, r3}); err != nil {
		t.Fatalf("InsertFeedbackResponses: %v", err)
	}

	n, err := s.CountFeedbackToReview(ctx, fbGameA)
	if err != nil || n != 2 {
		t.Fatalf("CountFeedbackToReview = %d, %v; want 2", n, err)
	}
	if n, err := s.CountFeedbackToReview(ctx, fbGameB); err != nil || n != 0 {
		t.Fatalf("CountFeedbackToReview other game = %d, %v; want 0", n, err)
	}

	// Audit failure rolls back the review update.
	bad := AuditEntry{At: 1000, Actor: "", Role: "moderator", Action: "feedback.review"}
	if err := s.SetFeedbackReviewed(ctx, fbGameA, 1, true, "mod", 500, bad); err == nil {
		t.Fatal("SetFeedbackReviewed with invalid audit succeeded")
	}
	if n, err := s.CountFeedbackToReview(ctx, fbGameA); err != nil || n != 2 {
		t.Fatalf("CountFeedbackToReview after failed review = %d, %v; want 2", n, err)
	}

	if err := s.SetFeedbackReviewed(ctx, fbGameA, 1, true, "mod", 500, validAudit(fbGameA, "feedback.review")); err != nil {
		t.Fatalf("SetFeedbackReviewed true: %v", err)
	}
	n, err = s.CountFeedbackToReview(ctx, fbGameA)
	if err != nil || n != 1 {
		t.Fatalf("CountFeedbackToReview after review = %d, %v; want 1", n, err)
	}
	var reviewedAt *int64
	var reviewedBy string
	if err := s.reader.QueryRowContext(ctx,
		`SELECT reviewed_at, reviewed_by FROM feedback_responses WHERE game_id = ? AND id = 1`, fbGameA).
		Scan(&reviewedAt, &reviewedBy); err != nil {
		t.Fatalf("select reviewed: %v", err)
	}
	if reviewedAt == nil || *reviewedAt != 500 || reviewedBy != "mod" {
		t.Fatalf("reviewed_at=%v reviewed_by=%q, want 500 mod", reviewedAt, reviewedBy)
	}
	if got := countRows(t, s, `SELECT count(*) FROM audit_log WHERE action = 'feedback.review'`); got != 1 {
		t.Fatalf("audit feedback.review rows = %d, want 1", got)
	}

	// Un-review clears both columns.
	if err := s.SetFeedbackReviewed(ctx, fbGameA, 1, false, "mod2", 600, validAudit(fbGameA, "feedback.review")); err != nil {
		t.Fatalf("SetFeedbackReviewed false: %v", err)
	}
	reviewedAt = nil
	reviewedBy = "x"
	if err := s.reader.QueryRowContext(ctx,
		`SELECT reviewed_at, reviewed_by FROM feedback_responses WHERE game_id = ? AND id = 1`, fbGameA).
		Scan(&reviewedAt, &reviewedBy); err != nil {
		t.Fatalf("select unreviewed: %v", err)
	}
	if reviewedAt != nil || reviewedBy != "" {
		t.Fatalf("after un-review reviewed_at=%v reviewed_by=%q, want nil empty", reviewedAt, reviewedBy)
	}
	if n, err := s.CountFeedbackToReview(ctx, fbGameA); err != nil || n != 2 {
		t.Fatalf("CountFeedbackToReview after un-review = %d, %v; want 2", n, err)
	}

	// Another game's id gives ErrNotFound.
	if err := s.SetFeedbackReviewed(ctx, fbGameB, 1, true, "mod", 700, validAudit(fbGameB, "feedback.review")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("SetFeedbackReviewed wrong game err = %v, want ErrNotFound", err)
	}
}

func TestFeedbackRoundActivityAndPlayerKnown(t *testing.T) {
	s, _ := openTest(t)
	ctx := context.Background()

	insertRound := func(gameID, serverID, matchID string, round int, activity string) {
		t.Helper()
		if _, err := s.writer.ExecContext(ctx, `
			INSERT INTO rounds (game_id, server_id, match_id, round, activity, started_at)
			VALUES (?, ?, ?, ?, ?, 100)`,
			gameID, serverID, matchID, round, activity); err != nil {
			t.Fatalf("insert round: %v", err)
		}
	}
	insertRound(fbGameA, "srv1", "m1", 1, "haul")
	insertRound(fbGameA, "srv1", "m1", 2, "race")

	got, err := s.FeedbackRoundActivity(ctx, fbGameA, "srv1", "m1", 1)
	if err != nil || got != "haul" {
		t.Fatalf("exact round activity = %q, %v; want haul", got, err)
	}
	if got, err := s.FeedbackRoundActivity(ctx, fbGameA, "srv1", "m1", 9); err != nil || got != "" {
		t.Fatalf("missing round activity = %q, %v; want empty", got, err)
	}
	if got, err := s.FeedbackRoundActivity(ctx, fbGameA, "other", "m1", 1); err != nil || got != "" {
		t.Fatalf("missing server activity = %q, %v; want empty", got, err)
	}

	// Client server: unique activity across servers is used.
	insertRound(fbGameA, "srv2", "m1", 1, "haul")
	got, err = s.FeedbackRoundActivity(ctx, fbGameA, "client", "m1", 1)
	if err != nil || got != "haul" {
		t.Fatalf("client unique activity = %q, %v; want haul", got, err)
	}
	// Multiple distinct activities across servers gives empty.
	insertRound(fbGameA, "srv2", "m2", 1, "haul")
	insertRound(fbGameA, "srv1", "m2", 1, "race")
	if got, err := s.FeedbackRoundActivity(ctx, fbGameA, "client", "m2", 1); err != nil || got != "" {
		t.Fatalf("client ambiguous activity = %q, %v; want empty", got, err)
	}
	if got, err := s.FeedbackRoundActivity(ctx, fbGameA, "client", "missing", 1); err != nil || got != "" {
		t.Fatalf("client missing activity = %q, %v; want empty", got, err)
	}

	if _, err := s.writer.ExecContext(ctx, `
		INSERT INTO players (game_id, server_id, player_ref, first_seen, last_seen)
		VALUES (?, 'srv1', 'p1', 1, 2)`, fbGameA); err != nil {
		t.Fatalf("insert player: %v", err)
	}
	if known, err := s.FeedbackPlayerKnown(ctx, fbGameA, "p1"); err != nil || !known {
		t.Fatalf("FeedbackPlayerKnown p1 = %v, %v; want true", known, err)
	}
	if known, err := s.FeedbackPlayerKnown(ctx, fbGameA, "p2"); err != nil || known {
		t.Fatalf("FeedbackPlayerKnown p2 = %v, %v; want false", known, err)
	}
	if known, err := s.FeedbackPlayerKnown(ctx, fbGameB, "p1"); err != nil || known {
		t.Fatalf("FeedbackPlayerKnown other game = %v, %v; want false", known, err)
	}
}

func TestFeedbackPurge(t *testing.T) {
	s, _ := openTest(t)
	ctx := context.Background()

	oldResp := fbResponse(fbGameA, "srv", "old-resp", "", 100)
	oldResp.Answers = []FeedbackAnswer{{Key: "comment", Text: fstr("old")}}
	newResp := fbResponse(fbGameA, "srv", "new-resp", "", 9000)
	if _, err := s.InsertFeedbackResponses(ctx, []FeedbackResponse{oldResp, newResp}); err != nil {
		t.Fatalf("InsertFeedbackResponses: %v", err)
	}
	if _, err := s.InsertFeedbackPrompts(ctx, []FeedbackPrompt{
		fbPrompt(fbGameA, "srv", "old-prompt", "p-old", 100),
		fbPrompt(fbGameA, "srv", "new-prompt", "p-new", 9000),
	}); err != nil {
		t.Fatalf("InsertFeedbackPrompts: %v", err)
	}

	// Delete newResp to create a tombstone newer than the tombstone cutoff.
	if err := s.DeleteFeedbackResponse(ctx, fbGameA, 2, 8000, validAudit(fbGameA, "feedback.delete")); err != nil {
		t.Fatalf("DeleteFeedbackResponse: %v", err)
	}
	// Add an old tombstone directly as well.
	if _, err := s.writer.ExecContext(ctx, `
		INSERT INTO feedback_deleted (game_id, record_id, deleted_at) VALUES (?, 'ancient', 100)`,
		fbGameA); err != nil {
		t.Fatalf("insert old tombstone: %v", err)
	}

	purged, err := s.PurgeFeedback(ctx, 1000, 1000)
	if err != nil {
		t.Fatalf("PurgeFeedback: %v", err)
	}
	if purged != 2 {
		t.Fatalf("PurgeFeedback purged = %d, want 2", purged)
	}
	if got := countRows(t, s, `SELECT count(*) FROM feedback_responses`); got != 0 {
		t.Fatalf("responses after purge = %d, want 0", got)
	}
	if got := countRows(t, s, `SELECT count(*) FROM feedback_answers`); got != 0 {
		t.Fatalf("answers after purge = %d, want 0", got)
	}
	if got := countRows(t, s, `SELECT count(*) FROM feedback_prompts`); got != 1 {
		t.Fatalf("prompts after purge = %d, want 1", got)
	}
	if got := countRows(t, s, `SELECT count(*) FROM feedback_prompts WHERE record_id = 'new-prompt'`); got != 1 {
		t.Fatalf("new prompt missing after purge: %d", got)
	}

	// The old tombstone is gone, the newer one survives even with a later
	// beforeMS because only tombstonesBeforeMS governs it.
	if got := countRows(t, s, `SELECT count(*) FROM feedback_deleted WHERE record_id = 'ancient'`); got != 0 {
		t.Fatalf("old tombstone count = %d, want 0", got)
	}
	if _, err := s.PurgeFeedback(ctx, 20000, 1000); err != nil {
		t.Fatalf("PurgeFeedback later beforeMS: %v", err)
	}
	if got := countRows(t, s, `SELECT count(*) FROM feedback_deleted WHERE game_id = ? AND deleted_at = 8000`, fbGameA); got != 1 {
		t.Fatalf("newer tombstone count = %d, want 1", got)
	}
	// The surviving tombstone still blocks a retry of the deleted response.
	if n, err := s.InsertFeedbackResponses(ctx, []FeedbackResponse{newResp}); err != nil || n != 0 {
		t.Fatalf("retry tombstoned response = %d, %v; want 0", n, err)
	}
}
