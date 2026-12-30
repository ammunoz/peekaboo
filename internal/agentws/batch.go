package agentws

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/ammunoz/peekaboo/internal/crash"
	"github.com/ammunoz/peekaboo/internal/hub"
	"github.com/ammunoz/peekaboo/internal/manifest"
	"github.com/ammunoz/peekaboo/internal/store"
)

func (c *connection) handleBatch(env *Envelope) {
	var body BatchBody
	if err := json.Unmarshal(env.Body, &body); err != nil {
		_ = c.sendError("invalid_batch", "invalid batch body: "+err.Error(), false, "")
		return
	}
	if c.hello == nil || !c.declared {
		ack := BatchAckBody{
			BatchID:  body.BatchID,
			Seq:      body.Seq,
			Accepted: false,
			Counts:   emptyCounts(),
			Rejects:  []Reject{{Path: "", Code: "not_declared"}},
		}
		_ = c.writeEnvelope(c.ctx, "batch_ack", ack)
		return
	}

	validBatchID := opaqueIDRe.MatchString(body.BatchID)
	if validBatchID {
		if stored, found, err := c.lookupBatch(body.BatchID); err == nil && found {
			_ = c.writeEnvelope(c.ctx, "batch_ack", json.RawMessage(stored))
			return
		}
	}

	// Whole-batch validation.
	var wholeReject *Reject
	switch {
	case !validBatchID:
		wholeReject = &Reject{Path: "batch_id", Code: "invalid_id"}
	case !opaqueIDRe.MatchString(env.ID):
		// Envelope ids are opaque [A-Za-z0-9_-]{1,64}; an empty id is tolerated
		// only when absent, otherwise invalid.
		wholeReject = &Reject{Path: "", Code: "invalid_id"}
	case len(env.Body) > BatchMaxBytes:
		wholeReject = &Reject{Path: "", Code: "batch_too_large"}
	case len(body.Events) > MaxEvents:
		wholeReject = &Reject{Path: "events", Code: "too_many"}
	case len(body.Errors) > MaxErrors:
		wholeReject = &Reject{Path: "errors", Code: "too_many"}
	case len(body.Rooms) > MaxRooms:
		wholeReject = &Reject{Path: "rooms", Code: "too_many"}
	case len(body.Gauges) > MaxGauges:
		wholeReject = &Reject{Path: "gauges", Code: "too_many"}
	}
	if wholeReject != nil {
		ack := BatchAckBody{
			BatchID:  body.BatchID,
			Seq:      body.Seq,
			Accepted: false,
			Counts:   emptyCounts(),
			Rejects:  []Reject{*wholeReject},
		}
		if validBatchID {
			c.saveBatchAck(body.BatchID, ack)
		}
		_ = c.writeEnvelope(c.ctx, "batch_ack", ack)
		return
	}

	now := c.srv.nowMS()
	m := c.manifest
	counts := emptyCounts()
	rejects := []Reject{}
	addReject := func(path, code string) {
		if len(rejects) < MaxRejects {
			rejects = append(rejects, Reject{Path: path, Code: code})
		}
	}

	// Events.
	var events []store.Event
	var fb feedbackBatch
	if c.negotiated["events"] > 0 {
		for i, ev := range body.Events {
			if strings.HasPrefix(ev.Name, "feedback.") {
				if path, code := c.collectFeedback(m, ev, i, now, &fb); code != "" {
					addReject(path, code)
				}
				continue
			}
			skip, path, code := c.validateEvent(m, ev, i, now)
			if code != "" {
				addReject(path, code)
				continue
			}
			if skip {
				continue
			}
			payload, _ := json.Marshal(ev)
			activity := ""
			if a, ok := ev.Props["activity"].(string); ok {
				activity = a
			}
			version := 1
			if strings.HasPrefix(ev.Name, "game.") {
				for _, decl := range m.Events {
					if decl.Name == ev.Name {
						version = decl.Version
						break
					}
				}
			}
			events = append(events, store.Event{
				RecordID:   fmt.Sprintf("srv:%s:%s:%d", c.serverID, body.BatchID, i),
				RunID:      c.runID,
				OccurredAt: ev.AtMS,
				ReceivedAt: now,
				Name:       ev.Name,
				Version:    version,
				PlayerRef:  ev.PlayerRef,
				RoomID:     ev.RoomID,
				MatchID:    ev.MatchID,
				Round:      ev.Round,
				Activity:   activity,
				Release:    c.build.AppVersion,
				Platform:   c.build.Engine,
				Payload:    string(payload),
			})
		}
	}
	if len(events) > 0 && c.srv.store != nil {
		ctx, cancel := context.WithTimeout(c.ctx, 10*time.Second)
		n, err := c.srv.store.InsertEvents(ctx, c.gameID, c.serverID, events)
		if err == nil && c.srv.project != nil {
			err = c.srv.project(ctx, c.gameID, c.serverID, events)
		}
		cancel()
		if err != nil {
			_ = c.sendError("store_error", err.Error(), false, "")
			return
		}
		counts["events"] = n
	} else {
		counts["events"] = len(events)
	}

	// Feedback.
	if fb.err != nil {
		_ = c.sendError("store_error", fb.err.Error(), false, "")
		return
	}
	if len(fb.responses) > 0 || len(fb.prompts) > 0 {
		if c.srv.store == nil {
			counts["events"] += len(fb.responses) + len(fb.prompts)
		} else {
			ctx, cancel := context.WithTimeout(c.ctx, 10*time.Second)
			var nResp, nPrompt int
			var err error
			if len(fb.responses) > 0 {
				nResp, err = c.srv.store.InsertFeedbackResponses(ctx, fb.responses)
			}
			if err == nil && len(fb.prompts) > 0 {
				nPrompt, err = c.srv.store.InsertFeedbackPrompts(ctx, fb.prompts)
			}
			cancel()
			if err != nil {
				_ = c.sendError("store_error", err.Error(), false, "")
				return
			}
			n := nResp + nPrompt
			counts["events"] += n
			if n > 0 {
				c.srv.hub.Publish(hub.Event{Type: "feedback", GameID: c.gameID, ServerID: c.serverID})
			}
		}
	}

	// Gauges / samples.
	if c.negotiated["gauges"] > 0 && len(body.Gauges) > 0 {
		keys := make([]string, 0, len(body.Gauges))
		for k := range body.Gauges {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		samples := make([]store.Sample, 0, len(keys))
		live := make(map[string]float64, len(keys))
		for _, k := range keys {
			v := body.Gauges[k]
			if strings.TrimSpace(k) == "" || math.IsNaN(v) || math.IsInf(v, 0) {
				addReject("gauges."+k, "invalid_gauge")
				continue
			}
			samples = append(samples, store.Sample{RunID: c.runID, Metric: k, TS: now, Value: v})
			live[k] = v
		}
		if len(samples) > 0 && c.srv.store != nil {
			ctx, cancel := context.WithTimeout(c.ctx, 10*time.Second)
			err := c.srv.store.InsertSamples(ctx, c.gameID, c.serverID, samples)
			cancel()
			if err != nil {
				addReject("gauges", "store_error")
			} else {
				counts["gauges"] = len(samples)
				counts["samples"] = len(samples)
				c.srv.hub.SetGauges(c.gameID, c.serverID, live)
			}
		} else if len(samples) > 0 {
			counts["gauges"] = len(samples)
			counts["samples"] = len(samples)
			c.srv.hub.SetGauges(c.gameID, c.serverID, live)
		}
	}

	// Rooms.
	if c.negotiated["rooms"] > 0 && m.HasCapability("rooms") && len(body.Rooms) > 0 {
		changes := make([]hub.RoomChange, 0, len(body.Rooms))
		for i, r := range body.Rooms {
			if !opaqueIDRe.MatchString(r.RoomID) {
				addReject(fmt.Sprintf("rooms.%d.room_id", i), "invalid_id")
				continue
			}
			if r.State == nil {
				changes = append(changes, hub.RoomChange{RoomID: r.RoomID, Remove: true})
				continue
			}
			changes = append(changes, hub.RoomChange{RoomID: r.RoomID, State: r.State})
		}
		if len(changes) > 0 {
			counts["rooms"] = len(changes)
			c.srv.hub.ApplyRooms(c.gameID, c.serverID, changes)
		}
	}

	// Errors.
	if c.negotiated["error_capture"] > 0 && len(body.Errors) > 0 && c.srv.store != nil {
		for i, ee := range body.Errors {
			errType := ee.ErrorType()
			if strings.TrimSpace(errType) == "" && strings.TrimSpace(ee.Message) == "" {
				addReject(fmt.Sprintf("errors.%d", i), "invalid_error")
				continue
			}
			fp := crash.Fingerprint("server", errType, ee.AllFrames(), ee.Message)
			occ := ee.Occurrences
			if occ <= 0 {
				occ = 1
			}
			sample, _ := json.Marshal(ee)
			ctx, cancel := context.WithTimeout(c.ctx, 10*time.Second)
			groupID, err := c.srv.store.UpsertErrorGroup(ctx, store.ErrorGroup{
				GameID:      c.gameID,
				ServerID:    c.serverID,
				Scope:       "server",
				Fingerprint: fp,
				Title:       crash.Title(errType, ee.Message),
				FirstSeen:   now,
				LastSeen:    now,
				Count:       int64(occ),
				Sample:      string(sample),
			})
			if err == nil {
				err = c.srv.store.InsertErrorEvent(ctx, store.ErrorEvent{
					GroupID:    groupID,
					GameID:     c.gameID,
					ServerID:   c.serverID,
					RunID:      c.runID,
					At:         now,
					ReceivedAt: now,
					Release:    c.build.AppVersion,
					Platform:   c.build.Engine,
					Detail:     string(sample),
				})
			}
			cancel()
			if err != nil {
				addReject(fmt.Sprintf("errors.%d", i), "store_error")
				continue
			}
			counts["errors"]++
		}
	}

	c.srv.hub.Touch(c.gameID, c.serverID)

	ack := BatchAckBody{
		BatchID:  body.BatchID,
		Seq:      body.Seq,
		Accepted: true,
		Counts:   counts,
		Rejects:  rejects,
	}
	if stored, err := c.saveBatchAck(body.BatchID, ack); err != nil {
		_ = c.sendError("store_error", err.Error(), false, "")
		return
	} else if stored != nil {
		_ = c.writeEnvelope(c.ctx, "batch_ack", json.RawMessage(stored))
		return
	}
	_ = c.writeEnvelope(c.ctx, "batch_ack", ack)
}

func emptyCounts() map[string]int {
	return map[string]int{"events": 0, "samples": 0, "errors": 0, "rooms": 0, "gauges": 0}
}

func (c *connection) lookupBatch(batchID string) (string, bool, error) {
	if c.srv.store == nil {
		return "", false, nil
	}
	ctx, cancel := context.WithTimeout(c.ctx, 5*time.Second)
	defer cancel()
	return c.srv.store.LookupBatch(ctx, c.gameID, c.serverID, batchID)
}

// saveBatchAck persists ack and returns the stored ack JSON if another path
// won the insert race (nil when this call inserted it).
func (c *connection) saveBatchAck(batchID string, ack BatchAckBody) ([]byte, error) {
	raw, err := json.Marshal(ack)
	if err != nil {
		return nil, err
	}
	if c.srv.store == nil {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(c.ctx, 5*time.Second)
	defer cancel()
	inserted, err := c.srv.store.SaveBatch(ctx, c.gameID, c.serverID, batchID, string(raw), c.srv.nowMS())
	if err != nil {
		return nil, err
	}
	if inserted {
		return nil, nil
	}
	stored, found, err := c.srv.store.LookupBatch(ctx, c.gameID, c.serverID, batchID)
	if err != nil {
		return nil, err
	}
	if found {
		return []byte(stored), nil
	}
	return nil, nil
}

// validateEventTime checks an event's name and timestamp bounds.
func validateEventTime(ev EventEntry, base string, now int64) (path, code string) {
	if strings.TrimSpace(ev.Name) == "" {
		return base + ".name", "missing_name"
	}
	if ev.AtMS <= 0 {
		return base + ".at_ms", "invalid_event"
	}
	if now-ev.AtMS > MaxEventAgeMS {
		return base + ".at_ms", "event_too_old"
	}
	if ev.AtMS > now+MaxEventFutureMS {
		return base + ".at_ms", "event_in_future"
	}
	return "", ""
}

// validateEvent validates one event entry. It returns skip=true for a call to
// a capability that was not negotiated (a counted no-op), or a reject path and
// code when the event is invalid.
func (c *connection) validateEvent(m *manifest.Manifest, ev EventEntry, idx int, now int64) (skip bool, path string, code string) {
	base := fmt.Sprintf("events.%d", idx)
	if p, c := validateEventTime(ev, base, now); c != "" {
		return false, p, c
	}
	for k := range ev.Props {
		if manifest.IsReservedKey(k) {
			return false, base + ".props." + k, "reserved_key"
		}
	}

	if strings.HasPrefix(ev.Name, "game.") {
		if !m.HasCapability("custom_events") {
			return false, base + ".name", "undeclared_capability"
		}
		var decl *manifest.EventDecl
		for i := range m.Events {
			if m.Events[i].Name == ev.Name {
				decl = &m.Events[i]
				break
			}
		}
		if decl == nil {
			return false, base + ".name", "unknown_event"
		}
		if code := validatePropsAgainstDecl(ev.Props, decl.Props); code != "" {
			return false, base + ".props", code
		}
		return false, "", ""
	}

	capNeeded, ok := coreEventCaps[ev.Name]
	if !ok {
		return false, base + ".name", "unknown_event"
	}
	if !m.HasCapability(capNeeded) {
		return false, base + ".name", "undeclared_capability"
	}
	if c.negotiated[capNeeded] == 0 {
		return true, "", ""
	}
	if code := validateCoreEvent(ev); code != "" {
		return false, base, code
	}
	return false, "", ""
}

func validatePropsAgainstDecl(props map[string]any, decl map[string]manifest.Field) string {
	for k, v := range props {
		f, ok := decl[k]
		if !ok {
			return "undeclared_prop"
		}
		if !fieldValueOK(v, f) {
			return "invalid_prop"
		}
	}
	return ""
}

func fieldValueOK(v any, f manifest.Field) bool {
	switch f.Type {
	case manifest.TypeBool:
		_, ok := v.(bool)
		return ok
	case manifest.TypeInt:
		n, ok := v.(float64)
		return ok && n == math.Trunc(n)
	case manifest.TypeFloat, "number":
		_, ok := v.(float64)
		return ok
	case "flag":
		_, ok := v.(bool)
		return ok
	case manifest.TypeString:
		s, ok := v.(string)
		if !ok {
			return false
		}
		return f.MaxLen == nil || len(s) <= *f.MaxLen
	case manifest.TypeEnum:
		s, ok := v.(string)
		if !ok {
			return false
		}
		for _, val := range f.Values {
			if val == s {
				return true
			}
		}
		return false
	}
	return true
}

func strProp(props map[string]any, key string) (string, bool) {
	v, ok := props[key]
	if !ok {
		return "", false
	}
	s, ok := v.(string)
	if !ok {
		return "", false
	}
	return s, true
}

func numProp(props map[string]any, key string) (float64, bool) {
	v, ok := props[key]
	if !ok {
		return 0, false
	}
	n, ok := v.(float64)
	return n, ok
}

func validateCoreEvent(ev EventEntry) string {
	p := ev.Props
	switch ev.Name {
	case "player.joined":
		if ev.PlayerRef == "" {
			return "invalid_event"
		}
	case "player.departed":
		if ev.PlayerRef == "" {
			return "invalid_event"
		}
		reason, ok := strProp(p, "reason")
		if !ok {
			return "invalid_event"
		}
		switch reason {
		case "left", "dropped_returned", "dropped_lost", "removed", "server_ended":
		default:
			return "invalid_event"
		}
		if _, has := p["standing"]; has {
			if _, ok := p["standing"].(map[string]any); !ok {
				return "invalid_event"
			}
		}
		if v, has := p["away_ms"]; has {
			n, ok := v.(float64)
			if !ok || n < 0 {
				return "invalid_event"
			}
		}
	case "match.started":
		if ev.MatchID == "" {
			return "invalid_event"
		}
		if v, has := p["planned_rounds"]; has {
			n, ok := v.(float64)
			if !ok || n < 0 || n != math.Trunc(n) {
				return "invalid_event"
			}
		}
	case "match.ended":
		if ev.MatchID == "" {
			return "invalid_event"
		}
		reason, ok := strProp(p, "reason")
		if !ok {
			return "invalid_event"
		}
		switch reason {
		case "completed", "abandoned", "server_ended":
		default:
			return "invalid_event"
		}
	case "round.started":
		if ev.MatchID == "" || ev.Round == nil || *ev.Round < 0 {
			return "invalid_event"
		}
		if activity, ok := strProp(p, "activity"); !ok || activity == "" {
			return "invalid_event"
		}
		if v, has := p["planned_duration_ms"]; has {
			n, ok := v.(float64)
			if !ok || n < 0 {
				return "invalid_event"
			}
		}
	case "round.finished":
		if ev.MatchID == "" || ev.Round == nil || *ev.Round < 0 {
			return "invalid_event"
		}
		if activity, ok := strProp(p, "activity"); !ok || activity == "" {
			return "invalid_event"
		}
		if d, ok := numProp(p, "duration_ms"); !ok || d < 0 {
			return "invalid_event"
		}
		reason, ok := strProp(p, "end_reason")
		if !ok {
			return "invalid_event"
		}
		switch reason {
		case "completed", "early", "forfeit", "server_ended":
		default:
			return "invalid_event"
		}
		if flagsRaw, has := p["flags"]; has {
			arr, ok := flagsRaw.([]any)
			if !ok {
				return "invalid_event"
			}
			for _, f := range arr {
				if _, ok := f.(string); !ok {
					return "invalid_event"
				}
			}
		}
	case "scores.recorded":
		if activity, ok := strProp(p, "activity"); !ok || activity == "" {
			return "invalid_event"
		}
		if rv, ok := strProp(p, "rules_version"); !ok || rv == "" {
			return "invalid_event"
		}
		resultsRaw, ok := p["results"].([]any)
		if !ok || len(resultsRaw) > 64 {
			return "invalid_event"
		}
		for _, rr := range resultsRaw {
			rm, ok := rr.(map[string]any)
			if !ok {
				return "invalid_event"
			}
			ref, ok := rm["player_ref"].(string)
			if !ok || ref == "" {
				return "invalid_event"
			}
		}
	case "player.round":
		if ev.MatchID == "" || ev.Round == nil || *ev.Round < 0 || ev.PlayerRef == "" {
			return "invalid_event"
		}
		if activity, ok := strProp(p, "activity"); !ok || activity == "" {
			return "invalid_event"
		}
		status, ok := strProp(p, "status")
		if !ok {
			return "invalid_event"
		}
		switch status {
		case "active", "partly_active", "idle", "no_chance", "disconnected":
		default:
			return "invalid_event"
		}
		for _, k := range []string{"possible_ms", "active_ms", "actions"} {
			n, ok := numProp(p, k)
			if !ok || n < 0 || n != math.Trunc(n) {
				return "invalid_event"
			}
		}
	}
	return ""
}
