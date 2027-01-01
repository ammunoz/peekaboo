package ingest

import (
	"bytes"
	"encoding/json"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/ammunoz/peekaboo/internal/feedback"
	"github.com/ammunoz/peekaboo/internal/manifest"
	"github.com/ammunoz/peekaboo/internal/store"
)

// Client ingest limits.
const (
	MaxBodyBytes    = 32768
	MaxRecordBytes  = 16 * 1024
	MaxBatchRecords = 40
	MaxMessageBytes = 1024
	MaxStringBytes  = 256
	MaxOldMS        = 7 * 24 * 60 * 60 * 1000 // 7 days (contracts §4)
	MaxFutureMS     = 5 * 60 * 1000
)

var (
	hex32Re      = regexp.MustCompile(`^[0-9a-f]{32}$`)
	opaqueRe     = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	stageRe      = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)
	reservedKeys = map[string]bool{
		"name": true, "player_name": true, "display_name": true, "username": true,
		"code": true, "lobby_code": true, "room_code": true, "ip": true,
		"ip_address": true, "address": true, "token": true, "session_token": true,
		"email": true,
	}
	diagnosticTypes = map[string]bool{
		"run_start": true, "run_end": true, "error": true, "unclean_exit": true,
		"frame_rate": true, "load_time": true, "connection_failed": true,
		"disconnect": true, "device_info": true, "device_snapshot": true,
	}
)

type recordContext struct {
	GameVersion string
	Platform    string
	AppRunID    string
	InstallID   string
	RoomID      *string
	MatchID     *string
	Round       *int
}

type validatedRecord struct {
	RecordID string
	Type     string
	Time     int64
	ServerID string
	Class    string // diagnostics | analytics | feedback
	Ctx      recordContext
	Data     json.RawMessage
	DataObj  map[string]json.RawMessage
	Version  int           // for declared game.* events
	Feedback *feedbackData // nil for other types
}

// feedbackData is the validated payload of a feedback record.
type feedbackData struct {
	Form       *manifest.FeedbackForm
	Answers    []store.FeedbackAnswer
	HasComment bool
	Activity   string
	PromptID   string
}

// formLookup resolves a registered feedback form. A nil form with a nil error
// means the form version is not registered.
type formLookup func(id string, version int) (*manifest.FeedbackForm, error)

// validateRecord validates one raw record against the batch game and the
// game's current manifest. It returns a rejection code ("" when valid), or an
// error when a lookup fails and the client should retry.
func validateRecord(raw json.RawMessage, batchGameID string, m *manifest.Manifest, nowMS int64, forms formLookup) (*validatedRecord, string, error) {
	// Per-record size limit (16 KiB serialised).
	if len(raw) > MaxRecordBytes {
		return nil, "too_large", nil
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, raw); err != nil {
		return nil, "invalid", nil
	}
	if compact.Len() > MaxRecordBytes {
		return nil, "too_large", nil
	}
	obj, ok := decodeRawObject(compact.Bytes())
	if !ok {
		return nil, "bad_type", nil
	}
	if code := validateExact(obj, []string{"record_id", "type", "time", "game_id", "server_id", "context", "data"}, nil); code != "" {
		return nil, code, nil
	}
	recID, code := reqString(obj, "record_id", MaxStringBytes)
	if code != "" {
		return nil, code, nil
	}
	if !hex32Re.MatchString(recID) {
		return nil, "bad_record_id", nil
	}
	typ, code := reqString(obj, "type", MaxStringBytes)
	if code != "" {
		return nil, code, nil
	}
	if typ == "" {
		return nil, "bad_type", nil
	}
	ts, code := reqInt(obj, "time")
	if code != "" {
		return nil, code, nil
	}
	if ts <= 0 || ts > nowMS+MaxFutureMS || ts < nowMS-MaxOldMS {
		return nil, "bad_time", nil
	}
	gid, code := reqString(obj, "game_id", MaxStringBytes)
	if code != "" {
		return nil, code, nil
	}
	if gid != batchGameID {
		return nil, "game_mismatch", nil
	}
	serverID, code := reqString(obj, "server_id", MaxStringBytes)
	if code != "" {
		return nil, code, nil
	}
	if !opaqueRe.MatchString(serverID) {
		return nil, "bad_server_id", nil
	}

	ctxObj, ok := decodeRawObject(obj["context"])
	if !ok {
		return nil, "bad_type", nil
	}
	if code := validateExact(ctxObj,
		[]string{"game_version", "platform", "app_run_id", "install_id", "room_id", "match_id", "round"}, nil); code != "" {
		return nil, code, nil
	}
	var ctx recordContext
	ctx.GameVersion, code = reqString(ctxObj, "game_version", MaxStringBytes)
	if code != "" {
		return nil, code, nil
	}
	ctx.Platform, code = reqString(ctxObj, "platform", MaxStringBytes)
	if code != "" {
		return nil, code, nil
	}
	ctx.AppRunID, code = reqString(ctxObj, "app_run_id", MaxStringBytes)
	if code != "" {
		return nil, code, nil
	}
	if !hex32Re.MatchString(ctx.AppRunID) {
		return nil, "bad_app_run_id", nil
	}
	ctx.InstallID, code = reqString(ctxObj, "install_id", MaxStringBytes)
	if code != "" {
		return nil, code, nil
	}
	if !hex32Re.MatchString(ctx.InstallID) {
		return nil, "bad_install_id", nil
	}
	ctx.RoomID, code = optNullableID(ctxObj, "room_id")
	if code != "" {
		return nil, code, nil
	}
	ctx.MatchID, code = optNullableID(ctxObj, "match_id")
	if code != "" {
		return nil, code, nil
	}
	ctx.Round, code = optNullableRound(ctxObj, "round")
	if code != "" {
		return nil, code, nil
	}

	dataObj, ok := decodeRawObject(obj["data"])
	if !ok {
		return nil, "bad_type", nil
	}

	v := &validatedRecord{
		RecordID: recID,
		Type:     typ,
		Time:     ts,
		ServerID: serverID,
		Ctx:      ctx,
		Data:     json.RawMessage(compactData(obj["data"])),
		DataObj:  dataObj,
	}

	switch {
	case diagnosticTypes[typ]:
		v.Class = "diagnostics"
		if code := validateDiagnosticData(typ, dataObj); code != "" {
			return nil, code, nil
		}
	case typ == "screen_view" || typ == "funnel_step":
		v.Class = "analytics"
		if code := validateAnalyticsName(typ, dataObj, m); code != "" {
			return nil, code, nil
		}
	case typ == "feedback.submitted":
		v.Class = "feedback"
		fb, code, err := validateFeedbackData(typ, dataObj, forms)
		if err != nil {
			return nil, "", err
		}
		if code != "" {
			return nil, code, nil
		}
		v.Feedback = fb
	case typ == "feedback.shown":
		v.Class = "analytics"
		if !analyticsAvailable(m) {
			return nil, "analytics_unavailable", nil
		}
		fb, code, err := validateFeedbackData(typ, dataObj, forms)
		if err != nil {
			return nil, "", err
		}
		if code != "" {
			return nil, code, nil
		}
		v.Feedback = fb
	case strings.HasPrefix(typ, "game."):
		v.Class = "analytics"
		ver, code := validateCustomEvent(typ, dataObj, m)
		if code != "" {
			return nil, code, nil
		}
		v.Version = ver
	default:
		return nil, "unknown_type", nil
	}
	return v, "", nil
}

func validateFeedbackData(typ string, obj map[string]json.RawMessage, forms formLookup) (*feedbackData, string, error) {
	var code string
	if typ == "feedback.submitted" {
		code = validateExact(obj, []string{"form", "version", "answers"}, []string{"activity", "prompt_id"})
	} else {
		code = validateExact(obj, []string{"form", "version", "prompt_id"}, []string{"activity"})
	}
	if code != "" {
		return nil, code, nil
	}
	formID, code := reqString(obj, "form", MaxStringBytes)
	if code != "" {
		return nil, code, nil
	}
	version, code := reqInt(obj, "version")
	if code != "" {
		return nil, code, nil
	}
	if version < 1 || version > math.MaxInt32 {
		return nil, "undeclared_form", nil
	}
	activity, _, code := optString(obj, "activity", MaxStringBytes)
	if code != "" {
		return nil, code, nil
	}
	var promptID string
	if _, ok := obj["prompt_id"]; ok {
		s, code := reqString(obj, "prompt_id", MaxStringBytes)
		if code != "" {
			return nil, code, nil
		}
		if !hex32Re.MatchString(s) {
			return nil, "bad_prompt_id", nil
		}
		promptID = s
	}
	if forms == nil {
		return nil, "undeclared_form", nil
	}
	form, err := forms(formID, int(version))
	if err != nil {
		return nil, "", err
	}
	if form == nil {
		return nil, "undeclared_form", nil
	}
	fb := &feedbackData{Form: form, Activity: activity, PromptID: promptID}
	if typ == "feedback.submitted" {
		answers, ok := decodeRawObject(obj["answers"])
		if !ok {
			return nil, "bad_type", nil
		}
		out, hasComment, code := feedback.Validate(form, answers)
		if code != "" {
			return nil, code, nil
		}
		fb.Answers = out
		fb.HasComment = hasComment
	}
	return fb, "", nil
}

func compactData(raw json.RawMessage) []byte {
	var b bytes.Buffer
	if err := json.Compact(&b, raw); err != nil {
		return raw
	}
	return b.Bytes()
}

func decodeRawObject(raw []byte) (map[string]json.RawMessage, bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	var m map[string]json.RawMessage
	if err := dec.Decode(&m); err != nil || m == nil {
		return nil, false
	}
	if err := dec.Decode(new(any)); err == nil {
		return nil, false
	}
	return m, true
}

// validateExact enforces closed objects: unknown keys and missing required
// keys are rejected.
func validateExact(obj map[string]json.RawMessage, required, optional []string) string {
	allowed := make(map[string]bool, len(required)+len(optional))
	for _, k := range required {
		allowed[k] = true
	}
	for _, k := range optional {
		allowed[k] = true
	}
	for k := range obj {
		if !allowed[k] {
			return "unknown_field"
		}
	}
	for _, k := range required {
		if _, ok := obj[k]; !ok {
			return "missing_field"
		}
	}
	return ""
}

func isNullRaw(raw json.RawMessage) bool {
	return strings.TrimSpace(string(raw)) == "null"
}

func reqString(obj map[string]json.RawMessage, key string, max int) (string, string) {
	raw, ok := obj[key]
	if !ok {
		return "", "missing_field"
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", "bad_type"
	}
	if len(s) > max {
		return "", "string_too_long"
	}
	return s, ""
}

func optString(obj map[string]json.RawMessage, key string, max int) (string, bool, string) {
	raw, ok := obj[key]
	if !ok {
		return "", false, ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", false, "bad_type"
	}
	if len(s) > max {
		return "", false, "string_too_long"
	}
	return s, true, ""
}

func reqInt(obj map[string]json.RawMessage, key string) (int64, string) {
	raw, ok := obj[key]
	if !ok {
		return 0, "missing_field"
	}
	var n json.Number
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return 0, "bad_type"
	}
	n, ok = v.(json.Number)
	if !ok {
		return 0, "bad_type"
	}
	i, err := strconv.ParseInt(n.String(), 10, 64)
	if err != nil {
		return 0, "bad_type"
	}
	return i, ""
}

func optInt(obj map[string]json.RawMessage, key string) (int64, bool, string) {
	if _, ok := obj[key]; !ok {
		return 0, false, ""
	}
	n, code := reqInt(obj, key)
	if code != "" {
		return 0, false, code
	}
	return n, true, ""
}

func optFloat(obj map[string]json.RawMessage, key string) (float64, bool, string) {
	if _, ok := obj[key]; !ok {
		return 0, false, ""
	}
	f, code := reqFloat(obj, key)
	if code != "" {
		return 0, false, code
	}
	return f, true, ""
}

func reqFloat(obj map[string]json.RawMessage, key string) (float64, string) {
	raw, ok := obj[key]
	if !ok {
		return 0, "missing_field"
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return 0, "bad_type"
	}
	n, ok := v.(json.Number)
	if !ok {
		return 0, "bad_type"
	}
	f, err := n.Float64()
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, "bad_type"
	}
	return f, ""
}

func optNullableID(obj map[string]json.RawMessage, key string) (*string, string) {
	raw, ok := obj[key]
	if !ok {
		return nil, "missing_field"
	}
	if isNullRaw(raw) {
		return nil, ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, "bad_type"
	}
	if !opaqueRe.MatchString(s) {
		return nil, "bad_type"
	}
	return &s, ""
}

func optNullableRound(obj map[string]json.RawMessage, key string) (*int, string) {
	raw, ok := obj[key]
	if !ok {
		return nil, "missing_field"
	}
	if isNullRaw(raw) {
		return nil, ""
	}
	i, code := reqInt(obj, key)
	if code != "" {
		return nil, "bad_type"
	}
	if i < 0 || i > math.MaxInt32 {
		return nil, "bad_type"
	}
	v := int(i)
	return &v, ""
}

func reqBool(obj map[string]json.RawMessage, key string) (bool, string) {
	raw, ok := obj[key]
	if !ok {
		return false, "missing_field"
	}
	var b bool
	if err := json.Unmarshal(raw, &b); err != nil {
		return false, "bad_type"
	}
	return b, ""
}

// reservedInRaw walks a JSON value and rejects reserved keys and over-long
// strings. Known breadcrumb entry fields (kind, name, data) are allowed at the
// entry level; data itself is checked normally.
func reservedInRaw(raw json.RawMessage, maxString int) string {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return "bad_type"
	}
	return walkReserved(v, maxString, 0)
}

func walkReserved(v any, maxString int, depth int) string {
	if depth > 16 {
		return "bad_type"
	}
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			if reservedKeys[k] {
				return "reserved_key"
			}
			if code := walkReserved(val, maxString, depth+1); code != "" {
				return code
			}
		}
	case []any:
		for _, item := range x {
			if code := walkReserved(item, maxString, depth+1); code != "" {
				return code
			}
		}
	case string:
		if maxString > 0 && len(x) > maxString {
			return "string_too_long"
		}
	case json.Number:
		f, err := x.Float64()
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return "bad_type"
		}
	}
	return ""
}

func checkReservedData(dataObj map[string]json.RawMessage) string {
	for k, raw := range dataObj {
		if reservedKeys[k] {
			return "reserved_key"
		}
		// breadcrumbs entries use "name" for the breadcrumb label and are
		// validated (including their data) by validateBreadcrumbs.
		if k == "breadcrumbs" {
			continue
		}
		if code := reservedInRaw(raw, 0); code != "" {
			return code
		}
	}
	return ""
}

func validateStack(raw json.RawMessage) (int, string) {
	var arr []json.RawMessage
	if err := json.Unmarshal(raw, &arr); err != nil {
		return 0, "bad_type"
	}
	if len(arr) > 24 {
		return 0, "too_many_frames"
	}
	for _, item := range arr {
		var s string
		if err := json.Unmarshal(item, &s); err != nil {
			return 0, "bad_type"
		}
		if len(s) > MaxStringBytes {
			return 0, "string_too_long"
		}
	}
	return len(arr), ""
}

func validateBreadcrumbs(raw json.RawMessage) string {
	var arr []json.RawMessage
	if err := json.Unmarshal(raw, &arr); err != nil {
		return "bad_type"
	}
	if len(arr) > 20 {
		return "too_many_breadcrumbs"
	}
	for _, item := range arr {
		obj, ok := decodeRawObject(item)
		if !ok {
			return "bad_type"
		}
		// Breadcrumb entries use kind/name/data; "name" here is the
		// breadcrumb label, not a player name.
		for k := range obj {
			if k != "kind" && k != "name" && k != "data" {
				if reservedKeys[k] {
					return "reserved_key"
				}
				return "unknown_field"
			}
		}
		if _, code := reqString(obj, "kind", MaxStringBytes); code != "" {
			return code
		}
		if _, code := reqString(obj, "name", MaxStringBytes); code != "" {
			return code
		}
		if rawData, ok := obj["data"]; ok {
			if isNullRaw(rawData) {
				continue
			}
			if _, ok := decodeRawObject(rawData); !ok {
				return "bad_type"
			}
			if code := reservedInRaw(rawData, MaxStringBytes); code != "" {
				return code
			}
		}
	}
	return ""
}

func validateDiagnosticData(typ string, obj map[string]json.RawMessage) string {
	if code := checkReservedData(obj); code != "" {
		return code
	}
	switch typ {
	case "run_start":
		return validateExact(obj, nil, nil)
	case "run_end":
		if code := validateExact(obj, []string{"reason"}, nil); code != "" {
			return code
		}
		_, code := reqString(obj, "reason", MaxStringBytes)
		return code
	case "error":
		req := []string{"kind", "message", "function", "file", "line", "fingerprint", "occurrences", "stack", "breadcrumbs"}
		if code := validateExact(obj, req, nil); code != "" {
			return code
		}
		if _, code := reqString(obj, "kind", MaxStringBytes); code != "" {
			return code
		}
		if _, code := reqString(obj, "message", MaxMessageBytes); code != "" {
			return code
		}
		if _, code := reqString(obj, "function", MaxStringBytes); code != "" {
			return code
		}
		if _, code := reqString(obj, "file", MaxStringBytes); code != "" {
			return code
		}
		line, code := reqInt(obj, "line")
		if code != "" {
			return code
		}
		if line < 0 {
			return "bad_type"
		}
		if _, code := reqString(obj, "fingerprint", MaxStringBytes); code != "" {
			return code
		}
		occ, code := reqInt(obj, "occurrences")
		if code != "" {
			return code
		}
		if occ < 1 {
			return "bad_type"
		}
		if _, code := validateStack(obj["stack"]); code != "" {
			return code
		}
		return validateBreadcrumbs(obj["breadcrumbs"])
	case "unclean_exit":
		if code := validateExact(obj, []string{"previous_app_run_id", "last_screen", "breadcrumbs"}, nil); code != "" {
			return code
		}
		prev, code := reqString(obj, "previous_app_run_id", MaxStringBytes)
		if code != "" {
			return code
		}
		if !hex32Re.MatchString(prev) {
			return "bad_app_run_id"
		}
		if _, code := reqString(obj, "last_screen", MaxStringBytes); code != "" {
			return code
		}
		return validateBreadcrumbs(obj["breadcrumbs"])
	case "frame_rate":
		req := []string{"scene", "window_s", "frames", "fps_p50", "fps_p95", "worst_frame_ms"}
		if code := validateExact(obj, req, nil); code != "" {
			return code
		}
		if _, code := reqString(obj, "scene", MaxStringBytes); code != "" {
			return code
		}
		window, code := reqFloat(obj, "window_s")
		if code != "" {
			return code
		}
		if window <= 0 {
			return "bad_type"
		}
		frames, code := reqInt(obj, "frames")
		if code != "" {
			return code
		}
		if frames < 0 {
			return "bad_type"
		}
		for _, key := range []string{"fps_p50", "fps_p95", "worst_frame_ms"} {
			v, code := reqFloat(obj, key)
			if code != "" {
				return code
			}
			if v < 0 {
				return "bad_type"
			}
		}
		return ""
	case "load_time":
		if code := validateExact(obj, []string{"stage", "ms"}, nil); code != "" {
			return code
		}
		stage, code := reqString(obj, "stage", MaxStringBytes)
		if code != "" {
			return code
		}
		if !stageRe.MatchString(stage) {
			return "bad_type"
		}
		ms, code := reqInt(obj, "ms")
		if code != "" {
			return code
		}
		if ms < 0 {
			return "bad_type"
		}
		return ""
	case "connection_failed":
		if code := validateExact(obj, []string{"stage", "reason", "elapsed_ms", "attempt"}, nil); code != "" {
			return code
		}
		if _, code := reqString(obj, "stage", MaxStringBytes); code != "" {
			return code
		}
		if _, code := reqString(obj, "reason", MaxStringBytes); code != "" {
			return code
		}
		elapsed, code := reqInt(obj, "elapsed_ms")
		if code != "" {
			return code
		}
		if elapsed < 0 {
			return "bad_type"
		}
		attempt, code := reqInt(obj, "attempt")
		if code != "" {
			return code
		}
		if attempt < 1 {
			return "bad_type"
		}
		return ""
	case "disconnect":
		if code := validateExact(obj, []string{"reason", "initiated_by"}, nil); code != "" {
			return code
		}
		if _, code := reqString(obj, "reason", MaxStringBytes); code != "" {
			return code
		}
		_, code := reqString(obj, "initiated_by", MaxStringBytes)
		return code
	case "device_info":
		if code := validateExact(obj, []string{"device_type", "os_family"}, nil); code != "" {
			return code
		}
		if _, code := reqString(obj, "device_type", MaxStringBytes); code != "" {
			return code
		}
		_, code := reqString(obj, "os_family", MaxStringBytes)
		return code
	case "device_snapshot":
		keys := []string{
			"os_version", "device_model", "cpu_name", "gpu_name", "gpu_vendor",
			"graphics_api_version", "ram_bucket", "gpu_type", "graphics_api",
			"renderer", "vsync", "cpu_cores", "screen_w", "screen_h",
			"window_w", "window_h", "screen_dpi", "refresh_hz", "screen_scale",
		}
		if code := validateExact(obj, nil, keys); code != "" {
			return code
		}
		for _, key := range []string{
			"os_version", "device_model", "cpu_name", "gpu_name", "gpu_vendor",
			"graphics_api_version",
		} {
			if _, _, code := optString(obj, key, MaxStringBytes); code != "" {
				return code
			}
		}
		enums := map[string][]string{
			"ram_bucket":   {"<4GB", "4-8GB", "8-16GB", "16-32GB", "32GB+"},
			"gpu_type":     {"integrated", "discrete", "virtual", "cpu", "other"},
			"graphics_api": {"vulkan", "d3d12", "metal", "opengl3", "other"},
			"renderer":     {"forward_plus", "mobile", "gl_compatibility"},
			"vsync":        {"disabled", "enabled", "adaptive", "mailbox"},
		}
		for key, allowed := range enums {
			s, present, code := optString(obj, key, MaxStringBytes)
			if code != "" {
				return code
			}
			if present && !contains(allowed, s) {
				return "bad_type"
			}
		}
		ranges := map[string][2]int64{
			"cpu_cores":  {1, 1024},
			"screen_w":   {1, 65536},
			"screen_h":   {1, 65536},
			"window_w":   {1, 65536},
			"window_h":   {1, 65536},
			"screen_dpi": {1, 10000},
			"refresh_hz": {1, 10000},
		}
		for key, bounds := range ranges {
			n, present, code := optInt(obj, key)
			if code != "" {
				return code
			}
			if present && (n < bounds[0] || n > bounds[1]) {
				return "bad_type"
			}
		}
		scale, present, code := optFloat(obj, "screen_scale")
		if code != "" {
			return code
		}
		if present && (scale <= 0 || scale > 10) {
			return "bad_type"
		}
		return ""
	}
	return "unknown_type"
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func analyticsAvailable(m *manifest.Manifest) bool {
	return m != nil && m.Client != nil && m.Client.Consent.Analytics != ""
}

func validateAnalyticsName(typ string, obj map[string]json.RawMessage, m *manifest.Manifest) string {
	if !analyticsAvailable(m) {
		return "analytics_unavailable"
	}
	if code := checkReservedData(obj); code != "" {
		return code
	}
	switch typ {
	case "screen_view":
		if code := validateExact(obj, []string{"screen"}, []string{"previous"}); code != "" {
			return code
		}
		screen, code := reqString(obj, "screen", MaxStringBytes)
		if code != "" {
			return code
		}
		if !contains(m.Client.Screens, screen) {
			return "undeclared_screen"
		}
		if prev, present, code := optString(obj, "previous", MaxStringBytes); code != "" {
			return code
		} else if present && !contains(m.Client.Screens, prev) {
			return "undeclared_screen"
		}
		return ""
	case "funnel_step":
		if code := validateExact(obj, []string{"step"}, nil); code != "" {
			return code
		}
		step, code := reqString(obj, "step", MaxStringBytes)
		if code != "" {
			return code
		}
		if !contains(m.Client.Funnel, step) {
			return "undeclared_funnel"
		}
		return ""
	}
	return "unknown_type"
}

func findEventDecl(m *manifest.Manifest, name string) *manifest.EventDecl {
	if m == nil {
		return nil
	}
	// Client-declared events take precedence over top-level declarations.
	if m.Client != nil {
		for i := range m.Client.Events {
			if m.Client.Events[i].Name == name {
				return &m.Client.Events[i]
			}
		}
	}
	for i := range m.Events {
		if m.Events[i].Name == name {
			return &m.Events[i]
		}
	}
	return nil
}

func validateCustomEvent(typ string, obj map[string]json.RawMessage, m *manifest.Manifest) (int, string) {
	if !analyticsAvailable(m) {
		return 0, "analytics_unavailable"
	}
	if code := checkReservedData(obj); code != "" {
		return 0, code
	}
	decl := findEventDecl(m, typ)
	if decl == nil {
		return 0, "undeclared_event"
	}
	for k, raw := range obj {
		field, ok := decl.Props[k]
		if !ok {
			return 0, "undeclared_prop"
		}
		if code := validateFieldValue(field, raw); code != "" {
			return 0, code
		}
	}
	ver := decl.Version
	if ver <= 0 {
		ver = 1
	}
	return ver, ""
}

func validateFieldValue(f manifest.Field, raw json.RawMessage) string {
	switch f.Type {
	case manifest.TypeBool:
		if _, code := reqBool(map[string]json.RawMessage{"v": raw}, "v"); code != "" {
			return "bad_type"
		}
		return ""
	case manifest.TypeInt:
		if _, code := reqInt(map[string]json.RawMessage{"v": raw}, "v"); code != "" {
			return "bad_type"
		}
		return ""
	case manifest.TypeFloat:
		if _, code := reqFloat(map[string]json.RawMessage{"v": raw}, "v"); code != "" {
			return "bad_type"
		}
		return ""
	case manifest.TypeString:
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return "bad_type"
		}
		if f.MaxLen != nil && len([]rune(s)) > *f.MaxLen {
			return "string_too_long"
		}
		if len(s) > MaxStringBytes {
			return "string_too_long"
		}
		return ""
	case manifest.TypeEnum:
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return "bad_type"
		}
		if !contains(f.Values, s) {
			return "bad_type"
		}
		return ""
	}
	return "bad_type"
}

// nowWithin is a small helper kept for clarity in tests.
func nowWithin(ts, now int64) bool {
	return ts > 0 && ts <= now+MaxFutureMS && ts >= now-MaxOldMS
}

var _ = time.Now
