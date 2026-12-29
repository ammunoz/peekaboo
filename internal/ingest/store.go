package ingest

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/ammunoz/peekaboo/internal/crash"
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

func (s *Server) storeRecord(ctx context.Context, game *store.Game, m *manifest.Manifest, v *validatedRecord, nowMS int64) error {
	gameID := game.GameID
	serverID, err := s.resolveServer(ctx, gameID, v.ServerID, nowMS)
	if err != nil {
		return err
	}
	runID := v.Ctx.AppRunID
	switch v.Type {
	case "run_start":
		return s.st.StartClientRun(ctx, store.Run{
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
		return s.st.EndRun(ctx, gameID, serverID, runID, v.Time, "stopped", true)
	case "unclean_exit":
		prev, _ := reqString(v.DataObj, "previous_app_run_id", MaxStringBytes)
		if prev != "" {
			if err := s.st.EndRun(ctx, gameID, serverID, prev, v.Time, "crashed", false); err != nil {
				return err
			}
		}
		return s.storeClientError(ctx, gameID, serverID, v, prev, nowMS)
	case "error":
		return s.storeClientError(ctx, gameID, serverID, v, runID, nowMS)
	case "frame_rate":
		p50, _ := reqFloat(v.DataObj, "fps_p50")
		p95, _ := reqFloat(v.DataObj, "fps_p95")
		worst, _ := reqFloat(v.DataObj, "worst_frame_ms")
		samples := []store.Sample{
			{RunID: runID, Metric: "client.frame_rate.p50", TS: v.Time, Value: p50},
			{RunID: runID, Metric: "client.frame_rate.p95", TS: v.Time, Value: p95},
			{RunID: runID, Metric: "client.frame_rate.worst_frame_ms", TS: v.Time, Value: worst},
		}
		return s.st.InsertClientSamples(ctx, gameID, serverID, v.RecordID, samples)
	case "load_time":
		stage, _ := reqString(v.DataObj, "stage", MaxStringBytes)
		ms, _ := reqInt(v.DataObj, "ms")
		return s.st.InsertClientSamples(ctx, gameID, serverID, v.RecordID, []store.Sample{
			{RunID: runID, Metric: "client.load_time." + stage, TS: v.Time, Value: float64(ms)},
		})
	case "device_info":
		seen, err := s.st.HasDeviceInfoEvent(ctx, gameID, v.Ctx.InstallID)
		if err != nil {
			return err
		}
		if seen {
			return nil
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
		return err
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
		return err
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
			return err
		}
	}
	return nil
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
