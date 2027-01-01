package ingest

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/ammunoz/peekaboo/internal/crash"
	"github.com/ammunoz/peekaboo/internal/feedback"
	"github.com/ammunoz/peekaboo/internal/manifest"
	"github.com/ammunoz/peekaboo/internal/store"
)

func (s *Server) resolveServer(ctx context.Context, gameID, want string, nowMS int64) (string, error) {
	if want != "client" {
		if _, err := s.st.GetServer(ctx, gameID, want); err == nil {
			return want, nil
		} else if !errors.Is(err, store.ErrNotFound) {
			return "", err
		}
	}
	if err := s.st.EnsureClientServer(ctx, gameID, nowMS); err != nil {
		return "", err
	}
	return "client", nil
}

func (s *Server) batchFormLookup(ctx context.Context, gameID string) formLookup {
	type key struct {
		id      string
		version int
	}
	type result struct {
		form *manifest.FeedbackForm
		err  error
	}
	cache := map[key]result{}
	return func(id string, version int) (*manifest.FeedbackForm, error) {
		if s.st == nil {
			return nil, nil
		}
		k := key{id, version}
		if r, ok := cache[k]; ok {
			return r.form, r.err
		}
		row, err := s.st.GetFeedbackForm(ctx, gameID, id, version)
		if errors.Is(err, store.ErrNotFound) {
			cache[k] = result{}
			return nil, nil
		}
		if err != nil {
			cache[k] = result{err: err}
			return nil, err
		}
		f, err := feedback.ParseForm(row.Definition)
		if err != nil {
			cache[k] = result{err: err}
			return nil, err
		}
		cache[k] = result{form: f}
		return f, nil
	}
}

func (s *Server) storeRecord(ctx context.Context, game *store.Game, m *manifest.Manifest, v *validatedRecord, nowMS int64) (bool, string, error) {
	gameID := game.GameID
	serverID, err := s.resolveServer(ctx, gameID, v.ServerID, nowMS)
	if err != nil {
		return false, "", err
	}
	if v.Class == "diagnostics" {
		if err := s.st.TouchInstall(ctx, store.InstallTouch{
			GameID:    gameID,
			InstallID: v.Ctx.InstallID,
			Platform:  v.Ctx.Platform,
			Release:   v.Ctx.GameVersion,
			At:        v.Time,
		}); err != nil {
			return false, "", err
		}
	}
	runID := v.Ctx.AppRunID
	switch v.Type {
	case "feedback.submitted", "feedback.shown":
		n, err := s.storeFeedback(ctx, gameID, serverID, m, v, nowMS)
		if err != nil {
			return false, "", err
		}
		return n > 0, serverID, nil
	case "run_start":
		return false, "", s.st.StartClientRun(ctx, store.Run{
			GameID:       gameID,
			ServerID:     serverID,
			RunID:        runID,
			Kind:         "client",
			AppVersion:   v.Ctx.GameVersion,
			Platform:     v.Ctx.Platform,
			ManifestHash: game.CurrentManifestHash,
			InstallID:    v.Ctx.InstallID,
			StartedAt:    v.Time,
		})
	case "run_end":
		reason, _ := reqString(v.DataObj, "reason", MaxStringBytes)
		_ = reason
		return false, "", s.st.EndRun(ctx, gameID, serverID, runID, v.Time, "stopped", true)
	case "unclean_exit":
		prev, _ := reqString(v.DataObj, "previous_app_run_id", MaxStringBytes)
		if prev != "" {
			if err := s.st.EndRun(ctx, gameID, serverID, prev, v.Time, "crashed", false); err != nil {
				return false, "", err
			}
		}
		return false, "", s.storeClientError(ctx, gameID, serverID, v, prev, nowMS)
	case "error":
		return false, "", s.storeClientError(ctx, gameID, serverID, v, runID, nowMS)
	case "frame_rate":
		p50, _ := reqFloat(v.DataObj, "fps_p50")
		p95, _ := reqFloat(v.DataObj, "fps_p95")
		worst, _ := reqFloat(v.DataObj, "worst_frame_ms")
		samples := []store.Sample{
			{RunID: runID, Metric: "client.frame_rate.p50", TS: v.Time, Value: p50},
			{RunID: runID, Metric: "client.frame_rate.p95", TS: v.Time, Value: p95},
			{RunID: runID, Metric: "client.frame_rate.worst_frame_ms", TS: v.Time, Value: worst},
		}
		return false, "", s.st.InsertClientSamples(ctx, gameID, serverID, v.RecordID, samples)
	case "load_time":
		stage, _ := reqString(v.DataObj, "stage", MaxStringBytes)
		ms, _ := reqInt(v.DataObj, "ms")
		return false, "", s.st.InsertClientSamples(ctx, gameID, serverID, v.RecordID, []store.Sample{
			{RunID: runID, Metric: "client.load_time." + stage, TS: v.Time, Value: float64(ms)},
		})
	case "device_info":
		seen, err := s.st.HasDeviceInfoEvent(ctx, gameID, v.Ctx.InstallID)
		if err != nil {
			return false, "", err
		}
		if seen {
			return false, "", nil
		}
		payload := buildEventPayload("device_info", v.Data, v, nil)
		_, err = s.st.InsertEvents(ctx, gameID, serverID, []store.Event{{
			RecordID:   v.RecordID,
			RunID:      runID,
			OccurredAt: v.Time,
			ReceivedAt: nowMS,
			Name:       "client.device_info",
			Version:    1,
			RoomID:     derefString(v.Ctx.RoomID),
			MatchID:    derefString(v.Ctx.MatchID),
			Round:      v.Ctx.Round,
			Release:    v.Ctx.GameVersion,
			Platform:   v.Ctx.Platform,
			Payload:    payload,
		}})
		return false, "", err
	case "device_snapshot":
		return false, "", s.st.UpsertClientDevice(ctx, store.ClientDevice{
			GameID:     gameID,
			InstallID:  v.Ctx.InstallID,
			RecordID:   v.RecordID,
			ReportedAt: v.Time,
			Payload:    string(v.Data),
		})
	case "screen_view", "funnel_step":
		name := "client." + v.Type
		payload := buildEventPayload(v.Type, v.Data, v, nil)
		_, err := s.st.InsertEvents(ctx, gameID, serverID, []store.Event{{
			RecordID:   v.RecordID,
			RunID:      runID,
			OccurredAt: v.Time,
			ReceivedAt: nowMS,
			Name:       name,
			Version:    1,
			RoomID:     derefString(v.Ctx.RoomID),
			MatchID:    derefString(v.Ctx.MatchID),
			Round:      v.Ctx.Round,
			Release:    v.Ctx.GameVersion,
			Platform:   v.Ctx.Platform,
			Payload:    payload,
		}})
		return false, "", err
	default:
		if strings.HasPrefix(v.Type, "game.") {
			payload := buildEventPayload(v.Type, v.Data, v, nil)
			ver := v.Version
			if ver <= 0 {
				ver = 1
			}
			_, err := s.st.InsertEvents(ctx, gameID, serverID, []store.Event{{
				RecordID:   v.RecordID,
				RunID:      runID,
				OccurredAt: v.Time,
				ReceivedAt: nowMS,
				Name:       v.Type,
				Version:    ver,
				RoomID:     derefString(v.Ctx.RoomID),
				MatchID:    derefString(v.Ctx.MatchID),
				Round:      v.Ctx.Round,
				Release:    v.Ctx.GameVersion,
				Platform:   v.Ctx.Platform,
				Payload:    payload,
			}})
			return false, "", err
		}
	}
	return false, "", nil
}

func (s *Server) storeFeedback(ctx context.Context, gameID, serverID string, m *manifest.Manifest, v *validatedRecord, nowMS int64) (int, error) {
	fb := v.Feedback
	if fb == nil || fb.Form == nil {
		return 0, errors.New("ingest: missing feedback data")
	}
	fc := store.FeedbackContext{
		GameID:      gameID,
		ServerID:    serverID,
		RecordID:    v.RecordID,
		FormID:      fb.Form.ID,
		FormVersion: fb.Form.Version,
		Source:      "client",
		RunID:       v.Ctx.AppRunID,
		InstallID:   v.Ctx.InstallID,
		RoomID:      derefString(v.Ctx.RoomID),
		MatchID:     derefString(v.Ctx.MatchID),
		Round:       v.Ctx.Round,
		Release:     v.Ctx.GameVersion,
		Platform:    v.Ctx.Platform,
		PromptID:    fb.PromptID,
		OccurredAt:  v.Time,
		ReceivedAt:  nowMS,
	}
	if matchID := derefString(v.Ctx.MatchID); matchID != "" && v.Ctx.Round != nil {
		activity, err := s.st.FeedbackRoundActivity(ctx, gameID, serverID, matchID, *v.Ctx.Round)
		if err != nil {
			return 0, err
		}
		fc.Activity = activity
	}
	if fc.Activity == "" && fb.Activity != "" && activityDeclared(m, fb.Activity) {
		fc.Activity = fb.Activity
	}
	if m != nil && m.PlayerIdentity == "persistent" {
		known, err := s.st.FeedbackPlayerKnown(ctx, gameID, v.Ctx.InstallID)
		if err != nil {
			return 0, err
		}
		if known {
			fc.PlayerRef = v.Ctx.InstallID
		}
	}
	if fb.Form.Anonymous {
		feedback.Anonymize(&fc)
	}
	switch v.Type {
	case "feedback.submitted":
		return s.st.InsertFeedbackResponses(ctx, []store.FeedbackResponse{{
			FeedbackContext: fc,
			HasComment:      fb.HasComment,
			Answers:         fb.Answers,
		}})
	case "feedback.shown":
		return s.st.InsertFeedbackPrompts(ctx, []store.FeedbackPrompt{{FeedbackContext: fc}})
	}
	return 0, nil
}

func activityDeclared(m *manifest.Manifest, id string) bool {
	if m == nil || id == "" {
		return false
	}
	for _, a := range m.Activities {
		if a.ID == id {
			return true
		}
	}
	return false
}

func (s *Server) storeClientError(ctx context.Context, gameID, serverID string, v *validatedRecord, runID string, nowMS int64) error {
	var kind, message, fn, file, clientFP string
	var line int64
	var occurrences int64 = 1
	var stack []string
	var breadcrumbs json.RawMessage
	detail := map[string]any{
		"room_id":  nullableString(v.Ctx.RoomID),
		"match_id": nullableString(v.Ctx.MatchID),
		"round":    nullableInt(v.Ctx.Round),
	}
	var fp string
	var title string
	if v.Type == "error" {
		kind, _ = reqString(v.DataObj, "kind", MaxStringBytes)
		message, _ = reqString(v.DataObj, "message", MaxMessageBytes)
		fn, _ = reqString(v.DataObj, "function", MaxStringBytes)
		file, _ = reqString(v.DataObj, "file", MaxStringBytes)
		line, _ = reqInt(v.DataObj, "line")
		clientFP, _ = reqString(v.DataObj, "fingerprint", MaxStringBytes)
		occurrences, _ = reqInt(v.DataObj, "occurrences")
		var rawStack []string
		_ = json.Unmarshal(v.DataObj["stack"], &rawStack)
		stack = rawStack
		breadcrumbs = v.DataObj["breadcrumbs"]
		frames := stack
		if len(frames) == 0 && (fn != "" || file != "") {
			frames = []string{strings.TrimSpace(fn + " " + file)}
		}
		fp = crash.Fingerprint("client", kind, frames, message)
		title = crash.Title(kind, message)
		detail["kind"] = kind
		detail["message"] = message
		detail["function"] = fn
		detail["file"] = file
		detail["line"] = line
		detail["fingerprint"] = clientFP
		detail["occurrences"] = occurrences
		detail["stack"] = stack
		detail["breadcrumbs"] = json.RawMessage(breadcrumbs)
	} else {
		kind = "unclean_exit"
		lastScreen, _ := reqString(v.DataObj, "last_screen", MaxStringBytes)
		prev, _ := reqString(v.DataObj, "previous_app_run_id", MaxStringBytes)
		breadcrumbs = v.DataObj["breadcrumbs"]
		var bcs any
		_ = json.Unmarshal(breadcrumbs, &bcs)
		fp = crash.Fingerprint("client", "unclean_exit", nil, "")
		title = "unclean_exit"
		message = lastScreen
		detail["last_screen"] = lastScreen
		detail["previous_app_run_id"] = prev
		detail["breadcrumbs"] = bcs
	}
	detailRaw, err := json.Marshal(detail)
	if err != nil {
		return err
	}
	sampleRaw, err := json.Marshal(map[string]any{
		"type":        v.Type,
		"kind":        kind,
		"message":     message,
		"function":    fn,
		"file":        file,
		"line":        line,
		"stack":       stack,
		"breadcrumbs": json.RawMessage(breadcrumbs),
		"room_id":     nullableString(v.Ctx.RoomID),
		"match_id":    nullableString(v.Ctx.MatchID),
		"round":       nullableInt(v.Ctx.Round),
	})
	if err != nil {
		return err
	}
	_, err = s.st.InsertClientError(ctx, store.ClientErrorInput{
		RecordID:    v.RecordID,
		GameID:      gameID,
		ServerID:    serverID,
		Scope:       "client",
		Fingerprint: fp,
		Title:       title,
		FirstSeen:   v.Time,
		LastSeen:    v.Time,
		Count:       occurrences,
		Sample:      string(sampleRaw),
		RunID:       runID,
		At:          v.Time,
		ReceivedAt:  nowMS,
		Release:     v.Ctx.GameVersion,
		Platform:    v.Ctx.Platform,
		InstallID:   v.Ctx.InstallID,
		Detail:      string(detailRaw),
	})
	return err
}

func buildEventPayload(name string, data json.RawMessage, v *validatedRecord, extra map[string]any) string {
	m := map[string]any{
		"name":         name,
		"props":        data,
		"install_id":   v.Ctx.InstallID,
		"room_id":      nullableString(v.Ctx.RoomID),
		"match_id":     nullableString(v.Ctx.MatchID),
		"round":        nullableInt(v.Ctx.Round),
		"game_version": v.Ctx.GameVersion,
		"platform":     v.Ctx.Platform,
	}
	for k, val := range extra {
		m[k] = val
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return "{}"
	}
	return string(raw)
}

func derefString(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func nullableString(p *string) any {
	if p == nil {
		return nil
	}
	return *p
}

func nullableInt(p *int) any {
	if p == nil {
		return nil
	}
	return *p
}
