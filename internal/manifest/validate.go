package manifest

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

var (
	gameIDRe     = regexp.MustCompile(`^[a-z][a-z0-9-]{1,31}$`)
	feedbackIDRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
)

var allowedCapabilities = map[string]bool{
	"rooms": true, "players": true, "matches": true, "scores": true,
	"participation": true, "custom_events": true, "commands": true,
	"feedback": true,
}

var allowedStandardCommands = map[string]bool{
	"kick": true, "message": true, "close_room": true, "end_round": true,
	"drain": true, "maintenance": true,
}

const (
	maxRoomFields   = 24
	maxPlayerFields = 16
	maxEventProps   = 16
	maxMetrics      = 128
	maxCommands     = 32

	maxFeedbackForms       = 16
	maxFeedbackQuestions   = 16
	maxFeedbackLabel       = 200
	maxFeedbackStringLen   = 1000
	maxFeedbackStringSum   = 2000
	maxFeedbackEnumValues  = 12
	maxFeedbackEnumBytes   = 64
	maxFeedbackVersion     = 1000000
	maxFeedbackNumberValue = 1000000000
)

func join(path, key string) string {
	if path == "" {
		return key
	}
	return path + "." + key
}

func idx(path string, i int) string {
	return fmt.Sprintf("%s.%d", path, i)
}

func asObject(v any) (map[string]any, bool) {
	o, ok := v.(map[string]any)
	return o, ok
}

func asString(v any) (string, bool) {
	s, ok := v.(string)
	return s, ok
}

func asInt(v any) (int64, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	s := n.String()
	if strings.ContainsAny(s, ".eE") {
		return 0, false
	}
	i, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0, false
	}
	return i, true
}

func (v *validator) checkClosed(path string, obj map[string]any, allowed ...string) *ValidationError {
	set := make(map[string]bool, len(allowed))
	for _, a := range allowed {
		set[a] = true
	}
	keys := sortedKeys(obj)
	for _, k := range keys {
		if !set[k] {
			return valErr(join(path, k), "unknown field")
		}
	}
	return nil
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

type validator struct{}

func validateManifest(v any) *ValidationError {
	root, ok := asObject(v)
	if !ok {
		return valErr("", "manifest must be a JSON object")
	}
	val := &validator{}
	if err := val.checkClosed("", root,
		"manifest_version", "game_id", "display_name", "capabilities", "player_identity",
		"labels", "activities", "round_flags", "metrics", "events", "room_fields",
		"player_fields", "commands", "standard_commands", "client", "reports", "feedback"); err != nil {
		return err
	}

	// manifest_version
	mvRaw, ok := root["manifest_version"]
	if !ok {
		return valErr("manifest_version", "missing required field")
	}
	mv, ok := asInt(mvRaw)
	if !ok {
		return valErr("manifest_version", "must be an integer")
	}
	if mv != 1 {
		return valErr("manifest_version", "unsupported version (must be 1)")
	}

	// game_id
	gidRaw, ok := root["game_id"]
	if !ok {
		return valErr("game_id", "missing required field")
	}
	gid, ok := asString(gidRaw)
	if !ok {
		return valErr("game_id", "must be a string")
	}
	if !gameIDRe.MatchString(gid) {
		return valErr("game_id", "must match ^[a-z][a-z0-9-]{1,31}$")
	}

	// display_name
	dnRaw, ok := root["display_name"]
	if !ok {
		return valErr("display_name", "missing required field")
	}
	dn, ok := asString(dnRaw)
	if !ok {
		return valErr("display_name", "must be a string")
	}
	if strings.TrimSpace(dn) == "" {
		return valErr("display_name", "must not be empty")
	}

	// capabilities
	caps := map[string]bool{}
	if raw, ok := root["capabilities"]; ok {
		arr, ok := raw.([]any)
		if !ok {
			return valErr("capabilities", "must be an array")
		}
		for i, item := range arr {
			c, ok := asString(item)
			if !ok {
				return valErr(idx("capabilities", i), "must be a string")
			}
			if !allowedCapabilities[c] {
				return valErr(idx("capabilities", i), fmt.Sprintf("unknown capability %q", c))
			}
			if caps[c] {
				return valErr(idx("capabilities", i), fmt.Sprintf("duplicate capability %q", c))
			}
			caps[c] = true
		}
	}
	if caps["participation"] && (!caps["matches"] || !caps["players"]) {
		return valErr("capabilities", "participation requires matches and players")
	}

	// feedback
	rawFeedback, hasFeedback := root["feedback"]
	if hasFeedback && !caps["feedback"] {
		return valErr("capabilities", `"feedback" capability required for feedback forms`)
	}
	if caps["feedback"] && !hasFeedback {
		return valErr("feedback", "feedback capability requires feedback forms")
	}
	if hasFeedback {
		arr, ok := rawFeedback.([]any)
		if !ok {
			return valErr("feedback", "must be an array")
		}
		if len(arr) == 0 {
			return valErr("feedback", "must not be empty")
		}
		if len(arr) > maxFeedbackForms {
			return valErr("feedback", fmt.Sprintf("at most %d feedback forms allowed", maxFeedbackForms))
		}
		type formKey struct {
			id      string
			version int64
		}
		seen := map[formKey]bool{}
		for i, item := range arr {
			p := idx("feedback", i)
			id, version, err := val.validateFeedbackForm(p, item)
			if err != nil {
				return err
			}
			k := formKey{id: id, version: version}
			if seen[k] {
				return valErr(p+".id", fmt.Sprintf("duplicate feedback form %q version %d", id, version))
			}
			seen[k] = true
		}
	}

	// player_identity
	if raw, ok := root["player_identity"]; ok {
		pi, ok := asString(raw)
		if !ok {
			return valErr("player_identity", "must be a string")
		}
		if pi != "seat" && pi != "persistent" {
			return valErr("player_identity", `must be "seat" or "persistent"`)
		}
	}

	// labels
	if raw, ok := root["labels"]; ok {
		obj, ok := asObject(raw)
		if !ok {
			return valErr("labels", "must be an object")
		}
		for _, k := range sortedKeys(obj) {
			if k == "" {
				return valErr("labels", "label key must not be empty")
			}
			if _, ok := asString(obj[k]); !ok {
				return valErr(join("labels", k), "must be a string")
			}
		}
	}

	// activities
	if raw, ok := root["activities"]; ok {
		arr, ok := raw.([]any)
		if !ok {
			return valErr("activities", "must be an array")
		}
		seen := map[string]bool{}
		for i, item := range arr {
			p := idx("activities", i)
			a, err := val.validateActivity(p, item)
			if err != nil {
				return err
			}
			if seen[a] {
				return valErr(p+".id", fmt.Sprintf("duplicate activity id %q", a))
			}
			seen[a] = true
		}
	}

	// round_flags
	if raw, ok := root["round_flags"]; ok {
		arr, ok := raw.([]any)
		if !ok {
			return valErr("round_flags", "must be an array")
		}
		seen := map[string]bool{}
		for i, item := range arr {
			p := idx("round_flags", i)
			obj, ok := asObject(item)
			if !ok {
				return valErr(p, "must be an object")
			}
			if err := val.checkClosed(p, obj, "key", "label"); err != nil {
				return err
			}
			key, err := requireString(p, obj, "key", true)
			if err != nil {
				return err
			}
			if IsReservedKey(key) {
				return valErr(p+".key", fmt.Sprintf("reserved key %q", key))
			}
			if _, err := optionalString(p, obj, "label"); err != nil {
				return err
			}
			if seen[key] {
				return valErr(p+".key", fmt.Sprintf("duplicate round flag %q", key))
			}
			seen[key] = true
		}
	}

	// metrics
	if raw, ok := root["metrics"]; ok {
		arr, ok := raw.([]any)
		if !ok {
			return valErr("metrics", "must be an array")
		}
		if len(arr) > maxMetrics {
			return valErr("metrics", fmt.Sprintf("at most %d metrics allowed", maxMetrics))
		}
		seen := map[string]bool{}
		for i, item := range arr {
			p := idx("metrics", i)
			obj, ok := asObject(item)
			if !ok {
				return valErr(p, "must be an object")
			}
			if err := val.checkClosed(p, obj, "key", "label", "unit"); err != nil {
				return err
			}
			key, err := requireString(p, obj, "key", true)
			if err != nil {
				return err
			}
			if _, err := requireString(p, obj, "label", true); err != nil {
				return err
			}
			if _, err := optionalString(p, obj, "unit"); err != nil {
				return err
			}
			if IsReservedKey(key) {
				return valErr(p+".key", fmt.Sprintf("reserved key %q", key))
			}
			if seen[key] {
				return valErr(p+".key", fmt.Sprintf("duplicate metric key %q", key))
			}
			seen[key] = true
		}
	}

	// events (top-level)
	if raw, ok := root["events"]; ok {
		arr, ok := raw.([]any)
		if !ok {
			return valErr("events", "must be an array")
		}
		seen := map[string]bool{}
		for i, item := range arr {
			p := idx("events", i)
			name, err := val.validateEvent(p, item)
			if err != nil {
				return err
			}
			if seen[name] {
				return valErr(p+".name", fmt.Sprintf("duplicate event name %q", name))
			}
			seen[name] = true
		}
	}

	// room_fields / player_fields
	if raw, ok := root["room_fields"]; ok {
		if err := val.validateFieldMap("room_fields", raw, maxRoomFields); err != nil {
			return err
		}
	}
	if raw, ok := root["player_fields"]; ok {
		if err := val.validateFieldMap("player_fields", raw, maxPlayerFields); err != nil {
			return err
		}
	}

	// commands
	if raw, ok := root["commands"]; ok {
		arr, ok := raw.([]any)
		if !ok {
			return valErr("commands", "must be an array")
		}
		if len(arr) > maxCommands {
			return valErr("commands", fmt.Sprintf("at most %d commands allowed", maxCommands))
		}
		seen := map[string]bool{}
		for i, item := range arr {
			p := idx("commands", i)
			name, err := val.validateCommand(p, item)
			if err != nil {
				return err
			}
			if seen[name] {
				return valErr(p+".name", fmt.Sprintf("duplicate command name %q", name))
			}
			seen[name] = true
		}
	}

	// standard_commands
	if raw, ok := root["standard_commands"]; ok {
		arr, ok := raw.([]any)
		if !ok {
			return valErr("standard_commands", "must be an array")
		}
		seen := map[string]bool{}
		for i, item := range arr {
			name, ok := asString(item)
			if !ok {
				return valErr(idx("standard_commands", i), "must be a string")
			}
			if !allowedStandardCommands[name] {
				return valErr(idx("standard_commands", i), fmt.Sprintf("unknown standard command %q", name))
			}
			if seen[name] {
				return valErr(idx("standard_commands", i), fmt.Sprintf("duplicate standard command %q", name))
			}
			seen[name] = true
		}
	}

	// client
	if raw, ok := root["client"]; ok {
		if err := val.validateClient(raw); err != nil {
			return err
		}
	}

	// reports: validated as an array, ignored in v1.
	if raw, ok := root["reports"]; ok {
		if _, ok := raw.([]any); !ok {
			return valErr("reports", "must be an array")
		}
	}

	return nil
}

func requireString(path string, obj map[string]any, key string, nonEmpty bool) (string, *ValidationError) {
	raw, ok := obj[key]
	if !ok {
		return "", valErr(join(path, key), "missing required field")
	}
	s, ok := asString(raw)
	if !ok {
		return "", valErr(join(path, key), "must be a string")
	}
	if nonEmpty && strings.TrimSpace(s) == "" {
		return "", valErr(join(path, key), "must not be empty")
	}
	return s, nil
}

func optionalString(path string, obj map[string]any, key string) (string, *ValidationError) {
	raw, ok := obj[key]
	if !ok {
		return "", nil
	}
	s, ok := asString(raw)
	if !ok {
		return "", valErr(join(path, key), "must be a string")
	}
	return s, nil
}

func (v *validator) validateActivity(path string, item any) (string, *ValidationError) {
	obj, ok := asObject(item)
	if !ok {
		return "", valErr(path, "must be an object")
	}
	if err := v.checkClosed(path, obj, "id", "label", "rules_version", "score_direction", "stats"); err != nil {
		return "", err
	}
	id, err := requireString(path, obj, "id", true)
	if err != nil {
		return "", err
	}
	if _, err := optionalString(path, obj, "label"); err != nil {
		return "", err
	}
	if _, err := requireString(path, obj, "rules_version", true); err != nil {
		return "", err
	}
	if raw, ok := obj["score_direction"]; ok {
		sd, ok := asString(raw)
		if !ok {
			return "", valErr(join(path, "score_direction"), "must be a string")
		}
		if sd != "higher" && sd != "lower" {
			return "", valErr(join(path, "score_direction"), `must be "higher" or "lower"`)
		}
	}
	if raw, ok := obj["stats"]; ok {
		arr, ok := raw.([]any)
		if !ok {
			return "", valErr(join(path, "stats"), "must be an array")
		}
		seen := map[string]bool{}
		for i, sraw := range arr {
			sp := idx(join(path, "stats"), i)
			sobj, ok := asObject(sraw)
			if !ok {
				return "", valErr(sp, "must be an object")
			}
			if err := v.checkClosed(sp, sobj, "key", "label", "type", "max_len", "values", "optional"); err != nil {
				return "", err
			}
			key, err := requireString(sp, sobj, "key", true)
			if err != nil {
				return "", err
			}
			if IsReservedKey(key) {
				return "", valErr(join(sp, "key"), fmt.Sprintf("reserved key %q", key))
			}
			if _, err := optionalString(sp, sobj, "label"); err != nil {
				return "", err
			}
			if err := v.validateFieldDef(sp, sobj, true); err != nil {
				return "", err
			}
			if seen[key] {
				return "", valErr(join(sp, "key"), fmt.Sprintf("duplicate stat key %q", key))
			}
			seen[key] = true
		}
	}
	return id, nil
}

// validateFieldDef validates the type/max_len/values members of an object at
// path. The object may also contain key/label members; only type/max_len and
// values are examined here.
func (v *validator) validateFieldDef(path string, obj map[string]any, allowStatAliases bool) *ValidationError {
	rawType, ok := obj["type"]
	if !ok {
		return valErr(join(path, "type"), "missing required field")
	}
	typ, ok := asString(rawType)
	if !ok {
		return valErr(join(path, "type"), "must be a string")
	}
	isFieldType := typ == TypeBool || typ == TypeInt || typ == TypeFloat || typ == TypeString || typ == TypeEnum
	isStatAlias := allowStatAliases && (typ == "number" || typ == "flag")
	if !isFieldType && !isStatAlias {
		return valErr(join(path, "type"), fmt.Sprintf("unknown type %q", typ))
	}

	_, hasMaxLen := obj["max_len"]
	rawValues, hasValues := obj["values"]

	switch {
	case typ == TypeString:
		if !hasMaxLen {
			return valErr(join(path, "max_len"), "string fields require max_len")
		}
	case typ == TypeEnum:
		if !hasValues {
			return valErr(join(path, "values"), "enum fields require values")
		}
	default:
		if hasMaxLen {
			return valErr(join(path, "max_len"), fmt.Sprintf("not allowed for type %q", typ))
		}
		if hasValues {
			return valErr(join(path, "values"), fmt.Sprintf("not allowed for type %q", typ))
		}
	}

	if hasMaxLen {
		ml, ok := asInt(obj["max_len"])
		if !ok {
			return valErr(join(path, "max_len"), "must be an integer")
		}
		if ml <= 0 {
			return valErr(join(path, "max_len"), "must be positive")
		}
	}
	if hasValues {
		arr, ok := rawValues.([]any)
		if !ok {
			return valErr(join(path, "values"), "must be an array")
		}
		if len(arr) == 0 {
			return valErr(join(path, "values"), "must not be empty")
		}
		seen := map[string]bool{}
		for i, item := range arr {
			s, ok := asString(item)
			if !ok {
				return valErr(idx(join(path, "values"), i), "must be a string")
			}
			if s == "" {
				return valErr(idx(join(path, "values"), i), "must not be empty")
			}
			if seen[s] {
				return valErr(idx(join(path, "values"), i), fmt.Sprintf("duplicate value %q", s))
			}
			seen[s] = true
		}
	}
	if rawOpt, ok := obj["optional"]; ok {
		if _, ok := rawOpt.(bool); !ok {
			return valErr(join(path, "optional"), "must be a boolean")
		}
	}
	return nil
}

func (v *validator) validateFieldMap(path string, raw any, max int) *ValidationError {
	obj, ok := asObject(raw)
	if !ok {
		return valErr(path, "must be an object")
	}
	if len(obj) > max {
		return valErr(path, fmt.Sprintf("at most %d fields allowed", max))
	}
	for _, key := range sortedKeys(obj) {
		p := join(path, key)
		if key == "" {
			return valErr(path, "field key must not be empty")
		}
		if IsReservedKey(key) {
			return valErr(p, fmt.Sprintf("reserved key %q", key))
		}
		fobj, ok := asObject(obj[key])
		if !ok {
			return valErr(p, "must be an object")
		}
		if err := v.checkClosed(p, fobj, "type", "max_len", "values", "label", "optional"); err != nil {
			return err
		}
		if _, err := optionalString(p, fobj, "label"); err != nil {
			return err
		}
		if err := v.validateFieldDef(p, fobj, false); err != nil {
			return err
		}
	}
	return nil
}

func (v *validator) validateEvent(path string, item any) (string, *ValidationError) {
	obj, ok := asObject(item)
	if !ok {
		return "", valErr(path, "must be an object")
	}
	if err := v.checkClosed(path, obj, "name", "version", "props"); err != nil {
		return "", err
	}
	name, err := requireString(path, obj, "name", true)
	if err != nil {
		return "", err
	}
	if !strings.HasPrefix(name, "game.") || len(name) == len("game.") {
		return "", valErr(join(path, "name"), `custom event names must start with "game."`)
	}
	if raw, ok := obj["version"]; ok {
		ver, ok := asInt(raw)
		if !ok {
			return "", valErr(join(path, "version"), "must be an integer")
		}
		if ver < 1 {
			return "", valErr(join(path, "version"), "must be at least 1")
		}
	}
	if raw, ok := obj["props"]; ok {
		pobj, ok := asObject(raw)
		if !ok {
			return "", valErr(join(path, "props"), "must be an object")
		}
		if len(pobj) > maxEventProps {
			return "", valErr(join(path, "props"), fmt.Sprintf("at most %d props allowed", maxEventProps))
		}
		for _, key := range sortedKeys(pobj) {
			p := join(join(path, "props"), key)
			if key == "" {
				return "", valErr(join(path, "props"), "prop key must not be empty")
			}
			if IsReservedKey(key) {
				return "", valErr(p, fmt.Sprintf("reserved key %q", key))
			}
			fobj, ok := asObject(pobj[key])
			if !ok {
				return "", valErr(p, "must be an object")
			}
			if err := v.checkClosed(p, fobj, "type", "max_len", "values", "label", "optional"); err != nil {
				return "", err
			}
			if _, err := optionalString(p, fobj, "label"); err != nil {
				return "", err
			}
			if err := v.validateFieldDef(p, fobj, false); err != nil {
				return "", err
			}
		}
	}
	return name, nil
}

func (v *validator) validateCommand(path string, item any) (string, *ValidationError) {
	obj, ok := asObject(item)
	if !ok {
		return "", valErr(path, "must be an object")
	}
	if err := v.checkClosed(path, obj, "name", "label", "scope", "role", "danger", "timeout_ms", "args"); err != nil {
		return "", err
	}
	name, err := requireString(path, obj, "name", true)
	if err != nil {
		return "", err
	}
	if _, err := optionalString(path, obj, "label"); err != nil {
		return "", err
	}
	scope, err := requireString(path, obj, "scope", true)
	if err != nil {
		return "", err
	}
	switch scope {
	case "server", "room", "player":
	default:
		return "", valErr(join(path, "scope"), `must be "server", "room" or "player"`)
	}
	role, err := requireString(path, obj, "role", true)
	if err != nil {
		return "", err
	}
	switch role {
	case "moderator", "operator", "owner":
	default:
		return "", valErr(join(path, "role"), `must be "moderator", "operator" or "owner"`)
	}
	if raw, ok := obj["danger"]; ok {
		d, ok := asString(raw)
		if !ok {
			return "", valErr(join(path, "danger"), "must be a string")
		}
		switch d {
		case "low", "medium", "high":
		default:
			return "", valErr(join(path, "danger"), `must be "low", "medium" or "high"`)
		}
	}
	if raw, ok := obj["timeout_ms"]; ok {
		t, ok := asInt(raw)
		if !ok {
			return "", valErr(join(path, "timeout_ms"), "must be an integer")
		}
		if t < 1000 || t > 60000 {
			return "", valErr(join(path, "timeout_ms"), "must be between 1000 and 60000")
		}
	}
	if raw, ok := obj["args"]; ok {
		if err := v.validateFieldMap(join(path, "args"), raw, 32); err != nil {
			return "", err
		}
	}
	return name, nil
}

func validateFeedbackLabel(path string, obj map[string]any) *ValidationError {
	raw, ok := obj["label"]
	if !ok {
		return nil
	}
	s, ok := asString(raw)
	if !ok {
		return valErr(join(path, "label"), "must be a string")
	}
	if strings.TrimSpace(s) == "" {
		return valErr(join(path, "label"), "must not be empty")
	}
	if utf8.RuneCountInString(s) > maxFeedbackLabel {
		return valErr(join(path, "label"), fmt.Sprintf("must be at most %d characters", maxFeedbackLabel))
	}
	return nil
}

func (v *validator) validateFeedbackForm(path string, item any) (string, int64, *ValidationError) {
	obj, ok := asObject(item)
	if !ok {
		return "", 0, valErr(path, "must be an object")
	}
	if err := v.checkClosed(path, obj, "id", "version", "label", "headline", "anonymous", "questions"); err != nil {
		return "", 0, err
	}
	idRaw, ok := obj["id"]
	if !ok {
		return "", 0, valErr(join(path, "id"), "missing required field")
	}
	id, ok := asString(idRaw)
	if !ok {
		return "", 0, valErr(join(path, "id"), "must be a string")
	}
	if !feedbackIDRe.MatchString(id) {
		return "", 0, valErr(join(path, "id"), "must match ^[a-z][a-z0-9_]{0,31}$")
	}
	verRaw, ok := obj["version"]
	if !ok {
		return "", 0, valErr(join(path, "version"), "missing required field")
	}
	version, ok := asInt(verRaw)
	if !ok {
		return "", 0, valErr(join(path, "version"), "must be an integer")
	}
	if version < 1 || version > maxFeedbackVersion {
		return "", 0, valErr(join(path, "version"), fmt.Sprintf("must be between 1 and %d", maxFeedbackVersion))
	}
	if err := validateFeedbackLabel(path, obj); err != nil {
		return "", 0, err
	}
	if raw, ok := obj["anonymous"]; ok {
		if _, ok := raw.(bool); !ok {
			return "", 0, valErr(join(path, "anonymous"), "must be a boolean")
		}
	}
	headline := ""
	if raw, ok := obj["headline"]; ok {
		headline, ok = asString(raw)
		if !ok {
			return "", 0, valErr(join(path, "headline"), "must be a string")
		}
		if strings.TrimSpace(headline) == "" {
			return "", 0, valErr(join(path, "headline"), "must not be empty")
		}
	}
	qRaw, ok := obj["questions"]
	if !ok {
		return "", 0, valErr(join(path, "questions"), "missing required field")
	}
	qArr, ok := qRaw.([]any)
	if !ok {
		return "", 0, valErr(join(path, "questions"), "must be an array")
	}
	if len(qArr) < 1 {
		return "", 0, valErr(join(path, "questions"), "must not be empty")
	}
	if len(qArr) > maxFeedbackQuestions {
		return "", 0, valErr(join(path, "questions"), fmt.Sprintf("at most %d questions allowed", maxFeedbackQuestions))
	}
	seen := map[string]bool{}
	types := map[string]string{}
	maxLenSum := 0
	for i, qItem := range qArr {
		qp := idx(join(path, "questions"), i)
		key, typ, maxLen, err := v.validateFeedbackQuestion(qp, qItem)
		if err != nil {
			return "", 0, err
		}
		if seen[key] {
			return "", 0, valErr(join(qp, "key"), fmt.Sprintf("duplicate question key %q", key))
		}
		seen[key] = true
		types[key] = typ
		maxLenSum += maxLen
	}
	if maxLenSum > maxFeedbackStringSum {
		return "", 0, valErr(path, fmt.Sprintf("total string max_len across questions must be at most %d", maxFeedbackStringSum))
	}
	if headline != "" {
		typ, ok := types[headline]
		if !ok || (typ != TypeInt && typ != TypeFloat) {
			return "", 0, valErr(join(path, "headline"), "must name an int or float question in this form")
		}
	}
	return id, version, nil
}

func (v *validator) validateFeedbackQuestion(path string, item any) (string, string, int, *ValidationError) {
	obj, ok := asObject(item)
	if !ok {
		return "", "", 0, valErr(path, "must be an object")
	}
	if err := v.checkClosed(path, obj, "key", "type", "label", "min", "max", "max_len", "values"); err != nil {
		return "", "", 0, err
	}
	keyRaw, ok := obj["key"]
	if !ok {
		return "", "", 0, valErr(join(path, "key"), "missing required field")
	}
	key, ok := asString(keyRaw)
	if !ok {
		return "", "", 0, valErr(join(path, "key"), "must be a string")
	}
	if !feedbackIDRe.MatchString(key) {
		return "", "", 0, valErr(join(path, "key"), "must match ^[a-z][a-z0-9_]{0,31}$")
	}
	if IsReservedKey(key) {
		return "", "", 0, valErr(join(path, "key"), fmt.Sprintf("reserved key %q", key))
	}
	typRaw, ok := obj["type"]
	if !ok {
		return "", "", 0, valErr(join(path, "type"), "missing required field")
	}
	typ, ok := asString(typRaw)
	if !ok {
		return "", "", 0, valErr(join(path, "type"), "must be a string")
	}
	switch typ {
	case TypeBool, TypeInt, TypeFloat, TypeString, TypeEnum:
	default:
		return "", "", 0, valErr(join(path, "type"), fmt.Sprintf("unknown type %q", typ))
	}
	if err := validateFeedbackLabel(path, obj); err != nil {
		return "", "", 0, err
	}

	_, hasMin := obj["min"]
	_, hasMax := obj["max"]
	rawMaxLen, hasMaxLen := obj["max_len"]
	rawValues, hasValues := obj["values"]

	switch typ {
	case TypeBool:
		for _, field := range []string{"min", "max", "max_len", "values"} {
			if _, ok := obj[field]; ok {
				return "", "", 0, valErr(join(path, field), fmt.Sprintf("not allowed for type %q", typ))
			}
		}
	case TypeInt, TypeFloat:
		if hasMaxLen {
			return "", "", 0, valErr(join(path, "max_len"), fmt.Sprintf("not allowed for type %q", typ))
		}
		if hasValues {
			return "", "", 0, valErr(join(path, "values"), fmt.Sprintf("not allowed for type %q", typ))
		}
		if !hasMin {
			return "", "", 0, valErr(join(path, "min"), "missing required field")
		}
		if !hasMax {
			return "", "", 0, valErr(join(path, "max"), "missing required field")
		}
		minVal, ok := asInt(obj["min"])
		if !ok {
			return "", "", 0, valErr(join(path, "min"), "must be an integer")
		}
		maxVal, ok := asInt(obj["max"])
		if !ok {
			return "", "", 0, valErr(join(path, "max"), "must be an integer")
		}
		if minVal < -maxFeedbackNumberValue || minVal > maxFeedbackNumberValue {
			return "", "", 0, valErr(join(path, "min"), fmt.Sprintf("must be between -%d and %d", maxFeedbackNumberValue, maxFeedbackNumberValue))
		}
		if maxVal < -maxFeedbackNumberValue || maxVal > maxFeedbackNumberValue {
			return "", "", 0, valErr(join(path, "max"), fmt.Sprintf("must be between -%d and %d", maxFeedbackNumberValue, maxFeedbackNumberValue))
		}
		if minVal >= maxVal {
			return "", "", 0, valErr(join(path, "max"), "must be greater than min")
		}
	case TypeString:
		for _, field := range []string{"min", "max", "values"} {
			if _, ok := obj[field]; ok {
				return "", "", 0, valErr(join(path, field), fmt.Sprintf("not allowed for type %q", typ))
			}
		}
		if !hasMaxLen {
			return "", "", 0, valErr(join(path, "max_len"), "missing required field")
		}
		maxLen, ok := asInt(rawMaxLen)
		if !ok {
			return "", "", 0, valErr(join(path, "max_len"), "must be an integer")
		}
		if maxLen < 1 || maxLen > maxFeedbackStringLen {
			return "", "", 0, valErr(join(path, "max_len"), fmt.Sprintf("must be between 1 and %d", maxFeedbackStringLen))
		}
		return key, typ, int(maxLen), nil
	case TypeEnum:
		for _, field := range []string{"min", "max", "max_len"} {
			if _, ok := obj[field]; ok {
				return "", "", 0, valErr(join(path, field), fmt.Sprintf("not allowed for type %q", typ))
			}
		}
		if !hasValues {
			return "", "", 0, valErr(join(path, "values"), "missing required field")
		}
		arr, ok := rawValues.([]any)
		if !ok {
			return "", "", 0, valErr(join(path, "values"), "must be an array")
		}
		if len(arr) < 2 {
			return "", "", 0, valErr(join(path, "values"), "must have at least 2 values")
		}
		if len(arr) > maxFeedbackEnumValues {
			return "", "", 0, valErr(join(path, "values"), fmt.Sprintf("at most %d values allowed", maxFeedbackEnumValues))
		}
		seen := map[string]bool{}
		for i, item := range arr {
			s, ok := asString(item)
			if !ok {
				return "", "", 0, valErr(idx(join(path, "values"), i), "must be a string")
			}
			if s == "" {
				return "", "", 0, valErr(idx(join(path, "values"), i), "must not be empty")
			}
			if len(s) > maxFeedbackEnumBytes {
				return "", "", 0, valErr(idx(join(path, "values"), i), fmt.Sprintf("must be at most %d bytes", maxFeedbackEnumBytes))
			}
			if seen[s] {
				return "", "", 0, valErr(idx(join(path, "values"), i), fmt.Sprintf("duplicate value %q", s))
			}
			seen[s] = true
		}
	}
	return key, typ, 0, nil
}

func (v *validator) validateClient(raw any) *ValidationError {
	obj, ok := asObject(raw)
	if !ok {
		return valErr("client", "must be an object")
	}
	if err := v.checkClosed("client", obj, "consent", "screens", "funnel", "events"); err != nil {
		return err
	}
	craw, ok := obj["consent"]
	if !ok {
		return valErr("client.consent", "missing required field")
	}
	cobj, ok := asObject(craw)
	if !ok {
		return valErr("client.consent", "must be an object")
	}
	if err := v.checkClosed("client.consent", cobj, "analytics", "diagnostics"); err != nil {
		return err
	}
	analytics, err := requireString("client.consent", cobj, "analytics", true)
	if err != nil {
		return err
	}
	if analytics != "opt_in" && analytics != "opt_out" {
		return valErr("client.consent.analytics", `must be "opt_in" or "opt_out"`)
	}
	if rawDiag, ok := cobj["diagnostics"]; ok {
		diag, ok := asString(rawDiag)
		if !ok {
			return valErr("client.consent.diagnostics", "must be a string")
		}
		if diag != "opt_in" && diag != "opt_out" {
			return valErr("client.consent.diagnostics", `must be "opt_in" or "opt_out"`)
		}
	}

	for _, key := range []string{"screens", "funnel"} {
		rawArr, ok := obj[key]
		if !ok {
			continue
		}
		arr, ok := rawArr.([]any)
		if !ok {
			return valErr("client."+key, "must be an array")
		}
		seen := map[string]bool{}
		for i, item := range arr {
			p := idx("client."+key, i)
			s, ok := asString(item)
			if !ok {
				return valErr(p, "must be a string")
			}
			if strings.TrimSpace(s) == "" {
				return valErr(p, "must not be empty")
			}
			if seen[s] {
				return valErr(p, fmt.Sprintf("duplicate name %q", s))
			}
			seen[s] = true
		}
	}

	if rawEv, ok := obj["events"]; ok {
		arr, ok := rawEv.([]any)
		if !ok {
			return valErr("client.events", "must be an array")
		}
		seen := map[string]bool{}
		for i, item := range arr {
			p := idx("client.events", i)
			name, err := v.validateEvent(p, item)
			if err != nil {
				return err
			}
			if seen[name] {
				return valErr(p+".name", fmt.Sprintf("duplicate event name %q", name))
			}
			seen[name] = true
		}
	}
	return nil
}
