package agentws

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"time"

	"github.com/ammunoz/peekaboo/internal/feedback"
	"github.com/ammunoz/peekaboo/internal/manifest"
	"github.com/ammunoz/peekaboo/internal/store"
)

type feedbackBatch struct {
	responses []store.FeedbackResponse
	prompts   []store.FeedbackPrompt
	err       error
}

// collectFeedback validates one feedback.* event and appends it to fb. Reject
// paths may name prop keys or question keys, never answer values.
func (c *connection) collectFeedback(m *manifest.Manifest, ev EventEntry, idx int, now int64, fb *feedbackBatch) (path, code string) {
	base := fmt.Sprintf("events.%d", idx)
	var submitted bool
	switch ev.Name {
	case "feedback.submitted":
		submitted = true
	case "feedback.shown":
	default:
		return base + ".name", "unknown_event"
	}
	if p, cd := validateEventTime(ev, base, now); cd != "" {
		return p, cd
	}
	if !m.HasCapability("feedback") {
		return base + ".name", "undeclared_capability"
	}
	if c.negotiated["feedback"] == 0 {
		return "", ""
	}

	props := ev.Props
	if props == nil {
		props = map[string]any{}
	}
	allowed := map[string]bool{
		"form":          true,
		"version":       true,
		"submission_id": true,
		"activity":      true,
		"prompt_id":     true,
	}
	if submitted {
		allowed["answers"] = true
	}
	keys := make([]string, 0, len(props))
	for k := range props {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if !allowed[k] {
			return base + ".props." + k, "undeclared_prop"
		}
	}

	formID, ok := props["form"].(string)
	if _, has := props["form"]; !has || !ok {
		return base + ".props.form", "invalid_prop"
	}
	versionRaw, hasVersion := props["version"]
	versionFloat, ok := versionRaw.(float64)
	if !hasVersion || !ok || versionFloat != math.Trunc(versionFloat) ||
		versionFloat < -2147483648 || versionFloat > 2147483647 {
		return base + ".props.version", "invalid_prop"
	}
	version := int(versionFloat)

	propActivity := ""
	if raw, has := props["activity"]; has {
		s, ok := raw.(string)
		if !ok {
			return base + ".props.activity", "invalid_prop"
		}
		if declaredActivity(m, s) {
			propActivity = s
		}
	}

	var ansMap map[string]any
	if submitted {
		raw, has := props["answers"]
		if !has {
			return base + ".props.answers", "invalid_prop"
		}
		ansMap, ok = raw.(map[string]any)
		if !ok {
			return base + ".props.answers", "invalid_prop"
		}
	}

	submissionID, ok := props["submission_id"].(string)
	if !ok || !isLowerHex32(submissionID) {
		return base + ".props.submission_id", "bad_submission_id"
	}

	promptID := ""
	promptRaw, hasPrompt := props["prompt_id"]
	if submitted {
		if hasPrompt {
			s, ok := promptRaw.(string)
			if !ok || !isLowerHex32(s) {
				return base + ".props.prompt_id", "bad_prompt_id"
			}
			promptID = s
		}
	} else {
		s, ok := promptRaw.(string)
		if !hasPrompt || !ok || !isLowerHex32(s) {
			return base + ".props.prompt_id", "bad_prompt_id"
		}
		promptID = s
	}

	form := m.FeedbackForm(formID, version)
	if form == nil {
		return base + ".props.form", "undeclared_form"
	}

	var answers []store.FeedbackAnswer
	hasComment := false
	if submitted {
		rawAnswers := make(map[string]json.RawMessage, len(ansMap))
		for k, v := range ansMap {
			b, err := json.Marshal(v)
			if err != nil {
				return base + ".props.answers." + k, "invalid_prop"
			}
			rawAnswers[k] = b
		}
		var vcode string
		answers, hasComment, vcode = feedback.Validate(form, rawAnswers)
		if vcode != "" {
			return base + ".props.answers", vcode
		}
	}

	activity := propActivity
	if activity == "" && c.srv.store != nil && ev.MatchID != "" && ev.Round != nil {
		ctx, cancel := context.WithTimeout(c.ctx, 10*time.Second)
		act, err := c.srv.store.FeedbackRoundActivity(ctx, c.gameID, c.serverID, ev.MatchID, *ev.Round)
		cancel()
		if err != nil {
			fb.err = err
			return "", ""
		}
		activity = act
	}

	fc := store.FeedbackContext{
		GameID:      c.gameID,
		ServerID:    c.serverID,
		RecordID:    "srv:" + submissionID,
		FormID:      form.ID,
		FormVersion: form.Version,
		Source:      "server",
		RunID:       c.runID,
		PlayerRef:   ev.PlayerRef,
		RoomID:      ev.RoomID,
		MatchID:     ev.MatchID,
		Round:       ev.Round,
		Activity:    activity,
		Release:     c.build.AppVersion,
		Platform:    "",
		PromptID:    promptID,
		OccurredAt:  ev.AtMS,
		ReceivedAt:  now,
	}
	if form.Anonymous {
		feedback.Anonymize(&fc)
	}
	if submitted {
		fb.responses = append(fb.responses, store.FeedbackResponse{
			FeedbackContext: fc,
			HasComment:      hasComment,
			Answers:         answers,
		})
	} else {
		fb.prompts = append(fb.prompts, store.FeedbackPrompt{FeedbackContext: fc})
	}
	return "", ""
}

func declaredActivity(m *manifest.Manifest, id string) bool {
	if m == nil || id == "" {
		return false
	}
	for i := range m.Activities {
		if m.Activities[i].ID == id {
			return true
		}
	}
	return false
}

func isLowerHex32(s string) bool {
	if len(s) != 32 {
		return false
	}
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if !((ch >= '0' && ch <= '9') || (ch >= 'a' && ch <= 'f')) {
			return false
		}
	}
	return true
}
