package ingest

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ammunoz/peekaboo/internal/manifest"
	"github.com/ammunoz/peekaboo/internal/store"
)

type testEnv struct {
	t    *testing.T
	st   *store.Store
	srv  *Server
	game string
	now  time.Time
	seq  int
}

func minimalManifest(t *testing.T) []byte {
	t.Helper()
	path := filepath.Join("..", "..", "examples", "minimal-game", "peekaboo.json")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	return b
}

func newEnv(t *testing.T, cfg Config) *testEnv {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("store open: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	e := &testEnv{t: t, st: st, now: time.Now(), game: "minimal-game"}
	body := minimalManifest(t)
	e.addGame("minimal-game", body)
	if cfg.Store == nil {
		cfg.Store = st
	}
	if cfg.Now == nil {
		cfg.Now = func() time.Time { return e.now }
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.NewJSONHandler(&bytes.Buffer{}, nil))
	}
	e.srv = New(cfg)
	return e
}

func (e *testEnv) addGame(gameID string, body []byte) {
	e.t.Helper()
	ctx := context.Background()
	if err := e.st.UpsertGame(ctx, gameID, "Test", e.now.UnixMilli()); err != nil {
		e.t.Fatalf("upsert game: %v", err)
	}
	hash, err := manifest.Hash(body)
	if err != nil {
		e.t.Fatalf("manifest hash: %v", err)
	}
	if _, err := e.st.PutManifest(ctx, gameID, hash, string(body), e.now.UnixMilli(), "test"); err != nil {
		e.t.Fatalf("put manifest: %v", err)
	}
	if err := e.st.SetCurrentManifest(ctx, gameID, hash); err != nil {
		e.t.Fatalf("set current manifest: %v", err)
	}
}

func (e *testEnv) recordID() string {
	e.seq++
	return fmt.Sprintf("%032x", e.seq)
}

func (e *testEnv) record(typ string, data map[string]any, mods ...func(*map[string]any)) map[string]any {
	rec := map[string]any{
		"record_id": e.recordID(),
		"type":      typ,
		"time":      e.now.UnixMilli(),
		"game_id":   e.game,
		"server_id": "client",
		"context": map[string]any{
			"game_version": "0.1.0",
			"platform":     "linux",
			"app_run_id":   "ffeeddccbbaa99887766554433221100",
			"install_id":   "0123456789abcdef0123456789abcdef",
			"room_id":      nil,
			"match_id":     nil,
			"round":        nil,
		},
		"data": data,
	}
	for _, mod := range mods {
		if mod != nil {
			mod(&rec)
		}
	}
	return rec
}

func (e *testEnv) batch(records ...map[string]any) []byte {
	recs := make([]any, 0, len(records))
	for _, r := range records {
		recs = append(recs, r)
	}
	b, err := json.Marshal(map[string]any{
		"schema":  1,
		"game_id": e.game,
		"sent_at": e.now.UnixMilli(),
		"records": recs,
	})
	if err != nil {
		e.t.Fatalf("marshal batch: %v", err)
	}
	return b
}

func (e *testEnv) post(body []byte, headers map[string]string) *httptest.ResponseRecorder {
	e.t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/telemetry", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = "127.0.0.1:40000"
	for k, v := range headers {
		if strings.EqualFold(k, "Content-Type") {
			req.Header.Set("Content-Type", v)
		} else {
			req.Header.Set(k, v)
		}
	}
	w := httptest.NewRecorder()
	e.srv.Handler().ServeHTTP(w, req)
	return w
}

func decodeBody(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode response %q: %v", w.Body.String(), err)
	}
	return out
}

func TestStatusCodes(t *testing.T) {
	e := newEnv(t, Config{})

	// 405
	req := httptest.NewRequest(http.MethodGet, "/telemetry", nil)
	w := httptest.NewRecorder()
	e.srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET = %d, want 405", w.Code)
	}
	if w.Header().Get("Allow") != "POST" {
		t.Fatalf("Allow header = %q", w.Header().Get("Allow"))
	}

	// 415
	w = e.post([]byte(`{}`), map[string]string{"Content-Type": "text/plain"})
	if w.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("text/plain = %d, want 415", w.Code)
	}

	// 413 (body cap at Go level)
	big := bytes.Repeat([]byte(" "), MaxBodyBytes+1)
	w = e.post(big, nil)
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversize body = %d, want 413", w.Code)
	}

	// 400 cases
	bad := [][]byte{
		[]byte(`not json`),
		[]byte(`{"schema":1,"game_id":"minimal-game","sent_at":1,"records":[],"extra":1}`),
		[]byte(`{"schema":2,"game_id":"minimal-game","sent_at":1,"records":[]}`),
		[]byte(`{"schema":1,"game_id":"no-such-game","sent_at":1,"records":[]}`),
		[]byte(`{"schema":1,"game_id":"minimal-game","sent_at":1,"records":{}}`),
	}
	for _, body := range bad {
		w = e.post(body, nil)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("bad body %s = %d, want 400", body, w.Code)
		}
	}

	// >40 records -> 400
	recs := make([]map[string]any, 0, 41)
	for i := 0; i < 41; i++ {
		recs = append(recs, e.record("run_start", map[string]any{}))
	}
	w = e.post(e.batch(recs...), nil)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("41 records = %d, want 400", w.Code)
	}

	// valid 202
	start := e.record("run_start", map[string]any{})
	w = e.post(e.batch(start), nil)
	if w.Code != http.StatusAccepted {
		t.Fatalf("valid = %d %s, want 202", w.Code, w.Body.String())
	}
	// duplicate retry still 202
	w = e.post(e.batch(start), nil)
	if w.Code != http.StatusAccepted {
		t.Fatalf("duplicate = %d, want 202", w.Code)
	}

	// 200 with rejected per-record
	ok := e.record("load_time", map[string]any{"stage": "lobby", "ms": 12})
	badRec := e.record("load_time", map[string]any{"stage": "lobby", "ms": "nope"})
	w = e.post(e.batch(ok, badRec), nil)
	if w.Code != http.StatusOK {
		t.Fatalf("mixed = %d %s, want 200", w.Code, w.Body.String())
	}
	out := decodeBody(t, w)
	if int(out["accepted"].(float64)) != 1 {
		t.Fatalf("accepted = %v", out["accepted"])
	}
	rej := out["rejected"].([]any)
	if len(rej) != 1 || int(rej[0].(map[string]any)["index"].(float64)) != 1 {
		t.Fatalf("rejected = %v", rej)
	}

	// oversize record (<=32k body) rejected too_large, not whole batch
	huge := e.record("disconnect", map[string]any{"reason": strings.Repeat("x", 17000), "initiated_by": "player"})
	small := e.record("run_start", map[string]any{})
	w = e.post(e.batch(huge, small), nil)
	if w.Code != http.StatusOK {
		t.Fatalf("oversize record = %d %s, want 200", w.Code, w.Body.String())
	}
	out = decodeBody(t, w)
	rej = out["rejected"].([]any)
	if len(rej) != 1 || rej[0].(map[string]any)["code"] != "too_large" {
		t.Fatalf("oversize rejected = %v", rej)
	}
}

func TestStrictRecordValidation(t *testing.T) {
	e := newEnv(t, Config{})

	// Unknown record field.
	r := e.record("run_start", map[string]any{})
	r["extra"] = true
	w := e.post(e.batch(r), nil)
	out := decodeBody(t, w)
	if w.Code != http.StatusOK || out["rejected"].([]any)[0].(map[string]any)["code"] != "unknown_field" {
		t.Fatalf("unknown field = %d %s", w.Code, w.Body.String())
	}

	// Undeclared screen rejected; declared accepted.
	badScreen := e.record("screen_view", map[string]any{"screen": "credits"})
	goodScreen := e.record("screen_view", map[string]any{"screen": "lobby"})
	w = e.post(e.batch(badScreen, goodScreen), nil)
	out = decodeBody(t, w)
	rej := out["rejected"].([]any)
	if w.Code != http.StatusOK || len(rej) != 1 || rej[0].(map[string]any)["code"] != "undeclared_screen" {
		t.Fatalf("screen validation = %d %s", w.Code, w.Body.String())
	}

	// Undeclared funnel rejected, declared accepted.
	badFunnel := e.record("funnel_step", map[string]any{"step": "nope"})
	goodFunnel := e.record("funnel_step", map[string]any{"step": "joined"})
	w = e.post(e.batch(badFunnel, goodFunnel), nil)
	out = decodeBody(t, w)
	if w.Code != http.StatusOK || out["rejected"].([]any)[0].(map[string]any)["code"] != "undeclared_funnel" {
		t.Fatalf("funnel validation = %d %s", w.Code, w.Body.String())
	}

	// Custom game.* must be declared with declared props/types.
	badCustom := e.record("game.powerup", map[string]any{"kind": "nope"})
	unknownCustom := e.record("game.nope", map[string]any{})
	goodCustom := e.record("game.powerup", map[string]any{"kind": "speed"})
	w = e.post(e.batch(badCustom, unknownCustom, goodCustom), nil)
	out = decodeBody(t, w)
	rej = out["rejected"].([]any)
	if w.Code != http.StatusOK || len(rej) != 2 {
		t.Fatalf("custom validation = %d %s", w.Code, w.Body.String())
	}
	if rej[1].(map[string]any)["code"] != "undeclared_event" {
		t.Fatalf("custom rejected = %v", rej)
	}

	// Reserved key in breadcrumb data.
	reserved := e.record("error", map[string]any{
		"kind": "script", "message": "boom", "function": "f", "file": "res://a.gd", "line": 3,
		"fingerprint": "abc", "occurrences": 1, "stack": []string{"f res://a.gd"},
		"breadcrumbs": []any{map[string]any{"kind": "ui", "name": "click", "data": map[string]any{"token": "abc"}}},
	})
	w = e.post(e.batch(reserved), nil)
	out = decodeBody(t, w)
	if w.Code != http.StatusOK || out["rejected"].([]any)[0].(map[string]any)["code"] != "reserved_key" {
		t.Fatalf("reserved key = %d %s", w.Code, w.Body.String())
	}

	// String limits.
	longMsg := e.record("error", map[string]any{
		"kind": "script", "message": strings.Repeat("m", MaxMessageBytes+1), "function": "f", "file": "res://a.gd", "line": 3,
		"fingerprint": "abc", "occurrences": 1, "stack": []string{}, "breadcrumbs": []any{},
	})
	longKind := e.record("error", map[string]any{
		"kind": strings.Repeat("k", MaxStringBytes+1), "message": "ok", "function": "f", "file": "res://a.gd", "line": 3,
		"fingerprint": "abc", "occurrences": 1, "stack": []string{}, "breadcrumbs": []any{},
	})
	w = e.post(e.batch(longMsg, longKind), nil)
	out = decodeBody(t, w)
	rej = out["rejected"].([]any)
	if len(rej) != 2 || rej[0].(map[string]any)["code"] != "string_too_long" || rej[1].(map[string]any)["code"] != "string_too_long" {
		t.Fatalf("string limits = %d %s", w.Code, w.Body.String())
	}

	// Time limits.
	oldRec := e.record("run_start", map[string]any{})
	oldRec["time"] = e.now.Add(-31 * 24 * time.Hour).UnixMilli()
	futureRec := e.record("run_start", map[string]any{})
	futureRec["time"] = e.now.Add(10 * time.Minute).UnixMilli()
	w = e.post(e.batch(oldRec, futureRec), nil)
	out = decodeBody(t, w)
	rej = out["rejected"].([]any)
	if len(rej) != 2 {
		t.Fatalf("time limits = %s", w.Body.String())
	}

	// game_id mismatch.
	mismatch := e.record("run_start", map[string]any{})
	mismatch["game_id"] = "other-game"
	w = e.post(e.batch(mismatch), nil)
	out = decodeBody(t, w)
	if out["rejected"].([]any)[0].(map[string]any)["code"] != "game_mismatch" {
		t.Fatalf("game mismatch = %s", w.Body.String())
	}

	// Non-object record rejected individually.
	body, _ := json.Marshal(map[string]any{
		"schema": 1, "game_id": "minimal-game", "sent_at": e.now.UnixMilli(),
		"records": []any{42, e.record("run_start", map[string]any{})},
	})
	w = e.post(body, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("non-object record = %d %s", w.Code, w.Body.String())
	}
}

func TestAnalyticsConsentRequired(t *testing.T) {
	e := newEnv(t, Config{})
	// A game whose manifest has no client section.
	raw := minimalManifest(t)
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	delete(doc, "client")
	doc["game_id"] = "no-client-game"
	body, _ := json.Marshal(doc)
	e.addGame("no-client-game", body)
	e.game = "no-client-game"
	screen := e.record("screen_view", map[string]any{"screen": "lobby"})
	run := e.record("run_start", map[string]any{})
	w := e.post(e.batch(screen, run), nil)
	if w.Code != http.StatusOK {
		t.Fatalf("no client manifest = %d %s", w.Code, w.Body.String())
	}
	out := decodeBody(t, w)
	rej := out["rejected"].([]any)
	if len(rej) != 1 || rej[0].(map[string]any)["code"] != "analytics_unavailable" {
		t.Fatalf("analytics consent = %s", w.Body.String())
	}
}

func TestDedupeAndStorage(t *testing.T) {
	e := newEnv(t, Config{})
	// Provisioned server row should be kept; unknown server id becomes client.
	ctx := context.Background()
	if err := e.st.CreateServer(ctx, &store.Server{GameID: "minimal-game", ServerID: "prod", Kind: "dedicated", CreatedAt: 1}); err != nil {
		t.Fatal(err)
	}
	modCtx := func(r *map[string]any) {
		c := (*r)["context"].(map[string]any)
		c["room_id"] = "r_abc"
		c["match_id"] = "m_def"
		c["round"] = 1
	}
	recs := []map[string]any{
		e.record("run_start", map[string]any{}, modCtx),
		e.record("error", map[string]any{
			"kind": "script", "message": "boom 42", "function": "f", "file": "res://a.gd", "line": 3,
			"fingerprint": "clientfp", "occurrences": 2, "stack": []string{"f res://a.gd"},
			"breadcrumbs": []any{map[string]any{"kind": "ui", "name": "click"}},
		}, modCtx),
		e.record("unclean_exit", map[string]any{
			"previous_app_run_id": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "last_screen": "game", "breadcrumbs": []any{},
		}, modCtx),
		e.record("frame_rate", map[string]any{
			"scene": "game", "window_s": 10.0, "frames": 600, "fps_p50": 60.0, "fps_p95": 55.5, "worst_frame_ms": 33.0,
		}, modCtx),
		e.record("load_time", map[string]any{"stage": "lobby", "ms": 420}, modCtx),
		e.record("device_info", map[string]any{"device_type": "desktop", "os_family": "linux"}, modCtx),
		e.record("screen_view", map[string]any{"screen": "lobby"}, modCtx),
		e.record("funnel_step", map[string]any{"step": "started"}, modCtx),
		e.record("game.powerup", map[string]any{"kind": "speed"}, modCtx),
	}
	body := e.batch(recs...)
	w := e.post(body, nil)
	if w.Code != http.StatusAccepted {
		t.Fatalf("ingest = %d %s", w.Code, w.Body.String())
	}
	check := func(eventCount, errorEvents, groups, samples int) {
		t.Helper()
		db := e.st.ReadDB()
		count := func(q string) int {
			var n int
			if err := db.QueryRowContext(ctx, q).Scan(&n); err != nil {
				t.Fatalf("count %q: %v", q, err)
			}
			return n
		}
		// events: screen_view, funnel_step, game.powerup, device_info = 4
		if n := count(`SELECT count(*) FROM events WHERE game_id='minimal-game'`); n != eventCount {
			t.Fatalf("events = %d, want %d", n, eventCount)
		}
		if n := count(`SELECT count(*) FROM error_events WHERE game_id='minimal-game'`); n != errorEvents {
			t.Fatalf("error_events = %d, want %d", n, errorEvents)
		}
		if n := count(`SELECT count(*) FROM error_groups WHERE game_id='minimal-game' AND scope='client'`); n != groups {
			t.Fatalf("error_groups = %d, want %d", n, groups)
		}
		if n := count(`SELECT count(*) FROM samples WHERE game_id='minimal-game'`); n != samples {
			t.Fatalf("samples = %d, want %d", n, samples)
		}
	}
	check(4, 2, 2, 4)

	// Retrying the identical batch is accepted and does not duplicate rows.
	w = e.post(body, nil)
	if w.Code != http.StatusAccepted {
		t.Fatalf("retry = %d %s", w.Code, w.Body.String())
	}
	check(4, 2, 2, 4)

	// group count includes occurrences (error=2, unclean=1).
	var errCount int
	if err := e.st.ReadDB().QueryRowContext(ctx, `SELECT count FROM error_groups WHERE title LIKE 'script:%'`).Scan(&errCount); err != nil || errCount != 2 {
		t.Fatalf("error group count = %d, err=%v", errCount, err)
	}

	// error_events detail has context room/match/round and release/platform.
	var release, platform, detail string
	if err := e.st.ReadDB().QueryRowContext(ctx, `SELECT release, platform, detail FROM error_events WHERE group_id IN (SELECT group_id FROM error_groups WHERE title LIKE 'script:%')`).Scan(&release, &platform, &detail); err != nil {
		t.Fatal(err)
	}
	if release != "0.1.0" || platform != "linux" || !strings.Contains(detail, `"room_id":"r_abc"`) || !strings.Contains(detail, `"match_id":"m_def"`) {
		t.Fatalf("error event = release %q platform %q detail %s", release, platform, detail)
	}

	// device_info stored once per install even with a new record_id.
	dev2 := e.record("device_info", map[string]any{"device_type": "desktop", "os_family": "linux"})
	w = e.post(e.batch(dev2), nil)
	if w.Code != http.StatusAccepted {
		t.Fatalf("device info second = %d", w.Code)
	}
	var devCount int
	if err := e.st.ReadDB().QueryRowContext(ctx, `SELECT count(*) FROM events WHERE name='client.device_info'`).Scan(&devCount); err != nil || devCount != 1 {
		t.Fatalf("device_info count = %d, err=%v", devCount, err)
	}

	// Derived rows: client server auto-created; samples metrics stored.
	var kind string
	if err := e.st.ReadDB().QueryRowContext(ctx, `SELECT kind FROM servers WHERE game_id='minimal-game' AND server_id='client'`).Scan(&kind); err != nil || kind != "client" {
		t.Fatalf("client server = %q, %v", kind, err)
	}
	var metrics int
	if err := e.st.ReadDB().QueryRowContext(ctx, `SELECT count(DISTINCT metric) FROM samples WHERE metric LIKE 'client.%'`).Scan(&metrics); err != nil || metrics < 4 {
		t.Fatalf("sample metrics = %d err=%v", metrics, err)
	}
	if err := e.st.ReadDB().QueryRowContext(ctx, `SELECT count(*) FROM samples WHERE metric='client.frame_rate.p95' AND value=55.5`).Scan(&metrics); err != nil || metrics != 1 {
		t.Fatalf("p95 sample missing: %d %v", metrics, err)
	}

	// Unknown server_id resolves to "client"; run_end ends the run cleanly.
	unk := e.record("run_end", map[string]any{"reason": "quit"}, func(r *map[string]any) {
		(*r)["server_id"] = "ghost"
	})
	w = e.post(e.batch(unk), nil)
	if w.Code != http.StatusAccepted {
		t.Fatalf("run_end = %d %s", w.Code, w.Body.String())
	}
	var sid, endReason string
	var clean int
	if err := e.st.ReadDB().QueryRowContext(ctx, `SELECT server_id, end_reason, clean FROM runs WHERE run_id='ffeeddccbbaa99887766554433221100'`).Scan(&sid, &endReason, &clean); err != nil {
		t.Fatal(err)
	}
	if sid != "client" || endReason != "stopped" || clean != 1 {
		t.Fatalf("run = sid %q end %q clean %d", sid, endReason, clean)
	}

	// Provisioned server id is kept.
	prod := e.record("run_start", map[string]any{}, func(r *map[string]any) {
		(*r)["server_id"] = "prod"
		c := (*r)["context"].(map[string]any)
		c["app_run_id"] = "11111111111111111111111111111111"
	})
	w = e.post(e.batch(prod), nil)
	if w.Code != http.StatusAccepted {
		t.Fatalf("prod run = %d %s", w.Code, w.Body.String())
	}
	if err := e.st.ReadDB().QueryRowContext(ctx, `SELECT server_id FROM runs WHERE run_id='11111111111111111111111111111111'`).Scan(&sid); err != nil || sid != "prod" {
		t.Fatalf("provisioned server run = %q, %v", sid, err)
	}
}

func TestInstallAudienceFromDiagnosticsOnly(t *testing.T) {
	e := newEnv(t, Config{})
	e.registerFeedbackForm(testFeedbackForm(1))
	installA := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	installB := "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	installC := "cccccccccccccccccccccccccccccccc"
	withInstall := func(install string) func(*map[string]any) {
		return func(r *map[string]any) {
			c := (*r)["context"].(map[string]any)
			c["install_id"] = install
		}
	}
	recs := []map[string]any{
		e.record("run_start", map[string]any{}, withInstall(installA)),
		e.record("frame_rate", map[string]any{
			"scene": "game", "window_s": 10.0, "frames": 600, "fps_p50": 60.0, "fps_p95": 55.5, "worst_frame_ms": 33.0,
		}, withInstall(installA)),
		e.record("load_time", map[string]any{"stage": "boot", "ms": 120}, withInstall(installA)),
	}
	body := e.batch(recs...)
	if w := e.post(body, nil); w.Code != http.StatusAccepted {
		t.Fatalf("diagnostics ingest = %d %s", w.Code, w.Body.String())
	}
	if n := e.count(`SELECT count(*) FROM installs WHERE game_id='minimal-game' AND install_id=?`, installA); n != 1 {
		t.Fatalf("installs A = %d, want 1", n)
	}
	if n := e.count(`SELECT count(*) FROM install_days WHERE game_id='minimal-game' AND install_id=?`, installA); n != 1 {
		t.Fatalf("install_days A = %d, want 1", n)
	}
	// Retry changes nothing.
	if w := e.post(body, nil); w.Code != http.StatusAccepted {
		t.Fatalf("retry = %d %s", w.Code, w.Body.String())
	}
	if n := e.count(`SELECT count(*) FROM installs WHERE game_id='minimal-game' AND install_id=?`, installA); n != 1 {
		t.Fatalf("installs A after retry = %d, want 1", n)
	}
	if n := e.count(`SELECT count(*) FROM install_days WHERE game_id='minimal-game' AND install_id=?`, installA); n != 1 {
		t.Fatalf("install_days A after retry = %d, want 1", n)
	}

	// Analytics-only and feedback records never create installs.
	other := []map[string]any{
		e.record("screen_view", map[string]any{"screen": "menu"}, withInstall(installB)),
		e.record("feedback.submitted", map[string]any{
			"form": "post_match", "version": 1, "answers": map[string]any{"fun": 4},
		}, withInstall(installC)),
	}
	if w := e.post(e.batch(other...), nil); w.Code != http.StatusAccepted {
		t.Fatalf("other ingest = %d %s", w.Code, w.Body.String())
	}
	for _, install := range []string{installB, installC} {
		if n := e.count(`SELECT count(*) FROM installs WHERE game_id='minimal-game' AND install_id=?`, install); n != 0 {
			t.Fatalf("install %s created by non-diagnostics record", install)
		}
		if n := e.count(`SELECT count(*) FROM install_days WHERE game_id='minimal-game' AND install_id=?`, install); n != 0 {
			t.Fatalf("install_days %s created by non-diagnostics record", install)
		}
	}

	// Forget this device removes both tables.
	delBody := []byte(fmt.Sprintf(`{"schema":1,"op":"delete_install","game_id":"minimal-game","install_id":"%s"}`, installA))
	if w := e.post(delBody, nil); w.Code != http.StatusAccepted {
		t.Fatalf("delete install = %d %s", w.Code, w.Body.String())
	}
	if n := e.count(`SELECT count(*) FROM installs WHERE install_id=?`, installA); n != 0 {
		t.Fatalf("installs A after delete = %d", n)
	}
	if n := e.count(`SELECT count(*) FROM install_days WHERE install_id=?`, installA); n != 0 {
		t.Fatalf("install_days A after delete = %d", n)
	}
}

func TestDeletion(t *testing.T) {
	e := newEnv(t, Config{})
	ctx := context.Background()
	installA := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	installB := "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	withInstall := func(rec map[string]any, install string, run string) map[string]any {
		c := rec["context"].(map[string]any)
		c["install_id"] = install
		c["app_run_id"] = run
		return rec
	}
	runA := "10000000000000000000000000000000"
	runB := "20000000000000000000000000000000"
	recs := []map[string]any{
		withInstall(e.record("run_start", map[string]any{}), installA, runA),
		withInstall(e.record("run_start", map[string]any{}), installB, runB),
		withInstall(e.record("error", map[string]any{
			"kind": "script", "message": "boom", "function": "f", "file": "res://a.gd", "line": 1,
			"fingerprint": "fp", "occurrences": 1, "stack": []string{"f res://a.gd"}, "breadcrumbs": []any{},
		}), installA, runA),
		withInstall(e.record("error", map[string]any{
			"kind": "script", "message": "boom", "function": "f", "file": "res://a.gd", "line": 1,
			"fingerprint": "fp", "occurrences": 1, "stack": []string{"f res://a.gd"}, "breadcrumbs": []any{},
		}), installB, runB),
		withInstall(e.record("load_time", map[string]any{"stage": "boot", "ms": 5}), installA, runA),
		withInstall(e.record("load_time", map[string]any{"stage": "boot", "ms": 6}), installB, runB),
		withInstall(e.record("screen_view", map[string]any{"screen": "menu"}), installA, runA),
		withInstall(e.record("screen_view", map[string]any{"screen": "menu"}), installB, runB),
	}
	w := e.post(e.batch(recs...), nil)
	if w.Code != http.StatusAccepted {
		t.Fatalf("seed = %d %s", w.Code, w.Body.String())
	}
	delBody := []byte(fmt.Sprintf(`{"schema":1,"op":"delete_install","game_id":"minimal-game","install_id":"%s"}`, installA))
	for attempt := 0; attempt < 2; attempt++ {
		w = e.post(delBody, nil)
		if w.Code != http.StatusAccepted {
			t.Fatalf("delete attempt %d = %d %s", attempt, w.Code, w.Body.String())
		}
	}
	count := func(q string, args ...any) int {
		var n int
		if err := e.st.ReadDB().QueryRowContext(ctx, q, args...).Scan(&n); err != nil {
			t.Fatalf("count %q: %v", q, err)
		}
		return n
	}
	if n := count(`SELECT count(*) FROM runs WHERE install_id = ?`, installA); n != 0 {
		t.Fatalf("runs A remaining = %d", n)
	}
	if n := count(`SELECT count(*) FROM runs WHERE install_id = ?`, installB); n != 1 {
		t.Fatalf("runs B = %d", n)
	}
	if n := count(`SELECT count(*) FROM events WHERE run_id = ?`, runA); n != 0 {
		t.Fatalf("events A remaining = %d", n)
	}
	if n := count(`SELECT count(*) FROM events WHERE run_id = ?`, runB); n != 1 {
		t.Fatalf("events B = %d", n)
	}
	if n := count(`SELECT count(*) FROM samples WHERE run_id = ?`, runA); n != 0 {
		t.Fatalf("samples A remaining = %d", n)
	}
	if n := count(`SELECT count(*) FROM samples WHERE run_id = ?`, runB); n != 1 {
		t.Fatalf("samples B = %d", n)
	}
	if n := count(`SELECT count(*) FROM error_events WHERE install_id = ?`, installA); n != 0 {
		t.Fatalf("error events A remaining = %d", n)
	}
	if n := count(`SELECT count(*) FROM error_events WHERE install_id = ?`, installB); n != 1 {
		t.Fatalf("error events B = %d", n)
	}
	if n := count(`SELECT count FROM error_groups WHERE scope='client'`); n != 1 {
		t.Fatalf("error group count after deletion = %d, want 1", n)
	}

	// Deletion is refused for malformed bodies but unknown install is 202.
	if w := e.post([]byte(`{"schema":1,"op":"delete_install","game_id":"minimal-game"}`), nil); w.Code != http.StatusBadRequest {
		t.Fatalf("missing install = %d", w.Code)
	}

	// Persistent identity: server rows with player_ref == install_id are deleted.
	raw := minimalManifest(t)
	var doc map[string]any
	_ = json.Unmarshal(raw, &doc)
	doc["game_id"] = "persist-game"
	doc["player_identity"] = "persistent"
	body, _ := json.Marshal(doc)
	e.addGame("persist-game", body)
	e.game = "persist-game"
	// Seed server-side rows referencing the install id as player_ref.
	seedPersistent(t, e, installA)
	delPersist := []byte(fmt.Sprintf(`{"schema":1,"op":"delete_install","game_id":"persist-game","install_id":"%s"}`, installA))
	w = e.post(delPersist, nil)
	if w.Code != http.StatusAccepted {
		t.Fatalf("persistent delete = %d %s", w.Code, w.Body.String())
	}
	if n := count(`SELECT count(*) FROM events WHERE game_id='persist-game' AND player_ref = ?`, installA); n != 0 {
		t.Fatalf("persistent events remaining = %d", n)
	}
	if n := count(`SELECT count(*) FROM round_players WHERE game_id='persist-game' AND player_ref = ?`, installA); n != 0 {
		t.Fatalf("persistent round_players remaining = %d", n)
	}
	if n := count(`SELECT count(*) FROM departures WHERE game_id='persist-game' AND player_ref = ?`, installA); n != 0 {
		t.Fatalf("persistent departures remaining = %d", n)
	}
	if n := count(`SELECT count(*) FROM players WHERE game_id='persist-game' AND player_ref = ?`, installA); n != 0 {
		t.Fatalf("persistent players remaining = %d", n)
	}
}

func seedPersistent(t *testing.T, e *testEnv, install string) {
	t.Helper()
	ctx := context.Background()
	err := e.st.WithTx(ctx, func(tx *sql.Tx) error {
		stmts := []struct {
			q    string
			args []any
		}{
			{`INSERT INTO events (game_id, server_id, record_id, run_id, occurred_at, received_at, name, version, player_ref, payload)
			  VALUES ('persist-game','prod','seedrec1','run1',1,1,'player.joined',1,?,'{"player_ref":"'||?||'"}')`, []any{install, install}},
			{`INSERT INTO round_players (game_id, server_id, match_id, round, player_ref, activity, rules_version, recorded_at)
			  VALUES ('persist-game','prod','m1',0,?,'gather','gather-1',1)`, []any{install}},
			{`INSERT INTO departures (game_id, server_id, player_ref, at, reason)
			  VALUES ('persist-game','prod',?,1,'left')`, []any{install}},
			{`INSERT INTO players (game_id, server_id, player_ref, first_seen, last_seen)
			  VALUES ('persist-game','prod',?,1,1)`, []any{install}},
		}
		for _, st := range stmts {
			if _, err := tx.ExecContext(ctx, st.q, st.args...); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("seed persistent: %v", err)
	}
}

func intPtr(v int) *int       { return &v }
func int64Ptr(v int64) *int64 { return &v }

func testFeedbackForm(version int) manifest.FeedbackForm {
	return manifest.FeedbackForm{
		ID:       "post_match",
		Version:  version,
		Label:    "Post-match",
		Headline: "fun",
		Questions: []manifest.FeedbackQuestion{
			{Key: "fun", Type: manifest.TypeInt, Min: int64Ptr(1), Max: int64Ptr(5), Label: "How fun was that match?"},
			{Key: "comment", Type: manifest.TypeString, MaxLen: intPtr(1000), Label: "Anything else?"},
			{Key: "again", Type: manifest.TypeBool, Label: "Would you play again?"},
			{Key: "fair", Type: manifest.TypeFloat, Min: int64Ptr(0), Max: int64Ptr(10)},
			{Key: "length", Type: manifest.TypeEnum, Values: []string{"Too short", "About right", "Too long"}},
		},
	}
}

func (e *testEnv) registerFeedbackForm(form manifest.FeedbackForm) {
	e.t.Helper()
	def, hash, err := manifest.FeedbackDefinition(form)
	if err != nil {
		e.t.Fatalf("feedback definition: %v", err)
	}
	if err := e.st.RegisterFeedbackForms(context.Background(), e.game, []store.FeedbackFormRow{{
		FormID:      form.ID,
		Version:     form.Version,
		Hash:        hash,
		Definition:  def,
		FirstSeenAt: e.now.UnixMilli(),
	}}); err != nil {
		e.t.Fatalf("register feedback form: %v", err)
	}
}

func (e *testEnv) count(q string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.st.ReadDB().QueryRowContext(context.Background(), q, args...).Scan(&n); err != nil {
		e.t.Fatalf("count %q: %v", q, err)
	}
	return n
}

func TestFeedbackClientIngest(t *testing.T) {
	e := newEnv(t, Config{})
	e.registerFeedbackForm(testFeedbackForm(1))

	comment := strings.Repeat("\U0001F600", 1000)
	submitted := e.record("feedback.submitted", map[string]any{
		"form":      "post_match",
		"version":   1,
		"answers":   map[string]any{"fun": 4, "comment": comment, "again": true, "fair": 7.5, "length": "About right"},
		"activity":  "gather",
		"prompt_id": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
	})
	shown := e.record("feedback.shown", map[string]any{
		"form":      "post_match",
		"version":   1,
		"prompt_id": "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		"activity":  "gather",
	})
	body := e.batch(submitted, shown)
	w := e.post(body, nil)
	if w.Code != http.StatusAccepted {
		t.Fatalf("feedback ingest = %d %s", w.Code, w.Body.String())
	}
	if n := e.count(`SELECT count(*) FROM feedback_responses WHERE game_id='minimal-game'`); n != 1 {
		t.Fatalf("responses = %d", n)
	}
	if n := e.count(`SELECT count(*) FROM feedback_prompts WHERE game_id='minimal-game'`); n != 1 {
		t.Fatalf("prompts = %d", n)
	}
	if n := e.count(`SELECT count(*) FROM events WHERE game_id='minimal-game'`); n != 0 {
		t.Fatalf("feedback wrote events = %d", n)
	}
	if n := e.count(`SELECT count(*) FROM feedback_answers WHERE question_key='comment' AND text=?`, comment); n != 1 {
		t.Fatalf("comment answer = %d", n)
	}
	if n := e.count(`SELECT count(*) FROM feedback_responses WHERE game_id='minimal-game' AND activity='gather' AND source='client' AND server_id='client'`); n != 1 {
		t.Fatalf("response context = %d", n)
	}

	// Retry adds nothing.
	w = e.post(body, nil)
	if w.Code != http.StatusAccepted {
		t.Fatalf("retry = %d %s", w.Code, w.Body.String())
	}
	if n := e.count(`SELECT count(*) FROM feedback_responses`); n != 1 {
		t.Fatalf("responses after retry = %d", n)
	}
	if n := e.count(`SELECT count(*) FROM feedback_prompts`); n != 1 {
		t.Fatalf("prompts after retry = %d", n)
	}
	if n := e.count(`SELECT count(*) FROM feedback_answers`); n != 5 {
		t.Fatalf("answers after retry = %d", n)
	}

	// A 1001-character comment of 4-byte characters is rejected.
	tooLong := e.record("feedback.submitted", map[string]any{
		"form": "post_match", "version": 1,
		"answers": map[string]any{"comment": strings.Repeat("\U0001F600", 1001)},
	})
	w = e.post(e.batch(tooLong), nil)
	out := decodeBody(t, w)
	if w.Code != http.StatusOK {
		t.Fatalf("too long = %d %s", w.Code, w.Body.String())
	}
	if rej := out["rejected"].([]any); len(rej) != 1 || rej[0].(map[string]any)["code"] != "string_too_long" {
		t.Fatalf("too long rejected = %v", rej)
	}

	// Client identity fields and unknown fields are rejected.
	withPlayer := e.record("feedback.submitted", map[string]any{
		"form": "post_match", "version": 1,
		"answers":    map[string]any{"fun": 4},
		"player_ref": "player-1",
	})
	withSubmission := e.record("feedback.submitted", map[string]any{
		"form": "post_match", "version": 1,
		"answers":       map[string]any{"fun": 4},
		"submission_id": "cccccccccccccccccccccccccccccccc",
	})
	w = e.post(e.batch(withPlayer, withSubmission), nil)
	out = decodeBody(t, w)
	rej := out["rejected"].([]any)
	if len(rej) != 2 ||
		rej[0].(map[string]any)["code"] != "unknown_field" ||
		rej[1].(map[string]any)["code"] != "unknown_field" {
		t.Fatalf("client identity rejected = %s", w.Body.String())
	}

	// Bad prompt id, undeclared question and undeclared form.
	badPrompt := e.record("feedback.shown", map[string]any{
		"form": "post_match", "version": 1, "prompt_id": "short",
	})
	badQuestion := e.record("feedback.submitted", map[string]any{
		"form": "post_match", "version": 1, "answers": map[string]any{"bogus": 1},
	})
	badForm := e.record("feedback.submitted", map[string]any{
		"form": "missing", "version": 1, "answers": map[string]any{"fun": 4},
	})
	w = e.post(e.batch(badPrompt, badQuestion, badForm), nil)
	out = decodeBody(t, w)
	rej = out["rejected"].([]any)
	if len(rej) != 3 ||
		rej[0].(map[string]any)["code"] != "bad_prompt_id" ||
		rej[1].(map[string]any)["code"] != "undeclared_question" ||
		rej[2].(map[string]any)["code"] != "undeclared_form" {
		t.Fatalf("validation codes = %s", w.Body.String())
	}
}

func TestFeedbackUnknownServerStoredAsClient(t *testing.T) {
	e := newEnv(t, Config{})
	e.registerFeedbackForm(testFeedbackForm(1))
	record := e.record("feedback.submitted", map[string]any{
		"form":    "post_match",
		"version": 1,
		"answers": map[string]any{"fun": 3},
	}, func(r *map[string]any) {
		(*r)["server_id"] = "ghost"
	})
	w := e.post(e.batch(record), nil)
	if w.Code != http.StatusAccepted {
		t.Fatalf("feedback with unknown server = %d %s", w.Code, w.Body.String())
	}
	if n := e.count(`SELECT count(*) FROM feedback_responses WHERE game_id='minimal-game' AND server_id='client'`); n != 1 {
		t.Fatalf("feedback stored under client = %d", n)
	}
}

func TestFeedbackWithoutClientConsentAndNoManifest(t *testing.T) {
	e := newEnv(t, Config{})

	raw := minimalManifest(t)
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	delete(doc, "client")
	doc["game_id"] = "no-client"
	body, _ := json.Marshal(doc)
	e.addGame("no-client", body)
	e.game = "no-client"
	e.registerFeedbackForm(testFeedbackForm(1))

	submitted := e.record("feedback.submitted", map[string]any{
		"form": "post_match", "version": 1, "answers": map[string]any{"fun": 4},
	})
	shown := e.record("feedback.shown", map[string]any{
		"form": "post_match", "version": 1, "prompt_id": "dddddddddddddddddddddddddddddddd",
	})
	w := e.post(e.batch(submitted, shown), nil)
	if w.Code != http.StatusOK {
		t.Fatalf("no consent = %d %s", w.Code, w.Body.String())
	}
	out := decodeBody(t, w)
	if int(out["accepted"].(float64)) != 1 {
		t.Fatalf("accepted = %v", out["accepted"])
	}
	rej := out["rejected"].([]any)
	if len(rej) != 1 || rej[0].(map[string]any)["code"] != "analytics_unavailable" {
		t.Fatalf("shown without consent = %v", rej)
	}
	if n := e.count(`SELECT count(*) FROM feedback_responses WHERE game_id='no-client'`); n != 1 {
		t.Fatalf("responses = %d", n)
	}

	// No manifest loaded, but the form is registered.
	if err := e.st.UpsertGame(context.Background(), "no-manifest", "Test", e.now.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	e.game = "no-manifest"
	e.registerFeedbackForm(testFeedbackForm(1))
	submitted = e.record("feedback.submitted", map[string]any{
		"form": "post_match", "version": 1, "answers": map[string]any{"fun": 3},
	})
	w = e.post(e.batch(submitted), nil)
	if w.Code != http.StatusAccepted {
		t.Fatalf("no manifest = %d %s", w.Code, w.Body.String())
	}
	if n := e.count(`SELECT count(*) FROM feedback_responses WHERE game_id='no-manifest'`); n != 1 {
		t.Fatalf("no-manifest responses = %d", n)
	}
}

func TestFeedbackOlderRegisteredVersion(t *testing.T) {
	e := newEnv(t, Config{})
	raw := minimalManifest(t)
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	doc["game_id"] = "fb-old-version"
	doc["feedback"] = []any{testFeedbackForm(2)}
	body, _ := json.Marshal(doc)
	e.addGame("fb-old-version", body)
	e.game = "fb-old-version"
	e.registerFeedbackForm(testFeedbackForm(1))
	e.registerFeedbackForm(testFeedbackForm(2))

	old := e.record("feedback.submitted", map[string]any{
		"form": "post_match", "version": 1, "answers": map[string]any{"fun": 4},
	})
	missing := e.record("feedback.submitted", map[string]any{
		"form": "post_match", "version": 3, "answers": map[string]any{"fun": 4},
	})
	w := e.post(e.batch(old, missing), nil)
	if w.Code != http.StatusOK {
		t.Fatalf("old version = %d %s", w.Code, w.Body.String())
	}
	out := decodeBody(t, w)
	if int(out["accepted"].(float64)) != 1 {
		t.Fatalf("accepted = %v", out["accepted"])
	}
	rej := out["rejected"].([]any)
	if len(rej) != 1 || rej[0].(map[string]any)["code"] != "undeclared_form" {
		t.Fatalf("missing version = %v", rej)
	}
	if n := e.count(`SELECT count(*) FROM feedback_responses WHERE game_id='fb-old-version' AND form_version=1`); n != 1 {
		t.Fatalf("old version rows = %d", n)
	}
}

func TestFeedbackAnonymous(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, Config{})
	form := testFeedbackForm(1)
	form.Anonymous = true
	e.registerFeedbackForm(form)

	install := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	modCtx := func(r *map[string]any) {
		c := (*r)["context"].(map[string]any)
		c["install_id"] = install
		c["app_run_id"] = "11111111111111111111111111111111"
		c["room_id"] = "r_room"
		c["match_id"] = "m_match"
		c["round"] = 1
	}
	submitted := e.record("feedback.submitted", map[string]any{
		"form": "post_match", "version": 1, "answers": map[string]any{"fun": 4, "comment": "secret"},
		"activity": "gather", "prompt_id": "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee",
	}, modCtx)
	shown := e.record("feedback.shown", map[string]any{
		"form": "post_match", "version": 1, "prompt_id": "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee",
	}, modCtx)
	w := e.post(e.batch(submitted, shown), nil)
	if w.Code != http.StatusAccepted {
		t.Fatalf("anonymous = %d %s", w.Code, w.Body.String())
	}
	var runID, installID, playerRef, roomID, matchID, activity, promptID, serverID, release, platform string
	var round sql.NullInt64
	var occurredAt, receivedAt int64
	if err := e.st.ReadDB().QueryRowContext(ctx, `
		SELECT run_id, install_id, player_ref, room_id, match_id, round, activity, prompt_id,
		       server_id, release, platform, occurred_at, received_at
		FROM feedback_responses WHERE game_id='minimal-game'`).
		Scan(&runID, &installID, &playerRef, &roomID, &matchID, &round, &activity, &promptID,
			&serverID, &release, &platform, &occurredAt, &receivedAt); err != nil {
		t.Fatal(err)
	}
	if runID != "" || installID != "" || playerRef != "" || roomID != "" || matchID != "" || round.Valid {
		t.Fatalf("anonymous response still linked: run=%q install=%q player=%q room=%q match=%q round=%v",
			runID, installID, playerRef, roomID, matchID, round)
	}
	if activity != "gather" || promptID != "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee" ||
		serverID != "client" || release != "0.1.0" || platform != "linux" {
		t.Fatalf("anonymous context changed: activity=%q prompt=%q server=%q release=%q platform=%q",
			activity, promptID, serverID, release, platform)
	}
	const hourMS = int64(60 * 60 * 1000)
	if occurredAt%hourMS != 0 || receivedAt%hourMS != 0 {
		t.Fatalf("anonymous timestamps not floored: %d %d", occurredAt, receivedAt)
	}
	if err := e.st.ReadDB().QueryRowContext(ctx, `
		SELECT install_id, run_id, player_ref, room_id, match_id FROM feedback_prompts WHERE game_id='minimal-game'`).
		Scan(&installID, &runID, &playerRef, &roomID, &matchID); err != nil {
		t.Fatal(err)
	}
	if installID != "" || runID != "" || playerRef != "" || roomID != "" || matchID != "" {
		t.Fatalf("anonymous prompt still linked: install=%q run=%q player=%q room=%q match=%q",
			installID, runID, playerRef, roomID, matchID)
	}
}

func TestFeedbackDeleteInstall(t *testing.T) {
	e := newEnv(t, Config{})
	e.registerFeedbackForm(testFeedbackForm(1))
	installA := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	installB := "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	withInstall := func(install string) func(*map[string]any) {
		return func(r *map[string]any) {
			c := (*r)["context"].(map[string]any)
			c["install_id"] = install
		}
	}
	recA := []map[string]any{
		e.record("feedback.submitted", map[string]any{
			"form": "post_match", "version": 1, "answers": map[string]any{"fun": 4, "comment": "from A"},
		}, withInstall(installA)),
		e.record("feedback.shown", map[string]any{
			"form": "post_match", "version": 1, "prompt_id": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		}, withInstall(installA)),
	}
	recB := []map[string]any{
		e.record("feedback.submitted", map[string]any{
			"form": "post_match", "version": 1, "answers": map[string]any{"fun": 2, "comment": "from B"},
		}, withInstall(installB)),
		e.record("feedback.shown", map[string]any{
			"form": "post_match", "version": 1, "prompt_id": "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		}, withInstall(installB)),
	}
	if w := e.post(e.batch(append(recA, recB...)...), nil); w.Code != http.StatusAccepted {
		t.Fatalf("seed feedback = %d %s", w.Code, w.Body.String())
	}
	delBody := []byte(fmt.Sprintf(`{"schema":1,"op":"delete_install","game_id":"minimal-game","install_id":"%s"}`, installA))
	if w := e.post(delBody, nil); w.Code != http.StatusAccepted {
		t.Fatalf("delete install = %d %s", w.Code, w.Body.String())
	}
	if n := e.count(`SELECT count(*) FROM feedback_responses WHERE install_id=?`, installA); n != 0 {
		t.Fatalf("responses A = %d", n)
	}
	if n := e.count(`SELECT count(*) FROM feedback_prompts WHERE install_id=?`, installA); n != 0 {
		t.Fatalf("prompts A = %d", n)
	}
	if n := e.count(`SELECT count(*) FROM feedback_responses WHERE install_id=?`, installB); n != 1 {
		t.Fatalf("responses B = %d", n)
	}
	if n := e.count(`SELECT count(*) FROM feedback_prompts WHERE install_id=?`, installB); n != 1 {
		t.Fatalf("prompts B = %d", n)
	}
	if n := e.count(`SELECT count(*) FROM feedback_answers WHERE text='from A'`); n != 0 {
		t.Fatalf("answers A = %d", n)
	}
	if n := e.count(`SELECT count(*) FROM feedback_deleted WHERE game_id='minimal-game'`); n != 2 {
		t.Fatalf("tombstones = %d, want 2", n)
	}
	if n := e.count(`SELECT count(*) FROM agg_dirty WHERE game_id='minimal-game'`); n != 0 {
		t.Fatalf("agg_dirty marks = %d, want 0", n)
	}

	// Retrying the deleted batch cannot restore the rows.
	if w := e.post(e.batch(recA...), nil); w.Code != http.StatusAccepted {
		t.Fatalf("retry A = %d %s", w.Code, w.Body.String())
	}
	if n := e.count(`SELECT count(*) FROM feedback_responses WHERE install_id=?`, installA); n != 0 {
		t.Fatalf("responses A after retry = %d", n)
	}
	if n := e.count(`SELECT count(*) FROM feedback_prompts WHERE install_id=?`, installA); n != 0 {
		t.Fatalf("prompts A after retry = %d", n)
	}
	if n := e.count(`SELECT count(*) FROM feedback_answers WHERE text='from A'`); n != 0 {
		t.Fatalf("answers A after retry = %d", n)
	}
}

func TestFeedbackDeleteInstallPersistentByPlayerRef(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, Config{})
	raw := minimalManifest(t)
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	doc["game_id"] = "fb-persist"
	doc["player_identity"] = "persistent"
	body, _ := json.Marshal(doc)
	e.addGame("fb-persist", body)
	e.game = "fb-persist"
	install := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	otherInstall := "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	if err := e.st.EnsureClientServer(ctx, "fb-persist", e.now.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	responses := []store.FeedbackResponse{
		{FeedbackContext: store.FeedbackContext{
			GameID: "fb-persist", ServerID: "client", RecordID: "rec1", FormID: "post_match", FormVersion: 1,
			Source: "client", InstallID: otherInstall, PlayerRef: install, OccurredAt: 1, ReceivedAt: 1,
		}},
		{FeedbackContext: store.FeedbackContext{
			GameID: "fb-persist", ServerID: "client", RecordID: "rec2", FormID: "post_match", FormVersion: 1,
			Source: "client", InstallID: install, OccurredAt: 1, ReceivedAt: 1,
		}},
	}
	if _, err := e.st.InsertFeedbackResponses(ctx, responses); err != nil {
		t.Fatal(err)
	}
	prompts := []store.FeedbackPrompt{
		{FeedbackContext: store.FeedbackContext{
			GameID: "fb-persist", ServerID: "client", RecordID: "pr1", FormID: "post_match", FormVersion: 1,
			Source: "client", InstallID: otherInstall, PlayerRef: install, PromptID: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", OccurredAt: 1, ReceivedAt: 1,
		}},
	}
	if _, err := e.st.InsertFeedbackPrompts(ctx, prompts); err != nil {
		t.Fatal(err)
	}
	delBody := []byte(fmt.Sprintf(`{"schema":1,"op":"delete_install","game_id":"fb-persist","install_id":"%s"}`, install))
	if w := e.post(delBody, nil); w.Code != http.StatusAccepted {
		t.Fatalf("persistent delete = %d %s", w.Code, w.Body.String())
	}
	if n := e.count(`SELECT count(*) FROM feedback_responses WHERE game_id='fb-persist'`); n != 0 {
		t.Fatalf("persistent responses = %d", n)
	}
	if n := e.count(`SELECT count(*) FROM feedback_prompts WHERE game_id='fb-persist'`); n != 0 {
		t.Fatalf("persistent prompts = %d", n)
	}
	if n := e.count(`SELECT count(*) FROM feedback_deleted WHERE game_id='fb-persist'`); n != 3 {
		t.Fatalf("persistent tombstones = %d, want 3", n)
	}
}

func TestFeedbackLimiterErrorsAndHook(t *testing.T) {
	// Feedback submissions are limited to burst 20 per install.
	e := newEnv(t, Config{})
	e.registerFeedbackForm(testFeedbackForm(1))
	recs := make([]map[string]any, 0, 20)
	for i := 0; i < 20; i++ {
		recs = append(recs, e.record("feedback.submitted", map[string]any{
			"form": "post_match", "version": 1, "answers": map[string]any{"fun": 4},
		}))
	}
	if w := e.post(e.batch(recs...), nil); w.Code != http.StatusAccepted {
		t.Fatalf("20 feedback = %d %s", w.Code, w.Body.String())
	}
	oneMore := e.record("feedback.submitted", map[string]any{
		"form": "post_match", "version": 1, "answers": map[string]any{"fun": 4},
	})
	w := e.post(e.batch(oneMore), nil)
	if w.Code != http.StatusOK {
		t.Fatalf("limited = %d %s", w.Code, w.Body.String())
	}
	out := decodeBody(t, w)
	rej := out["rejected"].([]any)
	if len(rej) != 1 || rej[0].(map[string]any)["code"] != "feedback_limited" {
		t.Fatalf("limited rejection = %s", w.Body.String())
	}

	// A stored definition that does not parse is a server error.
	e2 := newEnv(t, Config{})
	e2.registerFeedbackForm(testFeedbackForm(1))
	if err := e2.st.WithTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(context.Background(),
			`UPDATE feedback_forms SET definition='not json' WHERE game_id='minimal-game' AND form_id='post_match' AND version=1`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	broken := e2.record("feedback.submitted", map[string]any{
		"form": "post_match", "version": 1, "answers": map[string]any{"fun": 4},
	})
	if w := e2.post(e2.batch(broken), nil); w.Code != http.StatusInternalServerError {
		t.Fatalf("parse error = %d %s", w.Code, w.Body.String())
	}

	// OnFeedback fires at most once per resolved server per batch, including
	// rows stored before an error ends the batch early.
	var calls []string
	e3 := newEnv(t, Config{OnFeedback: func(gameID, serverID string) {
		calls = append(calls, gameID+"/"+serverID)
	}})
	e3.registerFeedbackForm(testFeedbackForm(1))
	r1 := e3.record("feedback.submitted", map[string]any{
		"form": "post_match", "version": 1, "answers": map[string]any{"fun": 4},
	})
	r2 := e3.record("feedback.shown", map[string]any{
		"form": "post_match", "version": 1, "prompt_id": "ffffffffffffffffffffffffffffffff",
	})
	body := e3.batch(r1, r2)
	if w := e3.post(body, nil); w.Code != http.StatusAccepted {
		t.Fatalf("hook batch = %d %s", w.Code, w.Body.String())
	}
	if len(calls) != 1 || calls[0] != "minimal-game/client" {
		t.Fatalf("hook calls = %v", calls)
	}
	if w := e3.post(body, nil); w.Code != http.StatusAccepted {
		t.Fatalf("hook retry = %d %s", w.Code, w.Body.String())
	}
	if len(calls) != 1 {
		t.Fatalf("hook called again for retry: %v", calls)
	}
	// A validation error on a later record still reports the row stored before it.
	e3.registerFeedbackForm(testFeedbackForm(2))
	if err := e3.st.WithTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(context.Background(),
			`UPDATE feedback_forms SET definition='not json' WHERE game_id='minimal-game' AND form_id='post_match' AND version=2`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	good := e3.record("feedback.shown", map[string]any{
		"form": "post_match", "version": 1, "prompt_id": "abababababababababababababababab",
	})
	brokenV2 := e3.record("feedback.submitted", map[string]any{
		"form": "post_match", "version": 2, "answers": map[string]any{"fun": 4},
	})
	if w := e3.post(e3.batch(good, brokenV2), nil); w.Code != http.StatusInternalServerError {
		t.Fatalf("hook early error = %d %s", w.Code, w.Body.String())
	}
	if len(calls) != 2 || calls[1] != "minimal-game/client" {
		t.Fatalf("hook calls after early error = %v", calls)
	}
}

func TestCORS(t *testing.T) {
	e := newEnv(t, Config{WebOrigins: map[string][]string{"minimal-game": {"https://game.example"}}})
	// OPTIONS allowed
	req := httptest.NewRequest(http.MethodOptions, "/telemetry", nil)
	req.Header.Set("Origin", "https://game.example")
	w := httptest.NewRecorder()
	e.srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusNoContent {
		t.Fatalf("OPTIONS allowed = %d", w.Code)
	}
	if w.Header().Get("Access-Control-Allow-Origin") != "https://game.example" ||
		!strings.Contains(w.Header().Get("Vary"), "Origin") ||
		w.Header().Get("Access-Control-Allow-Headers") != "Content-Type" ||
		w.Header().Get("Access-Control-Allow-Methods") != "POST" {
		t.Fatalf("CORS headers = %v", w.Header())
	}
	// OPTIONS refused
	req = httptest.NewRequest(http.MethodOptions, "/telemetry", nil)
	req.Header.Set("Origin", "https://evil.example")
	w = httptest.NewRecorder()
	e.srv.Handler().ServeHTTP(w, req)
	if w.Code == http.StatusNoContent || w.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("OPTIONS refused = %d %v", w.Code, w.Header())
	}
	// POST allowed origin
	body := e.batch(e.record("run_start", map[string]any{}))
	w = e.post(body, map[string]string{"Origin": "https://game.example"})
	if w.Code != http.StatusAccepted || w.Header().Get("Access-Control-Allow-Origin") != "https://game.example" {
		t.Fatalf("POST allowed = %d %v", w.Code, w.Header())
	}
	// POST refused origin: processed but no CORS headers
	body = e.batch(e.record("run_start", map[string]any{}))
	w = e.post(body, map[string]string{"Origin": "https://evil.example"})
	if w.Code != http.StatusAccepted {
		t.Fatalf("POST refused = %d", w.Code)
	}
	if w.Header().Get("Access-Control-Allow-Origin") != "" || w.Header().Get("Access-Control-Allow-Headers") != "" {
		t.Fatalf("refused origin got CORS headers: %v", w.Header())
	}
	// No Origin: no CORS headers.
	body = e.batch(e.record("run_start", map[string]any{}))
	w = e.post(body, nil)
	if w.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("no-origin got CORS headers")
	}
}

func TestNoIPStoredOrLogged(t *testing.T) {
	var logBuf bytes.Buffer
	e := newEnv(t, Config{Logger: slog.New(slog.NewJSONHandler(&logBuf, nil))})
	ip := "203.0.113.9"
	body := e.batch(e.record("run_start", map[string]any{}))
	w := e.post(body, map[string]string{"X-Peekaboo-Client-IP": ip, "User-Agent": "agent-x", "Referer": "https://ref.example"})
	if w.Code != http.StatusAccepted {
		t.Fatalf("ingest = %d %s", w.Code, w.Body.String())
	}
	ctx := context.Background()
	var tables []string
	rows, err := e.st.ReadDB().QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type='table'`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, name)
	}
	rows.Close()
	for _, tbl := range tables {
		q := "SELECT * FROM " + tbl
		r, err := e.st.ReadDB().QueryContext(ctx, q)
		if err != nil {
			t.Fatalf("query %s: %v", tbl, err)
		}
		cols, _ := r.Columns()
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		for r.Next() {
			if err := r.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			line := fmt.Sprint(vals...)
			for _, needle := range []string{ip, "agent-x", "ref.example"} {
				if strings.Contains(line, needle) {
					t.Fatalf("sensitive value %q stored in %s: %s", needle, tbl, line)
				}
			}
		}
		r.Close()
	}
	if strings.Contains(logBuf.String(), ip) {
		t.Fatalf("IP logged: %s", logBuf.String())
	}
}

func TestRateLimitAndClientIPKey(t *testing.T) {
	// IP bucket: burst 2.
	e := newEnv(t, Config{PerIPBurst: 2, PerIPRate: 0.001, PerInstallBurst: 100, PerInstallRate: 100})
	b1 := e.batch(e.record("run_start", map[string]any{}))
	b2 := e.batch(e.record("run_start", map[string]any{}))
	b3 := e.batch(e.record("run_start", map[string]any{}))
	if w := e.post(b1, nil); w.Code != http.StatusAccepted {
		t.Fatalf("1st = %d", w.Code)
	}
	if w := e.post(b2, nil); w.Code != http.StatusAccepted {
		t.Fatalf("2nd = %d", w.Code)
	}
	w := e.post(b3, nil)
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("3rd = %d, want 429", w.Code)
	}
	if w.Header().Get("Retry-After") == "" {
		t.Fatalf("429 missing Retry-After")
	}

	// Per-install bucket: burst 1, high IP burst.
	e2 := newEnv(t, Config{PerIPBurst: 100, PerIPRate: 100, PerInstallBurst: 1, PerInstallRate: 0.001})
	inst1 := "cccccccccccccccccccccccccccccccc"
	inst2 := "dddddddddddddddddddddddddddddddd"
	mk := func(install string) []byte {
		return e2.batch(e2.record("run_start", map[string]any{}, func(r *map[string]any) {
			(*r)["context"].(map[string]any)["install_id"] = install
		}))
	}
	if w := e2.post(mk(inst1), nil); w.Code != http.StatusAccepted {
		t.Fatalf("install 1st = %d", w.Code)
	}
	if w := e2.post(mk(inst1), nil); w.Code != http.StatusTooManyRequests {
		t.Fatalf("install 2nd = %d, want 429", w.Code)
	}
	if w := e2.post(mk(inst2), nil); w.Code != http.StatusAccepted {
		t.Fatalf("other install = %d, want 202", w.Code)
	}

	// X-Peekaboo-Client-IP is trusted only from loopback.
	e3 := newEnv(t, Config{PerIPBurst: 1, PerIPRate: 0.001, PerInstallBurst: 100, PerInstallRate: 100})
	mkReq := func(remote, headerIP string) int {
		req := httptest.NewRequest(http.MethodPost, "/telemetry", bytes.NewReader(e3.batch(e3.record("run_start", map[string]any{}))))
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = remote
		req.Header.Set("X-Peekaboo-Client-IP", headerIP)
		rec := httptest.NewRecorder()
		e3.srv.Handler().ServeHTTP(rec, req)
		return rec.Code
	}
	if code := mkReq("127.0.0.1:1000", "198.51.100.1"); code != http.StatusAccepted {
		t.Fatalf("loopback first = %d", code)
	}
	if code := mkReq("127.0.0.1:1000", "198.51.100.2"); code != http.StatusAccepted {
		t.Fatalf("loopback different header ip = %d, want 202 (keyed per header)", code)
	}
	if code := mkReq("198.51.100.50:1000", "198.51.100.77"); code != http.StatusAccepted {
		t.Fatalf("non-loopback first = %d", code)
	}
	if code := mkReq("198.51.100.50:1000", "198.51.100.88"); code != http.StatusTooManyRequests {
		t.Fatalf("non-loopback second with different header = %d, want 429 (header ignored)", code)
	}

	// Bounded LRU: many distinct keys never exceed MaxKeys.
	e4 := newEnv(t, Config{PerIPBurst: 100, PerIPRate: 100, PerInstallBurst: 100, PerInstallRate: 100, MaxKeys: 5})
	for i := 0; i < 30; i++ {
		body := e4.batch(e4.record("run_start", map[string]any{}))
		req := httptest.NewRequest(http.MethodPost, "/telemetry", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = "127.0.0.1:1000"
		req.Header.Set("X-Peekaboo-Client-IP", fmt.Sprintf("192.0.2.%d", i+1))
		rec := httptest.NewRecorder()
		e4.srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("lru request %d = %d", i, rec.Code)
		}
	}
	if n := e4.srv.limiter.ll.Len(); n > 5 {
		t.Fatalf("limiter map grew to %d, want <= 5", n)
	}
}

func TestDeviceSnapshotValidation(t *testing.T) {
	e := newEnv(t, Config{PerIPBurst: 1000, PerIPRate: 1000, PerInstallBurst: 1000, PerInstallRate: 1000})
	check := func(name string, data map[string]any, wantCode string) {
		t.Helper()
		w := e.post(e.batch(e.record("device_snapshot", data)), nil)
		if wantCode == "" {
			if w.Code != http.StatusAccepted {
				t.Fatalf("%s: accepted = %d %s", name, w.Code, w.Body.String())
			}
			return
		}
		if w.Code != http.StatusOK {
			t.Fatalf("%s: rejected status = %d %s", name, w.Code, w.Body.String())
		}
		out := decodeBody(t, w)
		rej, _ := out["rejected"].([]any)
		if len(rej) != 1 || rej[0].(map[string]any)["code"] != wantCode {
			t.Fatalf("%s: rejected = %v, want %s", name, out["rejected"], wantCode)
		}
	}

	// Empty object and all fields present are accepted.
	check("empty", map[string]any{}, "")
	check("all fields", map[string]any{
		"os_version": "Linux 6.1", "device_model": "Desktop", "cpu_name": "Example CPU",
		"gpu_name": "Example GPU", "gpu_vendor": "Example Vendor", "graphics_api_version": "1.3.280",
		"ram_bucket": "16-32GB", "gpu_type": "discrete", "graphics_api": "vulkan",
		"renderer": "forward_plus", "vsync": "enabled", "cpu_cores": 8,
		"screen_w": 1920, "screen_h": 1080, "window_w": 1280, "window_h": 720,
		"screen_dpi": 96, "refresh_hz": 60, "screen_scale": 1.0,
	}, "")

	// Unknown key is rejected.
	check("unknown field", map[string]any{"bogus": "x"}, "unknown_field")

	// Strings: <= 256 bytes.
	for _, key := range []string{
		"os_version", "device_model", "cpu_name", "gpu_name", "gpu_vendor", "graphics_api_version",
	} {
		check(key+" good", map[string]any{key: "x"}, "")
		check(key+" long", map[string]any{key: strings.Repeat("x", MaxStringBytes+1)}, "string_too_long")
		check(key+" wrong type", map[string]any{key: 1}, "bad_type")
	}

	// Enums.
	enums := map[string][]string{
		"ram_bucket":   {"<4GB", "4-8GB", "8-16GB", "16-32GB", "32GB+"},
		"gpu_type":     {"integrated", "discrete", "virtual", "cpu", "other"},
		"graphics_api": {"vulkan", "d3d12", "metal", "opengl3", "other"},
		"renderer":     {"forward_plus", "mobile", "gl_compatibility"},
		"vsync":        {"disabled", "enabled", "adaptive", "mailbox"},
	}
	for key, values := range enums {
		for _, v := range values {
			check(key+" "+v, map[string]any{key: v}, "")
		}
		check(key+" invalid", map[string]any{key: "bogus"}, "bad_type")
		check(key+" wrong type", map[string]any{key: 1}, "bad_type")
	}

	// Integers with bounds.
	ints := []struct {
		key      string
		min, max int64
	}{
		{"cpu_cores", 1, 1024},
		{"screen_w", 1, 65536},
		{"screen_h", 1, 65536},
		{"window_w", 1, 65536},
		{"window_h", 1, 65536},
		{"screen_dpi", 1, 10000},
		{"refresh_hz", 1, 10000},
	}
	for _, tc := range ints {
		check(tc.key+" min", map[string]any{tc.key: tc.min}, "")
		check(tc.key+" max", map[string]any{tc.key: tc.max}, "")
		check(tc.key+" too low", map[string]any{tc.key: tc.min - 1}, "bad_type")
		check(tc.key+" too high", map[string]any{tc.key: tc.max + 1}, "bad_type")
		check(tc.key+" wrong type", map[string]any{tc.key: "1"}, "bad_type")
	}

	// Float screen_scale in (0, 10].
	check("scale good", map[string]any{"screen_scale": 1.5}, "")
	check("scale max", map[string]any{"screen_scale": 10.0}, "")
	check("scale zero", map[string]any{"screen_scale": 0.0}, "bad_type")
	check("scale negative", map[string]any{"screen_scale": -1.0}, "bad_type")
	check("scale too high", map[string]any{"screen_scale": 10.1}, "bad_type")
	check("scale wrong type", map[string]any{"screen_scale": "1.5"}, "bad_type")
}

func TestDeviceSnapshotStorageAndDelete(t *testing.T) {
	e := newEnv(t, Config{})
	ctx := context.Background()
	install := "0123456789abcdef0123456789abcdef"
	t0 := e.now.UnixMilli()

	older := e.record("device_snapshot", map[string]any{
		"gpu_name": "Old GPU", "os_version": "Old OS",
	})
	older["time"] = t0 - 2000
	newer := e.record("device_snapshot", map[string]any{
		"gpu_name": "New GPU", "os_version": "New OS",
	})
	newer["time"] = t0 - 1000
	w := e.post(e.batch(older, newer), nil)
	if w.Code != http.StatusAccepted {
		t.Fatalf("snapshots = %d %s", w.Code, w.Body.String())
	}

	var recordID, payload string
	var reported int64
	if err := e.st.ReadDB().QueryRowContext(ctx, `
		SELECT record_id, reported_at, payload FROM client_devices
		WHERE game_id = 'minimal-game' AND install_id = ?`, install).
		Scan(&recordID, &reported, &payload); err != nil {
		t.Fatal(err)
	}
	if recordID != newer["record_id"].(string) || reported != t0-1000 ||
		!strings.Contains(payload, "New GPU") || !strings.Contains(payload, "New OS") {
		t.Fatalf("stored device = record %q reported %d payload %s", recordID, reported, payload)
	}

	// An older snapshot arriving later is ignored.
	lateOld := e.record("device_snapshot", map[string]any{"gpu_name": "Late Old GPU"})
	lateOld["time"] = t0 - 3000
	if w := e.post(e.batch(lateOld), nil); w.Code != http.StatusAccepted {
		t.Fatalf("late old snapshot = %d %s", w.Code, w.Body.String())
	}
	if err := e.st.ReadDB().QueryRowContext(ctx, `
		SELECT record_id, payload FROM client_devices
		WHERE game_id = 'minimal-game' AND install_id = ?`, install).
		Scan(&recordID, &payload); err != nil {
		t.Fatal(err)
	}
	if recordID != newer["record_id"].(string) || !strings.Contains(payload, "New GPU") {
		t.Fatalf("after older snapshot = %q %s", recordID, payload)
	}

	// No events row is written for the snapshot.
	var n int
	if err := e.st.ReadDB().QueryRowContext(ctx, `
		SELECT count(*) FROM events WHERE game_id = 'minimal-game' AND name = 'client.device_snapshot'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("snapshot events = %d, %v", n, err)
	}

	// delete_install removes the device row.
	delBody := []byte(fmt.Sprintf(`{"schema":1,"op":"delete_install","game_id":"minimal-game","install_id":"%s"}`, install))
	w = e.post(delBody, nil)
	if w.Code != http.StatusAccepted {
		t.Fatalf("delete install = %d %s", w.Code, w.Body.String())
	}
	if err := e.st.ReadDB().QueryRowContext(ctx, `
		SELECT count(*) FROM client_devices WHERE game_id = 'minimal-game' AND install_id = ?`, install).Scan(&n); err != nil || n != 0 {
		t.Fatalf("client_devices after delete = %d, %v", n, err)
	}
}
