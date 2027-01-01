package admin_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ammunoz/peekaboo/internal/admin"
	"github.com/ammunoz/peekaboo/internal/config"
	"github.com/ammunoz/peekaboo/internal/feedback"
	"github.com/ammunoz/peekaboo/internal/hub"
	"github.com/ammunoz/peekaboo/internal/manifest"
	"github.com/ammunoz/peekaboo/internal/store"
)

const (
	fbGameID    = "feedback-game"
	fbOtherGame = "feedback-other"
	fbPlainGame = "feedback-plain"
	fbSecret    = "Very secret feedback word 12345"
)

type feedbackFixture struct {
	st    *store.Store
	hub   *hub.Hub
	hs    *harness
	mod   *manifest.Manifest
	other *manifest.Manifest
	anon  manifest.FeedbackForm
	oldV1 manifest.FeedbackForm
	newV2 manifest.FeedbackForm
}

func feedbackInt64p(v int64) *int64 { return &v }
func feedbackIntp(v int) *int       { return &v }

func feedbackManifestBytes(t *testing.T, gameID string, extra ...map[string]any) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "testdata", "games", "coop.json"))
	if err != nil {
		t.Fatal(err)
	}
	var root map[string]any
	if err := json.Unmarshal(b, &root); err != nil {
		t.Fatal(err)
	}
	root["game_id"] = gameID
	root["display_name"] = "Feedback Test"
	if len(extra) > 0 {
		forms := root["feedback"].([]any)
		for _, f := range extra {
			forms = append(forms, f)
		}
		root["feedback"] = forms
	}
	out, err := json.Marshal(root)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func fbAnonForm() manifest.FeedbackForm {
	return manifest.FeedbackForm{
		ID: "anon_form", Version: 1, Label: "Anonymous", Anonymous: true,
		Questions: []manifest.FeedbackQuestion{
			{Key: "note", Type: manifest.TypeString, MaxLen: feedbackIntp(100), Label: "Note"},
		},
	}
}

func fbAnonFormMap() map[string]any {
	return map[string]any{
		"id": "anon_form", "version": 1, "label": "Anonymous", "anonymous": true,
		"questions": []any{
			map[string]any{"key": "note", "type": "string", "max_len": 100, "label": "Note"},
		},
	}
}

func fbOldForm() manifest.FeedbackForm {
	return manifest.FeedbackForm{
		ID: "post_match", Version: 1, Label: "Post-match old",
		Questions: []manifest.FeedbackQuestion{
			{Key: "fun", Type: manifest.TypeInt, Min: feedbackInt64p(1), Max: feedbackInt64p(5), Label: "How fun?"},
			{Key: "comment", Type: manifest.TypeString, MaxLen: feedbackIntp(1000), Label: "Anything else?"},
		},
	}
}

func fbRegisterManifestForms(t *testing.T, st *store.Store, gameID string, data []byte) *manifest.Manifest {
	t.Helper()
	m, err := manifest.Parse(data)
	if err != nil {
		t.Fatalf("manifest.Parse: %v", err)
	}
	forms := make([]store.FeedbackFormRow, 0, len(m.Feedback)+1)
	oldForm := fbOldForm()
	oldDef, oldHash, err := manifest.FeedbackDefinition(oldForm)
	if err != nil {
		t.Fatal(err)
	}
	forms = append(forms, store.FeedbackFormRow{
		FormID: oldForm.ID, Version: oldForm.Version, Hash: oldHash,
		Definition: oldDef, FirstSeenAt: 900,
	})
	for _, f := range m.Feedback {
		def, hash, err := manifest.FeedbackDefinition(f)
		if err != nil {
			t.Fatal(err)
		}
		forms = append(forms, store.FeedbackFormRow{
			FormID: f.ID, Version: f.Version, Hash: hash,
			Definition: def, FirstSeenAt: 1000 + int64(f.Version),
		})
	}
	if err := st.RegisterFeedbackForms(context.Background(), gameID, forms); err != nil {
		t.Fatalf("RegisterFeedbackForms: %v", err)
	}
	return m
}

func setupFeedbackFixture(t *testing.T) feedbackFixture {
	t.Helper()
	st := openStore(t)
	ctx := context.Background()

	data := feedbackManifestBytes(t, fbGameID, fbAnonFormMap())
	putManifest(t, st, data)
	mod := fbRegisterManifestForms(t, st, fbGameID, data)

	otherData := feedbackManifestBytes(t, fbOtherGame)
	putManifest(t, st, otherData)
	other := fbRegisterManifestForms(t, st, fbOtherGame, otherData)

	putManifest(t, st, []byte(`{"manifest_version":1,"game_id":"feedback-plain","display_name":"Plain"}`))
	if err := st.CreateServer(ctx, &store.Server{
		GameID: fbGameID, ServerID: "prod", Kind: "dedicated", CreatedAt: 1000,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateServer(ctx, &store.Server{
		GameID: fbOtherGame, ServerID: "prod", Kind: "dedicated", CreatedAt: 1000,
	}); err != nil {
		t.Fatal(err)
	}

	h := hub.New(hub.WithStore(st))
	hs := newHarness(t, config.Grants{
		{Login: "viewer", Game: fbGameID, Role: config.RoleViewer},
		{Login: "mod", Game: fbGameID, Role: config.RoleModerator},
		{Login: "mod", Game: fbOtherGame, Role: config.RoleModerator},
		{Login: "mod", Game: fbPlainGame, Role: config.RoleModerator},
		{Login: "viewer", Game: fbPlainGame, Role: config.RoleViewer},
	}, false, st, h)
	return feedbackFixture{
		st: st, hub: h, hs: hs, mod: mod, other: other,
		anon: fbAnonForm(), oldV1: fbOldForm(),
		newV2: *mod.FeedbackForm("post_match", 2),
	}
}

func fbRawAnswers(t *testing.T, values map[string]any) map[string]json.RawMessage {
	t.Helper()
	out := make(map[string]json.RawMessage, len(values))
	for k, v := range values {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		out[k] = b
	}
	return out
}

func fbInsertResponse(t *testing.T, st *store.Store, gameID, recordID string, form manifest.FeedbackForm, occurredAt int64, raw map[string]json.RawMessage, playerRef, promptID string) int64 {
	t.Helper()
	answers, hasComment, code := feedback.Validate(&form, raw)
	if code != "" {
		t.Fatalf("feedback.Validate: %s", code)
	}
	round := 3
	ctx := store.FeedbackContext{
		GameID: gameID, ServerID: "prod", RecordID: recordID,
		FormID: form.ID, FormVersion: form.Version, Source: "client",
		RunID: "run-secret", InstallID: "install-secret", PlayerRef: playerRef,
		RoomID: "room-1", MatchID: "match-1", Round: &round,
		Activity: "gather", Release: "1.0.0", Platform: "linux",
		PromptID: promptID, OccurredAt: occurredAt, ReceivedAt: occurredAt + 1,
	}
	n, err := st.InsertFeedbackResponses(context.Background(), []store.FeedbackResponse{{
		FeedbackContext: ctx, HasComment: hasComment, Answers: answers,
	}})
	if err != nil || n != 1 {
		t.Fatalf("InsertFeedbackResponses = %d, %v", n, err)
	}
	if promptID != "" {
		pc := ctx
		pc.RecordID = recordID + "-prompt"
		pn, err := st.InsertFeedbackPrompts(context.Background(), []store.FeedbackPrompt{{FeedbackContext: pc}})
		if err != nil || pn != 1 {
			t.Fatalf("InsertFeedbackPrompts = %d, %v", pn, err)
		}
	}
	var id int64
	if err := st.ReadDB().QueryRowContext(context.Background(),
		`SELECT id FROM feedback_responses WHERE game_id = ? AND record_id = ?`,
		gameID, recordID).Scan(&id); err != nil {
		t.Fatalf("read response id: %v", err)
	}
	return id
}

func fbV2Answers(comment string) map[string]any {
	return map[string]any{
		"fun": 4, "length": "About right", "again": true,
		"fair": 7.5, "comment": comment,
	}
}

func fbFindForm(t *testing.T, body map[string]any, id string) map[string]any {
	t.Helper()
	for _, raw := range body["forms"].([]any) {
		f := raw.(map[string]any)
		if f["id"] == id {
			return f
		}
	}
	t.Fatalf("form %q missing in %v", id, body["forms"])
	return nil
}

func fbVersion(t *testing.T, form map[string]any, version int) map[string]any {
	t.Helper()
	for _, raw := range form["versions"].([]any) {
		v := raw.(map[string]any)
		if int(v["version"].(float64)) == version {
			return v
		}
	}
	t.Fatalf("version %d missing in %v", version, form["versions"])
	return nil
}

func TestFeedbackFormsAndDetail(t *testing.T) {
	f := setupFeedbackFixture(t)
	base := int64(1_800_000_000_000)
	idV2 := fbInsertResponse(t, f.st, fbGameID, "rec-v2", f.newV2, base+2000,
		fbRawAnswers(t, fbV2Answers(fbSecret)), "player-1", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	idV1 := fbInsertResponse(t, f.st, fbGameID, "rec-v1", f.oldV1, base+1000,
		fbRawAnswers(t, map[string]any{"fun": 2, "comment": "old comment"}), "player-2", "")
	anonID := fbInsertResponse(t, f.st, fbGameID, "rec-anon", f.anon, base+1500,
		fbRawAnswers(t, map[string]any{"note": "anon note"}), "", "")
	otherID := fbInsertResponse(t, f.st, fbOtherGame, "rec-other", f.newV2, base+2500,
		fbRawAnswers(t, fbV2Answers("other game secret")), "player-9", "")

	code, body := getJSON(f.hs, "/api/v1/games/"+fbGameID+"/feedback/forms", "viewer")
	if code != 200 {
		t.Fatalf("GET /forms = %d %v", code, body)
	}
	if body["game_id"] != fbGameID {
		t.Fatalf("game_id = %v", body["game_id"])
	}
	post := fbFindForm(t, body, "post_match")
	if post["label"] != "Post-match" {
		t.Fatalf("post_match label = %v", post["label"])
	}
	v1 := fbVersion(t, post, 1)
	v2 := fbVersion(t, post, 2)
	if v1["current"] != false || v2["current"] != true {
		t.Fatalf("current flags v1=%v v2=%v", v1["current"], v2["current"])
	}
	if v2["responses"] != float64(1) || v1["responses"] != float64(1) {
		t.Fatalf("responses v1=%v v2=%v", v1["responses"], v2["responses"])
	}
	if v2["first_seen_at"] != float64(1002) {
		t.Fatalf("first_seen_at = %v", v2["first_seen_at"])
	}
	def, ok := v2["definition"].(map[string]any)
	if !ok || def["id"] != "post_match" || int(def["version"].(float64)) != 2 {
		t.Fatalf("definition = %v", v2["definition"])
	}
	if _, ok := def["questions"].([]any); !ok {
		t.Fatalf("definition questions missing: %v", def)
	}
	anon := fbFindForm(t, body, "anon_form")
	if anon["label"] != "Anonymous" || fbVersion(t, anon, 1)["current"] != true {
		t.Fatalf("anon form = %v", anon)
	}

	// Detail for a current-version response: answers typed, no private columns.
	code, body = getJSON(f.hs, "/api/v1/games/"+fbGameID+"/feedback/responses/"+fbID(idV2), "viewer")
	if code != 200 {
		t.Fatalf("GET detail = %d %v", code, body)
	}
	resp := body["response"].(map[string]any)
	for _, forbidden := range []string{"install_id", "run_id", "prompt_id"} {
		if _, ok := resp[forbidden]; ok {
			t.Fatalf("detail contains %s: %v", forbidden, resp)
		}
	}
	if resp["form"] != "post_match" || resp["version"] != float64(2) || resp["anonymous"] != false {
		t.Fatalf("detail meta = %v", resp)
	}
	if resp["has_comment"] != true || resp["reviewed_at"] != nil || resp["reviewed_by"] != "" {
		t.Fatalf("detail review fields = %v", resp)
	}
	if resp["activity"] != "gather" || resp["release"] != "1.0.0" || resp["platform"] != "linux" ||
		resp["room_id"] != "room-1" || resp["match_id"] != "match-1" ||
		resp["round"] != float64(3) || resp["player_ref"] != "player-1" {
		t.Fatalf("detail context = %v", resp)
	}
	ans := resp["answers"].(map[string]any)
	if ans["fun"] != float64(4) || ans["length"] != "About right" || ans["again"] != true ||
		ans["fair"] != 7.5 || ans["comment"] != fbSecret {
		t.Fatalf("detail answers = %v", ans)
	}

	// An old registered version stays readable after the manifest moved on.
	code, body = getJSON(f.hs, "/api/v1/games/"+fbGameID+"/feedback/responses/"+fbID(idV1), "viewer")
	if code != 200 {
		t.Fatalf("GET old detail = %d %v", code, body)
	}
	resp = body["response"].(map[string]any)
	if resp["version"] != float64(1) || resp["answers"].(map[string]any)["comment"] != "old comment" {
		t.Fatalf("old detail = %v", resp)
	}

	// Anonymous comes from the form definition.
	code, body = getJSON(f.hs, "/api/v1/games/"+fbGameID+"/feedback/responses/"+fbID(anonID), "viewer")
	if code != 200 || body["response"].(map[string]any)["anonymous"] != true {
		t.Fatalf("anon detail = %d %v", code, body)
	}

	// Another game's id returns 404.
	if code, _ := getJSON(f.hs, "/api/v1/games/"+fbGameID+"/feedback/responses/"+fbID(otherID), "viewer"); code != 404 {
		t.Fatalf("cross-game detail = %d, want 404", code)
	}
	if code, _ := getJSON(f.hs, "/api/v1/games/"+fbGameID+"/feedback/responses/999999", "viewer"); code != 404 {
		t.Fatalf("missing detail = %d, want 404", code)
	}
	if code, _ := getJSON(f.hs, "/api/v1/games/"+fbGameID+"/feedback/responses/nope", "viewer"); code != 404 {
		t.Fatalf("bad id detail = %d, want 404", code)
	}

	// Capability-less game hides the section even with a grant.
	if code, _ := getJSON(f.hs, "/api/v1/games/"+fbPlainGame+"/feedback/forms", "viewer"); code != 404 {
		t.Fatalf("plain forms = %d, want 404", code)
	}
	if code, _ := postJSON(f.hs, "/api/v1/games/"+fbPlainGame+"/feedback/responses/1/review", "mod", `{"reviewed":true}`); code != 404 {
		t.Fatalf("plain review = %d, want 404", code)
	}
}

func fbID(id int64) string {
	b, _ := json.Marshal(id)
	return string(b)
}

func feedbackAuditCount(t *testing.T, st *store.Store, gameID, query string, args ...any) int {
	t.Helper()
	var n int
	if err := st.ReadDB().QueryRowContext(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatalf("audit query: %v", err)
	}
	return n
}

func TestFeedbackReviewAndDelete(t *testing.T) {
	f := setupFeedbackFixture(t)
	base := int64(1_800_000_000_000)
	id := fbInsertResponse(t, f.st, fbGameID, "rec-review", f.newV2, base,
		fbRawAnswers(t, fbV2Answers(fbSecret)), "player-1", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb")
	path := "/api/v1/games/" + fbGameID + "/feedback/responses/" + fbID(id)

	events := make(chan hub.Event, 8)
	sub := f.hub.Subscribe(func(ev hub.Event) {
		if ev.Type == "feedback" {
			events <- ev
		}
	})
	defer f.hub.Unsubscribe(sub)

	// Viewer cannot review or delete; CSRF still applies to DELETE.
	if code, _ := postJSON(f.hs, path+"/review", "viewer", `{"reviewed":true}`); code != 403 {
		t.Fatalf("viewer review = %d, want 403", code)
	}
	rec := f.hs.request("DELETE", path, reqOpts{
		login: "viewer",
		headers: map[string]string{
			"Origin":          "https://" + tsHost,
			"X-Peekaboo-CSRF": f.hs.csrf("viewer"),
		},
	})
	if rec.Code != 403 {
		t.Fatalf("viewer delete = %d, want 403", rec.Code)
	}
	rec = f.hs.request("DELETE", path, reqOpts{login: "mod"})
	if rec.Code != 403 {
		t.Fatalf("delete without CSRF = %d, want 403", rec.Code)
	}
	if code, _ := getJSON(f.hs, path, "viewer"); code != 200 {
		t.Fatalf("response disappeared after denied mutations: %d", code)
	}

	// Moderator reviews: one audit row, hub event, state updated.
	before := feedbackAuditCount(t, f.st, fbGameID, `SELECT count(*) FROM audit_log WHERE game_id = ?`, fbGameID)
	if code, body := postJSON(f.hs, path+"/review", "mod", `{"reviewed":true}`); code != 200 {
		t.Fatalf("review = %d %v", code, body)
	}
	if code, body := postJSON(f.hs, path+"/review", "mod", `{}`); code != 400 {
		t.Fatalf("review missing field = %d %v, want 400", code, body)
	}
	after := feedbackAuditCount(t, f.st, fbGameID, `SELECT count(*) FROM audit_log WHERE game_id = ?`, fbGameID)
	// One successful review plus one denied/validation? Missing reviewed is not audited,
	// so only the successful change adds a row.
	if after-before != 1 {
		t.Fatalf("audit rows after review = %d, want 1", after-before)
	}
	select {
	case ev := <-events:
		if ev.GameID != fbGameID || ev.ServerID != "prod" {
			t.Fatalf("feedback event = %+v", ev)
		}
	default:
		t.Fatal("review did not publish a feedback hub event")
	}
	code, body := getJSON(f.hs, path, "viewer")
	if code != 200 {
		t.Fatalf("detail after review = %d %v", code, body)
	}
	resp := body["response"].(map[string]any)
	if resp["reviewed_at"] == nil || resp["reviewed_by"] != "mod" {
		t.Fatalf("reviewed fields = %v", resp)
	}

	var params string
	var actor, role, action, target, result string
	if err := f.st.ReadDB().QueryRowContext(context.Background(), `
		SELECT actor, role, action, target, params, result FROM audit_log
		WHERE game_id = ? AND action = 'feedback.review' AND result = 'ok'
		ORDER BY id DESC LIMIT 1`, fbGameID).Scan(&actor, &role, &action, &target, &params, &result); err != nil {
		t.Fatal(err)
	}
	if actor != "mod" || role != "moderator" || target != fbID(id) || result != "ok" {
		t.Fatalf("audit row = %s %s %s %s %s", actor, role, action, target, result)
	}
	if strings.Contains(params, fbSecret) {
		t.Fatalf("comment text leaked into audit params: %s", params)
	}
	var p map[string]any
	if err := json.Unmarshal([]byte(params), &p); err != nil {
		t.Fatal(err)
	}
	if p["form"] != "post_match" || p["version"] != float64(2) || p["reviewed"] != true {
		t.Fatalf("review audit params = %v", p)
	}

	// Un-review clears both columns.
	if code, body := postJSON(f.hs, path+"/review", "mod", `{"reviewed":false}`); code != 200 {
		t.Fatalf("unreview = %d %v", code, body)
	}
	code, body = getJSON(f.hs, path, "viewer")
	if code != 200 {
		t.Fatalf("detail after unreview = %d %v", code, body)
	}
	resp = body["response"].(map[string]any)
	if resp["reviewed_at"] != nil || resp["reviewed_by"] != "" {
		t.Fatalf("unreviewed fields = %v", resp)
	}
	<-events

	// Delete removes response, answers and matching prompt, writes audit, publishes.
	if code, body := postJSON(f.hs, path+"/review", "mod", `{"reviewed":true}`); code != 200 {
		t.Fatalf("re-review = %d %v", code, body)
	}
	<-events
	before = feedbackAuditCount(t, f.st, fbGameID, `SELECT count(*) FROM audit_log WHERE game_id = ?`, fbGameID)
	rec = f.hs.request("DELETE", path, reqOpts{
		login: "mod",
		headers: map[string]string{
			"Origin":          "https://" + tsHost,
			"X-Peekaboo-CSRF": f.hs.csrf("mod"),
		},
	})
	if rec.Code != 200 {
		t.Fatalf("delete = %d %s", rec.Code, rec.Body.String())
	}
	after = feedbackAuditCount(t, f.st, fbGameID, `SELECT count(*) FROM audit_log WHERE game_id = ?`, fbGameID)
	if after-before != 1 {
		t.Fatalf("audit rows after delete = %d, want 1", after-before)
	}
	select {
	case ev := <-events:
		if ev.GameID != fbGameID {
			t.Fatalf("delete feedback event = %+v", ev)
		}
	default:
		t.Fatal("delete did not publish a feedback hub event")
	}
	if code, _ := getJSON(f.hs, path, "viewer"); code != 404 {
		t.Fatalf("deleted detail = %d, want 404", code)
	}
	if n := feedbackAuditCount(t, f.st, fbGameID, `SELECT count(*) FROM feedback_responses WHERE game_id = ? AND id = ?`, fbGameID, id); n != 0 {
		t.Fatalf("response rows left = %d", n)
	}
	if n := feedbackAuditCount(t, f.st, fbGameID, `SELECT count(*) FROM feedback_answers WHERE response_id = ?`, id); n != 0 {
		t.Fatalf("answer rows left = %d", n)
	}
	if n := feedbackAuditCount(t, f.st, fbGameID, `SELECT count(*) FROM feedback_prompts WHERE game_id = ? AND prompt_id = ?`, fbGameID, "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"); n != 0 {
		t.Fatalf("prompt rows left = %d", n)
	}
	if n := feedbackAuditCount(t, f.st, fbGameID, `SELECT count(*) FROM feedback_deleted WHERE game_id = ? AND record_id = ?`, fbGameID, "rec-review"); n != 1 {
		t.Fatalf("response tombstone rows = %d", n)
	}

	var deleteParams string
	if err := f.st.ReadDB().QueryRowContext(context.Background(), `
		SELECT params FROM audit_log
		WHERE game_id = ? AND action = 'feedback.delete' AND result = 'ok'
		ORDER BY id DESC LIMIT 1`, fbGameID).Scan(&deleteParams); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(deleteParams, fbSecret) {
		t.Fatalf("comment text leaked into delete audit params: %s", deleteParams)
	}
	var dp map[string]any
	if err := json.Unmarshal([]byte(deleteParams), &dp); err != nil {
		t.Fatal(err)
	}
	if dp["form"] != "post_match" || dp["version"] != float64(2) {
		t.Fatalf("delete audit params = %v", dp)
	}
	if _, ok := dp["reviewed"]; ok {
		t.Fatalf("delete audit params unexpectedly include reviewed: %v", dp)
	}
	if n := feedbackAuditCount(t, f.st, fbGameID, `SELECT count(*) FROM audit_log WHERE game_id = ? AND params LIKE ?`, fbGameID, "%"+fbSecret+"%"); n != 0 {
		t.Fatalf("comment text appeared in %d audit rows", n)
	}

	// Deleting again is 404 and adds no audit row.
	rec = f.hs.request("DELETE", path, reqOpts{
		login: "mod",
		headers: map[string]string{
			"Origin":          "https://" + tsHost,
			"X-Peekaboo-CSRF": f.hs.csrf("mod"),
		},
	})
	if rec.Code != 404 {
		t.Fatalf("second delete = %d, want 404", rec.Code)
	}
	if n := feedbackAuditCount(t, f.st, fbGameID, `SELECT count(*) FROM audit_log WHERE game_id = ? AND action = 'feedback.delete' AND result = 'ok'`, fbGameID); n != 1 {
		t.Fatalf("successful delete audit rows = %d, want 1", n)
	}
}

func TestFeedbackNavScreenAndBadge(t *testing.T) {
	f := setupFeedbackFixture(t)
	base := int64(1_800_000_000_000)
	id1 := fbInsertResponse(t, f.st, fbGameID, "rec-nav-1", f.newV2, base,
		fbRawAnswers(t, fbV2Answers("first comment")), "player-1", "")
	_ = id1
	fbInsertResponse(t, f.st, fbGameID, "rec-nav-2", f.newV2, base+1000,
		fbRawAnswers(t, fbV2Answers("second comment")), "player-2", "")

	findGame := func(body map[string]any, gameID string) map[string]any {
		t.Helper()
		for _, raw := range body["games"].([]any) {
			g := raw.(map[string]any)
			if g["game_id"] == gameID {
				return g
			}
		}
		t.Fatalf("game %q missing from nav", gameID)
		return nil
	}

	code, nav := getJSON(f.hs, "/api/v1/nav", "viewer")
	if code != 200 {
		t.Fatalf("nav = %d %v", code, nav)
	}
	g := findGame(nav, fbGameID)
	wantScreens := "[overview crashes explore live matches scores participation players engagement feedback audience alerts releases]"
	screens := jsonStringSlice(t, g["screens"])
	joined := "[" + strings.Join(screens, " ") + "]"
	if joined != wantScreens {
		t.Fatalf("feedback screens = %s, want %s", joined, wantScreens)
	}
	badges, ok := g["badges"].(map[string]any)
	if !ok || badges["feedback"] != float64(2) {
		t.Fatalf("feedback badges = %v", g["badges"])
	}

	plain := findGame(nav, fbPlainGame)
	for _, s := range jsonStringSlice(t, plain["screens"]) {
		if s == "feedback" {
			t.Fatalf("plain game has feedback screen: %v", plain["screens"])
		}
	}
	if _, ok := plain["badges"]; ok {
		t.Fatalf("plain game has badges key: %v", plain["badges"])
	}

	// Reviewing one comment lowers the badge count.
	path := "/api/v1/games/" + fbGameID + "/feedback/responses/" + fbID(id1) + "/review"
	if code, body := postJSON(f.hs, path, "mod", `{"reviewed":true}`); code != 200 {
		t.Fatalf("review = %d %v", code, body)
	}
	code, nav = getJSON(f.hs, "/api/v1/nav", "viewer")
	if code != 200 {
		t.Fatalf("nav after review = %d", code)
	}
	g = findGame(nav, fbGameID)
	badges = g["badges"].(map[string]any)
	if badges["feedback"] != float64(1) {
		t.Fatalf("badges after review = %v, want 1", badges)
	}
}

func jsonStringSlice(t *testing.T, v any) []string {
	t.Helper()
	arr, ok := v.([]any)
	if !ok {
		t.Fatalf("not an array: %v", v)
	}
	out := make([]string, 0, len(arr))
	for _, x := range arr {
		out = append(out, x.(string))
	}
	return out
}

const fbDayMS = int64(24 * 60 * 60 * 1000)

func fbAddResponse(t *testing.T, st *store.Store, gameID, recordID string, form manifest.FeedbackForm, at int64, values map[string]any, activity, release, platform, promptID string) int64 {
	t.Helper()
	answers, hasComment, code := feedback.Validate(&form, fbRawAnswers(t, values))
	if code != "" {
		t.Fatalf("feedback.Validate: %s", code)
	}
	round := 3
	ctx := store.FeedbackContext{
		GameID: gameID, ServerID: "prod", RecordID: recordID,
		FormID: form.ID, FormVersion: form.Version, Source: "client",
		RunID: "run-" + recordID, InstallID: "install-" + recordID, PlayerRef: "player-1",
		RoomID: "room-1", MatchID: "match-1", Round: &round,
		Activity: activity, Release: release, Platform: platform,
		PromptID: promptID, OccurredAt: at, ReceivedAt: at + 1,
	}
	n, err := st.InsertFeedbackResponses(context.Background(), []store.FeedbackResponse{{
		FeedbackContext: ctx, HasComment: hasComment, Answers: answers,
	}})
	if err != nil || n != 1 {
		t.Fatalf("InsertFeedbackResponses = %d, %v", n, err)
	}
	if promptID != "" {
		pc := ctx
		pc.RecordID = recordID + "-prompt"
		pn, err := st.InsertFeedbackPrompts(context.Background(), []store.FeedbackPrompt{{FeedbackContext: pc}})
		if err != nil || pn != 1 {
			t.Fatalf("InsertFeedbackPrompts = %d, %v", pn, err)
		}
	}
	var id int64
	if err := st.ReadDB().QueryRowContext(context.Background(),
		`SELECT id FROM feedback_responses WHERE game_id = ? AND record_id = ?`,
		gameID, recordID).Scan(&id); err != nil {
		t.Fatalf("read response id: %v", err)
	}
	return id
}

func fbAddPrompt(t *testing.T, st *store.Store, gameID, recordID string, form manifest.FeedbackForm, at int64, activity, release, platform, promptID string) {
	t.Helper()
	ctx := store.FeedbackContext{
		GameID: gameID, ServerID: "prod", RecordID: recordID,
		FormID: form.ID, FormVersion: form.Version, Source: "client",
		RunID: "run-" + recordID, InstallID: "install-" + recordID,
		Activity: activity, Release: release, Platform: platform,
		PromptID: promptID, OccurredAt: at, ReceivedAt: at + 1,
	}
	n, err := st.InsertFeedbackPrompts(context.Background(), []store.FeedbackPrompt{{FeedbackContext: ctx}})
	if err != nil || n != 1 {
		t.Fatalf("InsertFeedbackPrompts = %d, %v", n, err)
	}
}

func fbQuery(parts ...string) string {
	return strings.Join(parts, "&")
}

func fbFindQuestion(t *testing.T, body map[string]any, key string) map[string]any {
	t.Helper()
	for _, raw := range body["questions"].([]any) {
		q := raw.(map[string]any)
		if q["key"] == key {
			return q
		}
	}
	t.Fatalf("question %q missing in %v", key, body["questions"])
	return nil
}

func TestFeedbackSummaryAndResponses(t *testing.T) {
	f := setupFeedbackFixture(t)
	now := time.Now().UnixMilli()
	ctx := context.Background()
	runs := []struct {
		id, version string
		at          int64
	}{
		{"run-old", "0.9.0", now - 20*fbDayMS},
		{"run-near-old", "0.9.1", now - 19*fbDayMS - 12*60*60*1000},
		{"run-v1", "1.0.0", now - 10*fbDayMS},
		{"run-v2", "1.1.0", now - 2*fbDayMS},
	}
	for _, run := range runs {
		if err := f.st.UpsertRun(ctx, store.Run{
			GameID: fbGameID, ServerID: "prod", RunID: run.id, Kind: "server",
			AppVersion: run.version, StartedAt: run.at,
		}); err != nil {
			t.Fatalf("UpsertRun %s: %v", run.id, err)
		}
	}

	id1 := fbAddResponse(t, f.st, fbGameID, "rec-q1", f.newV2, now-10000,
		fbV2Answers(fbSecret), "gather", "1.0.0", "linux", strings.Repeat("a", 32))
	id2 := fbAddResponse(t, f.st, fbGameID, "rec-q2", f.newV2, now-20000,
		map[string]any{
			"fun": 2, "length": "Too short", "again": false,
			"fair": 3.0, "comment": "100% pure comment",
		}, "haul", "1.1.0", "darwin", strings.Repeat("b", 32))
	id3 := fbAddResponse(t, f.st, fbGameID, "rec-q3", f.newV2, now-30000,
		func() map[string]any {
			a := fbV2Answers("100X pure comment")
			a["fun"] = 4
			a["length"] = "About right"
			a["again"] = true
			a["fair"] = 8.0
			return a
		}(), "unknown_act", "1.0.0", "linux", "")
	_ = id2
	_ = id3
	fbAddResponse(t, f.st, fbGameID, "rec-q-old", f.oldV1, now-40000,
		map[string]any{"fun": 2, "comment": "old version secret"}, "gather", "1.0.0", "linux", "")
	fbAddResponse(t, f.st, fbOtherGame, "rec-q-other", f.newV2, now-50000,
		fbV2Answers("other game secret"), "gather", "1.0.0", "linux", "")
	fbAddResponse(t, f.st, fbGameID, "rec-q-anon", f.anon, now-45000,
		map[string]any{"note": "anon note"}, "gather", "1.0.0", "linux", "")

	base := "/api/v1/games/" + fbGameID + "/feedback/summary?form=post_match&version=2"
	code, body := getJSON(f.hs, base, "viewer")
	if code != 200 {
		t.Fatalf("GET summary = %d %v", code, body)
	}
	if body["game_id"] != fbGameID || body["source"] != "raw" || body["form"] != "post_match" ||
		body["version"] != float64(2) || body["range"] != "30d" {
		t.Fatalf("summary header = %v", body)
	}
	if body["truncated"] != false || body["truncated_previous"] != false {
		t.Fatalf("summary truncation flags = %v %v", body["truncated"], body["truncated_previous"])
	}
	kpis := body["kpis"].(map[string]any)
	if kpis["responses"] != float64(3) || kpis["responses_unfiltered"] != float64(3) {
		t.Fatalf("summary responses = %v", kpis)
	}
	if kpis["prompts"] != float64(2) || kpis["prompts_answered"] != float64(2) {
		t.Fatalf("summary prompts = %v", kpis)
	}
	if kpis["comments"] != float64(3) || kpis["to_review"] != float64(3) {
		t.Fatalf("summary comments = %v", kpis)
	}
	headline := kpis["headline"].(map[string]any)
	if headline["key"] != "fun" || headline["n"] != float64(3) || headline["mean"] != 3.33 ||
		headline["min"] != float64(1) || headline["max"] != float64(5) || headline["delta"] != nil {
		t.Fatalf("summary headline = %v", headline)
	}
	trend := body["trend"].(map[string]any)
	if trend["step_days"] != float64(3) {
		t.Fatalf("summary trend = %v", trend)
	}
	if _, ok := trend["points"].([]any); !ok {
		t.Fatalf("summary trend points = %v", trend)
	}
	breakdown := body["breakdown"].(map[string]any)
	byKey := map[string]string{}
	for _, raw := range breakdown["activity"].([]any) {
		row := raw.(map[string]any)
		byKey[row["key"].(string)] = row["label"].(string)
	}
	if byKey["gather"] != "Gather" || byKey["haul"] != "Haul" || byKey["unknown_act"] != "unknown_act" {
		t.Fatalf("activity labels = %v", byKey)
	}
	if len(byKey) != 3 {
		t.Fatalf("activity breakdown rows = %v", byKey)
	}
	funQ := fbFindQuestion(t, body, "fun")
	if funQ["label"] != "How fun was that match?" || funQ["mean"] != 3.33 || funQ["answered"] != float64(3) {
		t.Fatalf("fun question = %v", funQ)
	}
	lengthQ := fbFindQuestion(t, body, "length")
	if lengthQ["label"] != "How was the match length?" {
		t.Fatalf("length question = %v", lengthQ)
	}
	facets := body["facets"].(map[string]any)
	if got := strings.Join(jsonStringSlice(t, facets["activity"]), ","); got != "gather,haul,unknown_act" {
		t.Fatalf("activity facets = %s", got)
	}
	if got := strings.Join(jsonStringSlice(t, facets["release"]), ","); got != "1.0.0,1.1.0" {
		t.Fatalf("release facets = %s", got)
	}
	if got := strings.Join(jsonStringSlice(t, facets["platform"]), ","); got != "darwin,linux" {
		t.Fatalf("platform facets = %s", got)
	}
	releases := body["releases"].([]any)
	if len(releases) != 2 {
		t.Fatalf("releases = %v", releases)
	}
	if releases[0].(map[string]any)["release"] != "1.1.0" || releases[1].(map[string]any)["release"] != "1.0.0" {
		t.Fatalf("releases = %v", releases)
	}
	if releases[0].(map[string]any)["first_seen"] != float64(now-2*fbDayMS) {
		t.Fatalf("release first_seen = %v", releases[0])
	}

	// Facets ignore activity, release and platform filters.
	code, filtered := getJSON(f.hs, base+"&activity=haul", "viewer")
	if code != 200 {
		t.Fatalf("filtered summary = %d %v", code, filtered)
	}
	if filtered["kpis"].(map[string]any)["responses"] != float64(1) {
		t.Fatalf("filtered responses = %v", filtered["kpis"])
	}
	if got := strings.Join(jsonStringSlice(t, filtered["facets"].(map[string]any)["platform"]), ","); got != "darwin,linux" {
		t.Fatalf("filtered facets = %s", got)
	}

	// Old version remains readable from its registered definition.
	oldPath := "/api/v1/games/" + fbGameID + "/feedback/summary?form=post_match&version=1"
	code, oldSummary := getJSON(f.hs, oldPath, "viewer")
	if code != 200 {
		t.Fatalf("old summary = %d %v", code, oldSummary)
	}
	oldKPIs := oldSummary["kpis"].(map[string]any)
	if oldKPIs["responses"] != float64(1) || oldKPIs["prompts"] != float64(0) ||
		oldKPIs["prompts_answered"] != float64(0) {
		t.Fatalf("old kpis = %v", oldKPIs)
	}
	if oldKPIs["headline"] != nil || oldSummary["trend"] != nil || oldSummary["breakdown"] != nil {
		t.Fatalf("form without headline = %v", oldSummary)
	}
	raw := f.hs.request("GET", oldPath, reqOpts{login: "viewer"}).Body.String()
	if strings.Contains(raw, "old version secret") {
		t.Fatalf("old comment leaked into summary: %s", raw)
	}

	// No comment text in a /summary body.
	rec := f.hs.request("GET", base, reqOpts{login: "viewer"})
	if rec.Code != 200 {
		t.Fatalf("summary raw = %d", rec.Code)
	}
	raw = rec.Body.String()
	for _, secret := range []string{fbSecret, "100% pure comment", "100X pure comment", "old version secret"} {
		if strings.Contains(raw, secret) {
			t.Fatalf("comment %q leaked into summary body", secret)
		}
	}

	// Response list fields, order and filters.
	listPath := "/api/v1/games/" + fbGameID + "/feedback/responses?form=post_match&version=2"
	code, list := getJSON(f.hs, listPath, "viewer")
	if code != 200 {
		t.Fatalf("GET responses = %d %v", code, list)
	}
	if list["total"] != float64(3) || list["next_cursor"] != nil {
		t.Fatalf("responses meta = %v", list)
	}
	resps := list["responses"].([]any)
	if len(resps) != 3 {
		t.Fatalf("responses len = %d", len(resps))
	}
	first := resps[0].(map[string]any)
	if first["id"] != float64(id1) || first["form"] != "post_match" || first["version"] != float64(2) ||
		first["source"] != "client" || first["anonymous"] != false {
		t.Fatalf("first response = %v", first)
	}
	if first["activity"] != "gather" || first["release"] != "1.0.0" || first["platform"] != "linux" ||
		first["room_id"] != "room-1" || first["match_id"] != "match-1" ||
		first["round"] != float64(3) || first["player_ref"] != "player-1" {
		t.Fatalf("first response context = %v", first)
	}
	if first["has_comment"] != true || first["reviewed_at"] != nil || first["reviewed_by"] != "" {
		t.Fatalf("first response review = %v", first)
	}
	if first["answers"].(map[string]any)["comment"] != fbSecret {
		t.Fatalf("first response answers = %v", first["answers"])
	}
	for _, rawResp := range resps {
		resp := rawResp.(map[string]any)
		for _, forbidden := range []string{"install_id", "run_id", "prompt_id"} {
			if _, ok := resp[forbidden]; ok {
				t.Fatalf("response contains %s: %v", forbidden, resp)
			}
		}
	}
	code, anonList := getJSON(f.hs, "/api/v1/games/"+fbGameID+"/feedback/responses?form=anon_form&version=1", "viewer")
	if code != 200 || anonList["total"] != float64(1) {
		t.Fatalf("anon responses = %d %v", code, anonList)
	}
	anonRow := anonList["responses"].([]any)[0].(map[string]any)
	if anonRow["anonymous"] != true || anonRow["answers"].(map[string]any)["note"] != "anon note" {
		t.Fatalf("anon response = %v", anonRow)
	}
	code, oldList := getJSON(f.hs, "/api/v1/games/"+fbGameID+"/feedback/responses?form=post_match&version=1", "viewer")
	if code != 200 || oldList["total"] != float64(1) {
		t.Fatalf("old responses = %d %v", code, oldList)
	}
	oldRow := oldList["responses"].([]any)[0].(map[string]any)
	if oldRow["answers"].(map[string]any)["comment"] != "old version secret" || oldRow["anonymous"] != false {
		t.Fatalf("old response = %v", oldRow)
	}

	// Search matches comment text and treats % literally.
	searchPath := func(q string) string {
		v := url.Values{}
		v.Set("form", "post_match")
		v.Set("version", "2")
		v.Set("q", q)
		return "/api/v1/games/" + fbGameID + "/feedback/responses?" + v.Encode()
	}
	code, percent := getJSON(f.hs, searchPath("%"), "viewer")
	if code != 200 || percent["total"] != float64(1) {
		t.Fatalf("percent search = %d %v", code, percent)
	}
	if percent["responses"].([]any)[0].(map[string]any)["id"] != float64(id2) {
		t.Fatalf("percent search hit = %v", percent["responses"])
	}
	code, hundred := getJSON(f.hs, searchPath("100"), "viewer")
	if code != 200 || hundred["total"] != float64(2) {
		t.Fatalf("100 search = %d %v", code, hundred)
	}
	code, underscore := getJSON(f.hs, searchPath("_"), "viewer")
	if code != 200 || underscore["total"] != float64(0) {
		t.Fatalf("underscore search = %d %v", code, underscore)
	}

	// Parity: total from /responses equals kpis.responses for each filter set.
	sets := [][]string{
		{},
		{"server=prod"},
		{"server=client"},
		{"activity=haul"},
		{"release=1.0.0"},
		{"platform=linux"},
		{"answer=fun:3"},
		{"activity=gather", "answer=fun:3"},
		{"range=1d"},
	}
	for _, extra := range sets {
		query := fbQuery(append([]string{"form=post_match", "version=2"}, extra...)...)
		sc, sb := getJSON(f.hs, "/api/v1/games/"+fbGameID+"/feedback/summary?"+query, "viewer")
		rc, rb := getJSON(f.hs, "/api/v1/games/"+fbGameID+"/feedback/responses?"+query, "viewer")
		if sc != 200 || rc != 200 {
			t.Fatalf("parity query %q = summary %d, responses %d", query, sc, rc)
		}
		want := sb["kpis"].(map[string]any)["responses"]
		if rb["total"] != want {
			t.Fatalf("parity query %q: total=%v responses=%v", query, rb["total"], want)
		}
	}

	// Review lowers to_review while comments stay.
	reviewPath := "/api/v1/games/" + fbGameID + "/feedback/responses/" + fbID(id1) + "/review"
	if code, body := postJSON(f.hs, reviewPath, "mod", `{"reviewed":true}`); code != 200 {
		t.Fatalf("review = %d %v", code, body)
	}
	code, commentsList := getJSON(f.hs, listPath+"&comments=1", "viewer")
	if code != 200 || commentsList["total"] != float64(3) {
		t.Fatalf("comments filter = %d %v", code, commentsList)
	}
	code, reviewList := getJSON(f.hs, listPath+"&to_review=1", "viewer")
	if code != 200 || reviewList["total"] != float64(2) {
		t.Fatalf("to_review filter = %d %v", code, reviewList)
	}
	code, afterReview := getJSON(f.hs, base, "viewer")
	if code != 200 {
		t.Fatalf("summary after review = %d", code)
	}
	ak := afterReview["kpis"].(map[string]any)
	if ak["comments"] != float64(3) || ak["to_review"] != float64(2) {
		t.Fatalf("summary after review = %v", ak)
	}
}

func TestFeedbackQueryValidationAndRoles(t *testing.T) {
	f := setupFeedbackFixture(t)
	summary := "/api/v1/games/" + fbGameID + "/feedback/summary"
	responses := "/api/v1/games/" + fbGameID + "/feedback/responses"

	for _, endpoint := range []string{summary, responses} {
		if code, body := getJSON(f.hs, endpoint+"?form=post_match&version=2&range=1d", "viewer"); code != 200 {
			t.Fatalf("viewer %s = %d %v", endpoint, code, body)
		}
		if code, _ := getJSON(f.hs, endpoint+"?form=post_match&version=2&range=2w", "mod"); code != 200 {
			t.Fatalf("moderator %s = %d, want 200", endpoint, code)
		}
		if code, _ := getJSON(f.hs, endpoint+"?form=post_match&version=2", "nobody"); code != 404 {
			t.Fatalf("no grant %s = %d, want 404", endpoint, code)
		}
		if code, _ := getJSON(f.hs, "/api/v1/games/"+fbPlainGame+"/feedback/"+strings.TrimPrefix(endpoint, "/api/v1/games/"+fbGameID+"/feedback/")+"?form=post_match&version=2", "viewer"); code != 404 {
			t.Fatalf("plain game %s = %d, want 404", endpoint, code)
		}
		if code, _ := getJSON(f.hs, endpoint+"?form=missing&version=1", "viewer"); code != 404 {
			t.Fatalf("unknown form %s = %d, want 404", endpoint, code)
		}
		if code, _ := getJSON(f.hs, endpoint+"?form=post_match&version=99", "viewer"); code != 404 {
			t.Fatalf("unknown version %s = %d, want 404", endpoint, code)
		}
		if code, _ := getJSON(f.hs, endpoint, "viewer"); code != 404 {
			t.Fatalf("missing form %s = %d, want 404", endpoint, code)
		}
		if code, _ := getJSON(f.hs, endpoint+"?form=post_match", "viewer"); code != 404 {
			t.Fatalf("missing version %s = %d, want 404", endpoint, code)
		}
		for _, rng := range []string{"1h", "5m", "2h"} {
			code, body := getJSON(f.hs, endpoint+"?form=post_match&version=2&range="+rng, "viewer")
			if code != 400 || body["error"] != "invalid_range" {
				t.Fatalf("range %s %s = %d %v, want 400 invalid_range", endpoint, rng, code, body)
			}
		}
		if code, body := getJSON(f.hs, endpoint+"?form=post_match&version=2&range=all", "viewer"); code != 200 {
			t.Fatalf("range all %s = %d %v", endpoint, code, body)
		}
		for _, answer := range []string{"fun:999", "fun:-1", "nope:0", "comment:0", "fun", "fun:x"} {
			v := url.Values{}
			v.Set("form", "post_match")
			v.Set("version", "2")
			v.Set("answer", answer)
			code, body := getJSON(f.hs, endpoint+"?"+v.Encode(), "viewer")
			if code != 400 || body["error"] != "invalid_filter" {
				t.Fatalf("answer %q %s = %d %v, want 400 invalid_filter", answer, endpoint, code, body)
			}
		}
	}

	// Search length, limit and cursor validation.
	v := url.Values{}
	v.Set("form", "post_match")
	v.Set("version", "2")
	v.Set("q", strings.Repeat("a", 101))
	if code, body := getJSON(f.hs, responses+"?"+v.Encode(), "viewer"); code != 400 || body["error"] != "invalid_filter" {
		t.Fatalf("long q = %d %v, want 400 invalid_filter", code, body)
	}
	v.Set("q", strings.Repeat("a", 100))
	if code, body := getJSON(f.hs, responses+"?"+v.Encode(), "viewer"); code != 200 {
		t.Fatalf("100-char q = %d %v, want 200", code, body)
	}
	if code, _ := getJSON(f.hs, responses+"?form=post_match&version=2&limit=0", "viewer"); code != 400 {
		t.Fatalf("limit 0 = %d, want 400", code)
	}
	if code, _ := getJSON(f.hs, responses+"?form=post_match&version=2&cursor=not-a-cursor", "viewer"); code != 400 {
		t.Fatalf("bad cursor = %d, want 400", code)
	}
}

func TestFeedbackResponsePagingEqualTimestamps(t *testing.T) {
	f := setupFeedbackFixture(t)
	now := time.Now().UnixMilli()
	at := now - 3600000
	const n = 5
	ids := map[int64]bool{}
	for i := 1; i <= n; i++ {
		comment := fmt.Sprintf("page %d", i)
		if i == 5 {
			comment = "100% match"
		} else if i == 4 {
			comment = "100X match"
		}
		id := fbAddResponse(t, f.st, fbGameID, fmt.Sprintf("rec-page-%d", i), f.newV2, at,
			fbV2Answers(comment), "gather", "1.0.0", "linux", "")
		ids[id] = true
	}
	base := "/api/v1/games/" + fbGameID + "/feedback/responses?form=post_match&version=2&limit=2"
	cursor := ""
	seen := []int64{}
	for page := 0; page < 10; page++ {
		path := base
		if cursor != "" {
			path += "&cursor=" + url.QueryEscape(cursor)
		}
		code, body := getJSON(f.hs, path, "viewer")
		if code != 200 {
			t.Fatalf("page %d = %d %v", page, code, body)
		}
		if body["total"] != float64(n) {
			t.Fatalf("page %d total = %v", page, body["total"])
		}
		for _, raw := range body["responses"].([]any) {
			row := raw.(map[string]any)
			seen = append(seen, int64(row["id"].(float64)))
		}
		next, _ := body["next_cursor"].(string)
		if next == "" {
			cursor = ""
			break
		}
		cursor = next
	}
	if len(seen) != n {
		t.Fatalf("paged ids = %v, want %d", seen, n)
	}
	unique := map[int64]bool{}
	for i, id := range seen {
		if unique[id] {
			t.Fatalf("duplicate id %d in %v", id, seen)
		}
		unique[id] = true
		if !ids[id] {
			t.Fatalf("unknown id %d in %v", id, seen)
		}
		if i > 0 && seen[i-1] < id {
			t.Fatalf("ids not descending: %v", seen)
		}
	}
	if cursor != "" {
		t.Fatalf("paging did not finish: %q", cursor)
	}

	// Search treats % literally.
	v := url.Values{}
	v.Set("form", "post_match")
	v.Set("version", "2")
	v.Set("q", "%")
	code, body := getJSON(f.hs, "/api/v1/games/"+fbGameID+"/feedback/responses?"+v.Encode(), "viewer")
	if code != 200 || body["total"] != float64(1) {
		t.Fatalf("percent search = %d %v", code, body)
	}
	if body["responses"].([]any)[0].(map[string]any)["answers"].(map[string]any)["comment"] != "100% match" {
		t.Fatalf("percent search hit = %v", body["responses"])
	}
}

func TestFeedbackSummaryPromptsRate(t *testing.T) {
	f := setupFeedbackFixture(t)
	now := time.Now().UnixMilli()
	pairedID := strings.Repeat("a", 32)
	fbAddResponse(t, f.st, fbGameID, "rec-prompt-paired", f.newV2, now-1000,
		fbV2Answers("paired"), "gather", "1.0.0", "linux", pairedID)
	fbAddPrompt(t, f.st, fbGameID, "prompt-unpaired-1", f.newV2, now-2000,
		"gather", "1.0.0", "linux", strings.Repeat("b", 32))
	fbAddPrompt(t, f.st, fbGameID, "prompt-unpaired-2", f.newV2, now-3000,
		"gather", "1.0.0", "linux", strings.Repeat("c", 32))

	base := "/api/v1/games/" + fbGameID + "/feedback/summary?form=post_match&version=2&range=1d"
	code, body := getJSON(f.hs, base, "viewer")
	if code != 200 {
		t.Fatalf("summary = %d %v", code, body)
	}
	kpis := body["kpis"].(map[string]any)
	if kpis["prompts"] != float64(3) || kpis["prompts_answered"] != float64(1) {
		t.Fatalf("prompt counts = %v", kpis)
	}
	// Prompt counts use context filters but not answer filters.
	code, answerFiltered := getJSON(f.hs, base+"&answer=fun:0", "viewer")
	if code != 200 {
		t.Fatalf("answer-filtered summary = %d %v", code, answerFiltered)
	}
	ak := answerFiltered["kpis"].(map[string]any)
	if ak["responses"] != float64(0) || ak["prompts"] != float64(3) || ak["prompts_answered"] != float64(1) {
		t.Fatalf("answer-filtered prompt counts = %v", ak)
	}
	code, contextFiltered := getJSON(f.hs, base+"&activity=haul", "viewer")
	if code != 200 {
		t.Fatalf("context-filtered summary = %d %v", code, contextFiltered)
	}
	ck := contextFiltered["kpis"].(map[string]any)
	if ck["prompts"] != float64(0) || ck["prompts_answered"] != float64(0) {
		t.Fatalf("context-filtered prompt counts = %v", ck)
	}
}

func TestFeedbackSummaryTruncationSeparatePeriods(t *testing.T) {
	f := setupFeedbackFixture(t)
	now := time.Now().UnixMilli()
	for i := 0; i < 35; i++ {
		fbAddResponse(t, f.st, fbGameID, fmt.Sprintf("rec-cur-%d", i), f.newV2, now-2*3600*1000,
			map[string]any{"fun": 4}, "gather", "1.0.0", "linux", "")
		fbAddResponse(t, f.st, fbGameID, fmt.Sprintf("rec-prev-%d", i), f.newV2, now-36*3600*1000,
			map[string]any{"fun": 2}, "gather", "1.0.0", "linux", "")
	}
	path := "/api/v1/games/" + fbGameID + "/feedback/summary?form=post_match&version=2&range=1d"
	code, body := getJSON(f.hs, path, "viewer")
	if code != 200 {
		t.Fatalf("summary = %d %v", code, body)
	}
	if body["truncated"] != false || body["truncated_previous"] != false {
		t.Fatalf("unexpected truncation: %v %v", body["truncated"], body["truncated_previous"])
	}
	headline := body["kpis"].(map[string]any)["headline"].(map[string]any)
	if headline["n"] != float64(35) || headline["mean"] != float64(4) || headline["delta"] != float64(2) {
		t.Fatalf("full headline = %v", headline)
	}

	oldCap := admin.FeedbackSummaryCap
	defer func() { admin.FeedbackSummaryCap = oldCap }()
	// Cap 30 keeps at least 30 answers per period, so Summarize would report a
	// delta unless the handler clears it when either period is truncated.
	admin.FeedbackSummaryCap = 30
	code, body = getJSON(f.hs, path, "viewer")
	if code != 200 {
		t.Fatalf("truncated summary = %d %v", code, body)
	}
	if body["truncated"] != true || body["truncated_previous"] != true {
		t.Fatalf("truncation flags = %v %v", body["truncated"], body["truncated_previous"])
	}
	if body["kpis"].(map[string]any)["responses"] != float64(30) {
		t.Fatalf("truncated responses = %v", body["kpis"])
	}
	headline = body["kpis"].(map[string]any)["headline"].(map[string]any)
	if headline["delta"] != nil {
		t.Fatalf("delta not cleared on truncation: %v", headline)
	}
	if headline["n"] != float64(30) {
		t.Fatalf("truncated headline n = %v", headline)
	}
}
