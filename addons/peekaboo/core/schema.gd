extends RefCounted

# Manifest loading, defaults, limits, reserved keys and capability negotiation.
# Mirrors internal/manifest for the addon side. Use via preload.

const MAX_SIZE := 256 * 1024
const RESERVED_KEYS := [
	"name", "player_name", "display_name", "username", "code", "lobby_code",
	"room_code", "ip", "ip_address", "address", "token", "session_token", "email",
]
const ALLOWED_CAPABILITIES := [
	"rooms", "players", "matches", "scores", "participation", "custom_events", "commands",
	"feedback",
]
const ALLOWED_STANDARD_COMMANDS := [
	"kick", "message", "close_room", "end_round", "drain", "maintenance",
]
# Wire capability names offered in hello. Manifest `custom_events` maps to wire `events`.
const WIRE_SUPPORTED := {
	"core": 1, "gauges": 1, "events": 1, "commands": 1, "error_capture": 1,
	"rooms": 1, "players": 1, "matches": 1, "scores": 1, "participation": 1,
	"feedback": 1,
}
const MAX_ROOM_FIELDS := 24
const MAX_PLAYER_FIELDS := 16
const MAX_EVENT_PROPS := 16
const MAX_METRICS := 128
const MAX_COMMANDS := 32
const MAX_COMMAND_ARGS := 32
const MAX_FEEDBACK_FORMS := 16
const MAX_FEEDBACK_QUESTIONS := 16
const MAX_FEEDBACK_LABEL := 200
const MAX_FEEDBACK_STRING_LEN := 1000
const MAX_FEEDBACK_STRING_SUM := 2000
const MAX_FEEDBACK_ENUM_VALUES := 12
const MAX_FEEDBACK_ENUM_BYTES := 64
const MAX_FEEDBACK_VERSION := 1000000
const MAX_FEEDBACK_NUMBER_VALUE := 1000000000
const FIELD_TYPES := ["bool", "int", "float", "string", "enum"]
const STAT_TYPES := ["bool", "int", "float", "string", "enum", "number", "flag"]

static var _game_id_re: RegEx = null
static var _feedback_id_re: RegEx = null

static func _game_id_regex() -> RegEx:
	if _game_id_re == null:
		_game_id_re = RegEx.new()
		_game_id_re.compile("^[a-z][a-z0-9-]{1,31}$")
	return _game_id_re

static func _feedback_id_regex() -> RegEx:
	if _feedback_id_re == null:
		_feedback_id_re = RegEx.new()
		_feedback_id_re.compile("^[a-z][a-z0-9_]{0,31}$")
	return _feedback_id_re

static func is_reserved_key(key: String) -> bool:
	return RESERVED_KEYS.has(key.to_lower())

# Recursively find a reserved key in a payload. Returns "" when clean.
static func find_reserved_key(value, path: String = "") -> String:
	if typeof(value) == TYPE_DICTIONARY:
		for k in value.keys():
			var ks := str(k)
			var p := ks if path.is_empty() else path + "." + ks
			if is_reserved_key(ks):
				return p
			var found := find_reserved_key(value[k], p)
			if not found.is_empty():
				return found
	elif typeof(value) == TYPE_ARRAY:
		for i in range(value.size()):
			var found := find_reserved_key(value[i], "%s.%d" % [path, i])
			if not found.is_empty():
				return found
	return ""

static func _is_int(v) -> bool:
	if typeof(v) == TYPE_INT:
		return true
	if typeof(v) == TYPE_FLOAT:
		return is_finite(v) and float(v) == floor(float(v))
	return false

static func _is_number(v) -> bool:
	return typeof(v) == TYPE_INT or (typeof(v) == TYPE_FLOAT and is_finite(float(v)))

static func _val_err(path: String, msg: String) -> Dictionary:
	return {"ok": false, "path": path, "error": path + ": " + msg if not path.is_empty() else msg, "manifest": null}

static func _join(path: String, key: String) -> String:
	return key if path.is_empty() else path + "." + key

static func _check_closed(path: String, obj: Dictionary, allowed: Array) -> Dictionary:
	for k in obj.keys():
		if not allowed.has(str(k)):
			return _val_err(_join(path, str(k)), "unknown field")
	return {}

static func _non_empty_string(v) -> bool:
	return typeof(v) == TYPE_STRING and not String(v).strip_edges().is_empty()

static func _validate_field_def(path: String, obj: Dictionary, allow_stat_alias: bool) -> Dictionary:
	if not obj.has("type"):
		return _val_err(_join(path, "type"), "missing required field")
	if typeof(obj["type"]) != TYPE_STRING:
		return _val_err(_join(path, "type"), "must be a string")
	var typ: String = obj["type"]
	var is_field := FIELD_TYPES.has(typ)
	var is_stat := allow_stat_alias and (typ == "number" or typ == "flag")
	if not is_field and not is_stat:
		return _val_err(_join(path, "type"), "unknown type \"%s\"" % typ)
	var has_max_len := obj.has("max_len")
	var has_values := obj.has("values")
	if typ == "string":
		if not has_max_len:
			return _val_err(_join(path, "max_len"), "string fields require max_len")
	elif typ == "enum":
		if not has_values:
			return _val_err(_join(path, "values"), "enum fields require values")
	else:
		if has_max_len:
			return _val_err(_join(path, "max_len"), "not allowed for type \"%s\"" % typ)
		if has_values:
			return _val_err(_join(path, "values"), "not allowed for type \"%s\"" % typ)
	if has_max_len:
		if not _is_int(obj["max_len"]):
			return _val_err(_join(path, "max_len"), "must be an integer")
		if int(obj["max_len"]) <= 0:
			return _val_err(_join(path, "max_len"), "must be positive")
	if has_values:
		if typeof(obj["values"]) != TYPE_ARRAY:
			return _val_err(_join(path, "values"), "must be an array")
		var arr: Array = obj["values"]
		if arr.is_empty():
			return _val_err(_join(path, "values"), "must not be empty")
		var seen := {}
		for i in range(arr.size()):
			if typeof(arr[i]) != TYPE_STRING:
				return _val_err("%s.%d" % [_join(path, "values"), i], "must be a string")
			if String(arr[i]).is_empty():
				return _val_err("%s.%d" % [_join(path, "values"), i], "must not be empty")
			if seen.has(arr[i]):
				return _val_err("%s.%d" % [_join(path, "values"), i], "duplicate value")
			seen[arr[i]] = true
	if obj.has("optional") and typeof(obj["optional"]) != TYPE_BOOL:
		return _val_err(_join(path, "optional"), "must be a boolean")
	return {}

static func _validate_field_map(path: String, raw, cap: int) -> Dictionary:
	if typeof(raw) != TYPE_DICTIONARY:
		return _val_err(path, "must be an object")
	var obj: Dictionary = raw
	if obj.size() > cap:
		return _val_err(path, "at most %d fields allowed" % cap)
	for k in obj.keys():
		var ks := str(k)
		var p := _join(path, ks)
		if ks.is_empty():
			return _val_err(path, "field key must not be empty")
		if is_reserved_key(ks):
			return _val_err(p, "reserved key \"%s\"" % ks)
		if typeof(obj[k]) != TYPE_DICTIONARY:
			return _val_err(p, "must be an object")
		var fobj: Dictionary = obj[k]
		var closed := _check_closed(p, fobj, ["type", "max_len", "values", "label", "optional"])
		if not closed.is_empty():
			return closed
		if fobj.has("label") and typeof(fobj["label"]) != TYPE_STRING:
			return _val_err(_join(p, "label"), "must be a string")
		var fd := _validate_field_def(p, fobj, false)
		if not fd.is_empty():
			return fd
	return {}

static func _validate_activity(path: String, item) -> Dictionary:
	if typeof(item) != TYPE_DICTIONARY:
		return _val_err(path, "must be an object")
	var obj: Dictionary = item
	var closed := _check_closed(path, obj, ["id", "label", "rules_version", "score_direction", "stats"])
	if not closed.is_empty():
		return closed
	if not _non_empty_string(obj.get("id", null)):
		return _val_err(_join(path, "id"), "missing or empty")
	if not _non_empty_string(obj.get("rules_version", null)):
		return _val_err(_join(path, "rules_version"), "missing or empty")
	if obj.has("label") and typeof(obj["label"]) != TYPE_STRING:
		return _val_err(_join(path, "label"), "must be a string")
	if obj.has("score_direction"):
		var sd = obj["score_direction"]
		if typeof(sd) != TYPE_STRING or (sd != "higher" and sd != "lower"):
			return _val_err(_join(path, "score_direction"), "must be \"higher\" or \"lower\"")
	if obj.has("stats"):
		if typeof(obj["stats"]) != TYPE_ARRAY:
			return _val_err(_join(path, "stats"), "must be an array")
		var seen := {}
		var arr: Array = obj["stats"]
		for i in range(arr.size()):
			var sp := "%s.%d" % [_join(path, "stats"), i]
			if typeof(arr[i]) != TYPE_DICTIONARY:
				return _val_err(sp, "must be an object")
			var sobj: Dictionary = arr[i]
			var sc := _check_closed(sp, sobj, ["key", "label", "type", "max_len", "values", "optional"])
			if not sc.is_empty():
				return sc
			if not _non_empty_string(sobj.get("key", null)):
				return _val_err(_join(sp, "key"), "missing or empty")
			var key: String = sobj["key"]
			if is_reserved_key(key):
				return _val_err(_join(sp, "key"), "reserved key \"%s\"" % key)
			if seen.has(key):
				return _val_err(_join(sp, "key"), "duplicate stat key \"%s\"" % key)
			seen[key] = true
			if sobj.has("label") and typeof(sobj["label"]) != TYPE_STRING:
				return _val_err(_join(sp, "label"), "must be a string")
			var fd := _validate_field_def(sp, sobj, true)
			if not fd.is_empty():
				return fd
	return {}

static func _validate_event(path: String, item) -> Dictionary:
	if typeof(item) != TYPE_DICTIONARY:
		return _val_err(path, "must be an object")
	var obj: Dictionary = item
	var closed := _check_closed(path, obj, ["name", "version", "props"])
	if not closed.is_empty():
		return closed
	if not _non_empty_string(obj.get("name", null)):
		return _val_err(_join(path, "name"), "missing or empty")
	var name: String = obj["name"]
	if not name.begins_with("game.") or name.length() <= 5:
		return _val_err(_join(path, "name"), "custom event names must start with \"game.\"")
	if obj.has("version"):
		if not _is_int(obj["version"]):
			return _val_err(_join(path, "version"), "must be an integer")
		if int(obj["version"]) < 1:
			return _val_err(_join(path, "version"), "must be at least 1")
	if obj.has("props"):
		if typeof(obj["props"]) != TYPE_DICTIONARY:
			return _val_err(_join(path, "props"), "must be an object")
		var pobj: Dictionary = obj["props"]
		if pobj.size() > MAX_EVENT_PROPS:
			return _val_err(_join(path, "props"), "at most %d props allowed" % MAX_EVENT_PROPS)
		for k in pobj.keys():
			var ks := str(k)
			var p := _join(_join(path, "props"), ks)
			if ks.is_empty():
				return _val_err(_join(path, "props"), "prop key must not be empty")
			if is_reserved_key(ks):
				return _val_err(p, "reserved key \"%s\"" % ks)
			if typeof(pobj[k]) != TYPE_DICTIONARY:
				return _val_err(p, "must be an object")
			var fobj: Dictionary = pobj[k]
			var fc := _check_closed(p, fobj, ["type", "max_len", "values", "label", "optional"])
			if not fc.is_empty():
				return fc
			if fobj.has("label") and typeof(fobj["label"]) != TYPE_STRING:
				return _val_err(_join(p, "label"), "must be a string")
			var fd := _validate_field_def(p, fobj, false)
			if not fd.is_empty():
				return fd
	return {}

static func _validate_command(path: String, item) -> Dictionary:
	if typeof(item) != TYPE_DICTIONARY:
		return _val_err(path, "must be an object")
	var obj: Dictionary = item
	var closed := _check_closed(path, obj, ["name", "label", "scope", "role", "danger", "timeout_ms", "args"])
	if not closed.is_empty():
		return closed
	if not _non_empty_string(obj.get("name", null)):
		return _val_err(_join(path, "name"), "missing or empty")
	if obj.has("label") and typeof(obj["label"]) != TYPE_STRING:
		return _val_err(_join(path, "label"), "must be a string")
	var scope = obj.get("scope", null)
	if typeof(scope) != TYPE_STRING or not ["server", "room", "player"].has(scope):
		return _val_err(_join(path, "scope"), "must be \"server\", \"room\" or \"player\"")
	var role = obj.get("role", null)
	if typeof(role) != TYPE_STRING or not ["moderator", "operator", "owner"].has(role):
		return _val_err(_join(path, "role"), "must be \"moderator\", \"operator\" or \"owner\"")
	if obj.has("danger"):
		if typeof(obj["danger"]) != TYPE_STRING or not ["low", "medium", "high"].has(obj["danger"]):
			return _val_err(_join(path, "danger"), "must be \"low\", \"medium\" or \"high\"")
	if obj.has("timeout_ms"):
		if not _is_int(obj["timeout_ms"]):
			return _val_err(_join(path, "timeout_ms"), "must be an integer")
		if int(obj["timeout_ms"]) < 1000 or int(obj["timeout_ms"]) > 60000:
			return _val_err(_join(path, "timeout_ms"), "must be between 1000 and 60000")
	if obj.has("args"):
		return _validate_field_map(_join(path, "args"), obj["args"], MAX_COMMAND_ARGS)
	return {}

static func _check_closed_sorted(path: String, obj: Dictionary, allowed: Array) -> Dictionary:
	var keys: Array = obj.keys()
	keys.sort_custom(func(a, b): return str(a) < str(b))
	for k in keys:
		if not allowed.has(str(k)):
			return _val_err(_join(path, str(k)), "unknown field")
	return {}

static func _validate_feedback_label(path: String, obj: Dictionary) -> Dictionary:
	if not obj.has("label"):
		return {}
	var raw = obj["label"]
	if typeof(raw) != TYPE_STRING:
		return _val_err(_join(path, "label"), "must be a string")
	var s: String = raw
	if s.strip_edges().is_empty():
		return _val_err(_join(path, "label"), "must not be empty")
	if s.length() > MAX_FEEDBACK_LABEL:
		return _val_err(_join(path, "label"), "must be at most %d characters" % MAX_FEEDBACK_LABEL)
	return {}

static func _validate_feedback_form(path: String, item) -> Dictionary:
	if typeof(item) != TYPE_DICTIONARY:
		return {"error": _val_err(path, "must be an object"), "id": "", "version": 0}
	var obj: Dictionary = item
	var closed := _check_closed_sorted(path, obj, ["id", "version", "label", "headline", "anonymous", "questions"])
	if not closed.is_empty():
		return {"error": closed, "id": "", "version": 0}
	if not obj.has("id"):
		return {"error": _val_err(_join(path, "id"), "missing required field"), "id": "", "version": 0}
	if typeof(obj["id"]) != TYPE_STRING:
		return {"error": _val_err(_join(path, "id"), "must be a string"), "id": "", "version": 0}
	var id: String = obj["id"]
	if _feedback_id_regex().search(id) == null:
		return {"error": _val_err(_join(path, "id"), "must match ^[a-z][a-z0-9_]{0,31}$"), "id": "", "version": 0}
	if not obj.has("version"):
		return {"error": _val_err(_join(path, "version"), "missing required field"), "id": "", "version": 0}
	if not _is_int(obj["version"]):
		return {"error": _val_err(_join(path, "version"), "must be an integer"), "id": "", "version": 0}
	var version := int(obj["version"])
	if version < 1 or version > MAX_FEEDBACK_VERSION:
		return {"error": _val_err(_join(path, "version"), "must be between 1 and %d" % MAX_FEEDBACK_VERSION), "id": "", "version": 0}
	var label_err := _validate_feedback_label(path, obj)
	if not label_err.is_empty():
		return {"error": label_err, "id": "", "version": 0}
	if obj.has("anonymous") and typeof(obj["anonymous"]) != TYPE_BOOL:
		return {"error": _val_err(_join(path, "anonymous"), "must be a boolean"), "id": "", "version": 0}
	var headline := ""
	if obj.has("headline"):
		if typeof(obj["headline"]) != TYPE_STRING:
			return {"error": _val_err(_join(path, "headline"), "must be a string"), "id": "", "version": 0}
		headline = obj["headline"]
		if headline.strip_edges().is_empty():
			return {"error": _val_err(_join(path, "headline"), "must not be empty"), "id": "", "version": 0}
	if not obj.has("questions"):
		return {"error": _val_err(_join(path, "questions"), "missing required field"), "id": "", "version": 0}
	if typeof(obj["questions"]) != TYPE_ARRAY:
		return {"error": _val_err(_join(path, "questions"), "must be an array"), "id": "", "version": 0}
	var q_arr: Array = obj["questions"]
	if q_arr.is_empty():
		return {"error": _val_err(_join(path, "questions"), "must not be empty"), "id": "", "version": 0}
	if q_arr.size() > MAX_FEEDBACK_QUESTIONS:
		return {"error": _val_err(_join(path, "questions"), "at most %d questions allowed" % MAX_FEEDBACK_QUESTIONS), "id": "", "version": 0}
	var seen := {}
	var types := {}
	var max_len_sum := 0
	for i in range(q_arr.size()):
		var qp := "%s.%d" % [_join(path, "questions"), i]
		var qr := _validate_feedback_question(qp, q_arr[i])
		var qerr: Dictionary = qr["error"]
		if not qerr.is_empty():
			return {"error": qerr, "id": "", "version": 0}
		var key: String = qr["key"]
		var typ: String = qr["type"]
		if seen.has(key):
			return {"error": _val_err(_join(qp, "key"), "duplicate question key \"%s\"" % key), "id": "", "version": 0}
		seen[key] = true
		types[key] = typ
		max_len_sum += int(qr["max_len"])
	if max_len_sum > MAX_FEEDBACK_STRING_SUM:
		return {"error": _val_err(path, "total string max_len across questions must be at most %d" % MAX_FEEDBACK_STRING_SUM), "id": "", "version": 0}
	if not headline.is_empty():
		if not types.has(headline) or (types[headline] != "int" and types[headline] != "float"):
			return {"error": _val_err(_join(path, "headline"), "must name an int or float question in this form"), "id": "", "version": 0}
	return {"error": {}, "id": id, "version": version}

static func _validate_feedback_question(path: String, item) -> Dictionary:
	var result := {"error": {}, "key": "", "type": "", "max_len": 0}
	if typeof(item) != TYPE_DICTIONARY:
		result["error"] = _val_err(path, "must be an object")
		return result
	var obj: Dictionary = item
	var closed := _check_closed_sorted(path, obj, ["key", "type", "label", "min", "max", "max_len", "values"])
	if not closed.is_empty():
		result["error"] = closed
		return result
	if not obj.has("key"):
		result["error"] = _val_err(_join(path, "key"), "missing required field")
		return result
	if typeof(obj["key"]) != TYPE_STRING:
		result["error"] = _val_err(_join(path, "key"), "must be a string")
		return result
	var key: String = obj["key"]
	if _feedback_id_regex().search(key) == null:
		result["error"] = _val_err(_join(path, "key"), "must match ^[a-z][a-z0-9_]{0,31}$")
		return result
	if is_reserved_key(key):
		result["error"] = _val_err(_join(path, "key"), "reserved key \"%s\"" % key)
		return result
	if not obj.has("type"):
		result["error"] = _val_err(_join(path, "type"), "missing required field")
		return result
	if typeof(obj["type"]) != TYPE_STRING:
		result["error"] = _val_err(_join(path, "type"), "must be a string")
		return result
	var typ: String = obj["type"]
	if not ["bool", "int", "float", "string", "enum"].has(typ):
		result["error"] = _val_err(_join(path, "type"), "unknown type \"%s\"" % typ)
		return result
	var label_err := _validate_feedback_label(path, obj)
	if not label_err.is_empty():
		result["error"] = label_err
		return result
	var has_min := obj.has("min")
	var has_max := obj.has("max")
	var has_max_len := obj.has("max_len")
	var has_values := obj.has("values")
	match typ:
		"bool":
			for field in ["min", "max", "max_len", "values"]:
				if obj.has(field):
					result["error"] = _val_err(_join(path, field), "not allowed for type \"%s\"" % typ)
					return result
		"int", "float":
			if has_max_len:
				result["error"] = _val_err(_join(path, "max_len"), "not allowed for type \"%s\"" % typ)
				return result
			if has_values:
				result["error"] = _val_err(_join(path, "values"), "not allowed for type \"%s\"" % typ)
				return result
			if not has_min:
				result["error"] = _val_err(_join(path, "min"), "missing required field")
				return result
			if not has_max:
				result["error"] = _val_err(_join(path, "max"), "missing required field")
				return result
			if not _is_int(obj["min"]):
				result["error"] = _val_err(_join(path, "min"), "must be an integer")
				return result
			if not _is_int(obj["max"]):
				result["error"] = _val_err(_join(path, "max"), "must be an integer")
				return result
			var min_val := int(obj["min"])
			var max_val := int(obj["max"])
			if min_val < -MAX_FEEDBACK_NUMBER_VALUE or min_val > MAX_FEEDBACK_NUMBER_VALUE:
				result["error"] = _val_err(_join(path, "min"), "must be between -%d and %d" % [MAX_FEEDBACK_NUMBER_VALUE, MAX_FEEDBACK_NUMBER_VALUE])
				return result
			if max_val < -MAX_FEEDBACK_NUMBER_VALUE or max_val > MAX_FEEDBACK_NUMBER_VALUE:
				result["error"] = _val_err(_join(path, "max"), "must be between -%d and %d" % [MAX_FEEDBACK_NUMBER_VALUE, MAX_FEEDBACK_NUMBER_VALUE])
				return result
			if min_val >= max_val:
				result["error"] = _val_err(_join(path, "max"), "must be greater than min")
				return result
		"string":
			for field in ["min", "max", "values"]:
				if obj.has(field):
					result["error"] = _val_err(_join(path, field), "not allowed for type \"%s\"" % typ)
					return result
			if not has_max_len:
				result["error"] = _val_err(_join(path, "max_len"), "missing required field")
				return result
			if not _is_int(obj["max_len"]):
				result["error"] = _val_err(_join(path, "max_len"), "must be an integer")
				return result
			var max_len := int(obj["max_len"])
			if max_len < 1 or max_len > MAX_FEEDBACK_STRING_LEN:
				result["error"] = _val_err(_join(path, "max_len"), "must be between 1 and %d" % MAX_FEEDBACK_STRING_LEN)
				return result
			result["max_len"] = max_len
		"enum":
			for field in ["min", "max", "max_len"]:
				if obj.has(field):
					result["error"] = _val_err(_join(path, field), "not allowed for type \"%s\"" % typ)
					return result
			if not has_values:
				result["error"] = _val_err(_join(path, "values"), "missing required field")
				return result
			if typeof(obj["values"]) != TYPE_ARRAY:
				result["error"] = _val_err(_join(path, "values"), "must be an array")
				return result
			var values: Array = obj["values"]
			if values.size() < 2:
				result["error"] = _val_err(_join(path, "values"), "must have at least 2 values")
				return result
			if values.size() > MAX_FEEDBACK_ENUM_VALUES:
				result["error"] = _val_err(_join(path, "values"), "at most %d values allowed" % MAX_FEEDBACK_ENUM_VALUES)
				return result
			var seen_values := {}
			for i in range(values.size()):
				var vp := "%s.%d" % [_join(path, "values"), i]
				if typeof(values[i]) != TYPE_STRING:
					result["error"] = _val_err(vp, "must be a string")
					return result
				var s: String = values[i]
				if s.is_empty():
					result["error"] = _val_err(vp, "must not be empty")
					return result
				if s.to_utf8_buffer().size() > MAX_FEEDBACK_ENUM_BYTES:
					result["error"] = _val_err(vp, "must be at most %d bytes" % MAX_FEEDBACK_ENUM_BYTES)
					return result
				if seen_values.has(s):
					result["error"] = _val_err(vp, "duplicate value \"%s\"" % s)
					return result
				seen_values[s] = true
	result["key"] = key
	result["type"] = typ
	return result

static func validate_dict(root) -> Dictionary:
	if typeof(root) != TYPE_DICTIONARY:
		return _val_err("", "manifest must be a JSON object")
	var obj: Dictionary = root
	var closed := _check_closed("", obj, [
		"manifest_version", "game_id", "display_name", "capabilities", "player_identity",
		"labels", "activities", "round_flags", "metrics", "events", "room_fields",
		"player_fields", "commands", "standard_commands", "client", "reports", "feedback",
	])
	if not closed.is_empty():
		return closed

	# manifest_version
	if not obj.has("manifest_version"):
		return _val_err("manifest_version", "missing required field")
	if not _is_int(obj["manifest_version"]):
		return _val_err("manifest_version", "must be an integer")
	if int(obj["manifest_version"]) != 1:
		return _val_err("manifest_version", "unsupported version (must be 1)")

	# game_id
	if not obj.has("game_id"):
		return _val_err("game_id", "missing required field")
	if typeof(obj["game_id"]) != TYPE_STRING:
		return _val_err("game_id", "must be a string")
	if _game_id_regex().search(obj["game_id"]) == null:
		return _val_err("game_id", "must match ^[a-z][a-z0-9-]{1,31}$")

	# display_name
	if not obj.has("display_name"):
		return _val_err("display_name", "missing required field")
	if typeof(obj["display_name"]) != TYPE_STRING:
		return _val_err("display_name", "must be a string")
	if String(obj["display_name"]).strip_edges().is_empty():
		return _val_err("display_name", "must not be empty")

	# capabilities
	var caps := {}
	if obj.has("capabilities"):
		if typeof(obj["capabilities"]) != TYPE_ARRAY:
			return _val_err("capabilities", "must be an array")
		var arr: Array = obj["capabilities"]
		for i in range(arr.size()):
			if typeof(arr[i]) != TYPE_STRING:
				return _val_err("capabilities.%d" % i, "must be a string")
			var c: String = arr[i]
			if not ALLOWED_CAPABILITIES.has(c):
				return _val_err("capabilities.%d" % i, "unknown capability \"%s\"" % c)
			if caps.has(c):
				return _val_err("capabilities.%d" % i, "duplicate capability \"%s\"" % c)
			caps[c] = true
	if caps.has("participation") and (not caps.has("matches") or not caps.has("players")):
		return _val_err("capabilities", "participation requires matches and players")

	# feedback
	var has_feedback := obj.has("feedback")
	if has_feedback and not caps.has("feedback"):
		return _val_err("capabilities", "\"feedback\" capability required for feedback forms")
	if caps.has("feedback") and not has_feedback:
		return _val_err("feedback", "feedback capability requires feedback forms")
	if has_feedback:
		if typeof(obj["feedback"]) != TYPE_ARRAY:
			return _val_err("feedback", "must be an array")
		var forms: Array = obj["feedback"]
		if forms.is_empty():
			return _val_err("feedback", "must not be empty")
		if forms.size() > MAX_FEEDBACK_FORMS:
			return _val_err("feedback", "at most %d feedback forms allowed" % MAX_FEEDBACK_FORMS)
		var seen_forms := {}
		for i in range(forms.size()):
			var p := "feedback.%d" % i
			var fr := _validate_feedback_form(p, forms[i])
			var ferr: Dictionary = fr["error"]
			if not ferr.is_empty():
				return ferr
			var fid: String = fr["id"]
			var fver := int(fr["version"])
			var fk := fid + "@" + str(fver)
			if seen_forms.has(fk):
				return _val_err(p + ".id", "duplicate feedback form \"%s\" version %d" % [fid, fver])
			seen_forms[fk] = true

	# player_identity
	if obj.has("player_identity"):
		if typeof(obj["player_identity"]) != TYPE_STRING:
			return _val_err("player_identity", "must be a string")
		if obj["player_identity"] != "seat" and obj["player_identity"] != "persistent":
			return _val_err("player_identity", "must be \"seat\" or \"persistent\"")

	# labels
	if obj.has("labels"):
		if typeof(obj["labels"]) != TYPE_DICTIONARY:
			return _val_err("labels", "must be an object")
		for k in obj["labels"].keys():
			if str(k).is_empty():
				return _val_err("labels", "label key must not be empty")
			if typeof(obj["labels"][k]) != TYPE_STRING:
				return _val_err(_join("labels", str(k)), "must be a string")

	# activities
	if obj.has("activities"):
		if typeof(obj["activities"]) != TYPE_ARRAY:
			return _val_err("activities", "must be an array")
		var seen := {}
		var arr: Array = obj["activities"]
		for i in range(arr.size()):
			var p := "activities.%d" % i
			var err := _validate_activity(p, arr[i])
			if not err.is_empty():
				return err
			var aid: String = arr[i]["id"]
			if seen.has(aid):
				return _val_err(p + ".id", "duplicate activity id \"%s\"" % aid)
			seen[aid] = true

	# round_flags
	if obj.has("round_flags"):
		if typeof(obj["round_flags"]) != TYPE_ARRAY:
			return _val_err("round_flags", "must be an array")
		var seen := {}
		var arr: Array = obj["round_flags"]
		for i in range(arr.size()):
			var p := "round_flags.%d" % i
			if typeof(arr[i]) != TYPE_DICTIONARY:
				return _val_err(p, "must be an object")
			var robj: Dictionary = arr[i]
			var rc := _check_closed(p, robj, ["key", "label"])
			if not rc.is_empty():
				return rc
			if not _non_empty_string(robj.get("key", null)):
				return _val_err(p + ".key", "missing or empty")
			var key: String = robj["key"]
			if is_reserved_key(key):
				return _val_err(p + ".key", "reserved key \"%s\"" % key)
			if robj.has("label") and typeof(robj["label"]) != TYPE_STRING:
				return _val_err(p + ".label", "must be a string")
			if seen.has(key):
				return _val_err(p + ".key", "duplicate round flag \"%s\"" % key)
			seen[key] = true

	# metrics
	if obj.has("metrics"):
		if typeof(obj["metrics"]) != TYPE_ARRAY:
			return _val_err("metrics", "must be an array")
		var arr: Array = obj["metrics"]
		if arr.size() > MAX_METRICS:
			return _val_err("metrics", "at most %d metrics allowed" % MAX_METRICS)
		var seen := {}
		for i in range(arr.size()):
			var p := "metrics.%d" % i
			if typeof(arr[i]) != TYPE_DICTIONARY:
				return _val_err(p, "must be an object")
			var mobj: Dictionary = arr[i]
			var mc := _check_closed(p, mobj, ["key", "label", "unit"])
			if not mc.is_empty():
				return mc
			if not _non_empty_string(mobj.get("key", null)):
				return _val_err(p + ".key", "missing or empty")
			if not _non_empty_string(mobj.get("label", null)):
				return _val_err(p + ".label", "missing or empty")
			if mobj.has("unit") and typeof(mobj["unit"]) != TYPE_STRING:
				return _val_err(p + ".unit", "must be a string")
			var key: String = mobj["key"]
			if seen.has(key):
				return _val_err(p + ".key", "duplicate metric key \"%s\"" % key)
			seen[key] = true

	# events
	if obj.has("events"):
		if typeof(obj["events"]) != TYPE_ARRAY:
			return _val_err("events", "must be an array")
		var seen := {}
		var arr: Array = obj["events"]
		for i in range(arr.size()):
			var p := "events.%d" % i
			var err := _validate_event(p, arr[i])
			if not err.is_empty():
				return err
			var name: String = arr[i]["name"]
			if seen.has(name):
				return _val_err(p + ".name", "duplicate event name \"%s\"" % name)
			seen[name] = true

	# room_fields / player_fields
	if obj.has("room_fields"):
		var err := _validate_field_map("room_fields", obj["room_fields"], MAX_ROOM_FIELDS)
		if not err.is_empty():
			return err
	if obj.has("player_fields"):
		var err := _validate_field_map("player_fields", obj["player_fields"], MAX_PLAYER_FIELDS)
		if not err.is_empty():
			return err

	# commands
	if obj.has("commands"):
		if typeof(obj["commands"]) != TYPE_ARRAY:
			return _val_err("commands", "must be an array")
		var arr: Array = obj["commands"]
		if arr.size() > MAX_COMMANDS:
			return _val_err("commands", "at most %d commands allowed" % MAX_COMMANDS)
		var seen := {}
		for i in range(arr.size()):
			var p := "commands.%d" % i
			var err := _validate_command(p, arr[i])
			if not err.is_empty():
				return err
			var name: String = arr[i]["name"]
			if seen.has(name):
				return _val_err(p + ".name", "duplicate command name \"%s\"" % name)
			seen[name] = true

	# standard_commands
	if obj.has("standard_commands"):
		if typeof(obj["standard_commands"]) != TYPE_ARRAY:
			return _val_err("standard_commands", "must be an array")
		var seen := {}
		var arr: Array = obj["standard_commands"]
		for i in range(arr.size()):
			if typeof(arr[i]) != TYPE_STRING:
				return _val_err("standard_commands.%d" % i, "must be a string")
			if not ALLOWED_STANDARD_COMMANDS.has(arr[i]):
				return _val_err("standard_commands.%d" % i, "unknown standard command \"%s\"" % arr[i])
			if seen.has(arr[i]):
				return _val_err("standard_commands.%d" % i, "duplicate standard command \"%s\"" % arr[i])
			seen[arr[i]] = true

	# client
	if obj.has("client"):
		var err := _validate_client(obj["client"])
		if not err.is_empty():
			return err

	# reports
	if obj.has("reports") and typeof(obj["reports"]) != TYPE_ARRAY:
		return _val_err("reports", "must be an array")

	return {"ok": true, "path": "", "error": "", "manifest": null}

static func _validate_client(raw) -> Dictionary:
	if typeof(raw) != TYPE_DICTIONARY:
		return _val_err("client", "must be an object")
	var obj: Dictionary = raw
	var closed := _check_closed("client", obj, ["consent", "screens", "funnel", "events"])
	if not closed.is_empty():
		return closed
	if not obj.has("consent"):
		return _val_err("client.consent", "missing required field")
	if typeof(obj["consent"]) != TYPE_DICTIONARY:
		return _val_err("client.consent", "must be an object")
	var cobj: Dictionary = obj["consent"]
	var cc := _check_closed("client.consent", cobj, ["analytics", "diagnostics"])
	if not cc.is_empty():
		return cc
	var analytics = cobj.get("analytics", null)
	if typeof(analytics) != TYPE_STRING or (analytics != "opt_in" and analytics != "opt_out"):
		return _val_err("client.consent.analytics", "must be \"opt_in\" or \"opt_out\"")
	if cobj.has("diagnostics"):
		var diag = cobj["diagnostics"]
		if typeof(diag) != TYPE_STRING or (diag != "opt_in" and diag != "opt_out"):
			return _val_err("client.consent.diagnostics", "must be \"opt_in\" or \"opt_out\"")
	for key in ["screens", "funnel"]:
		if not obj.has(key):
			continue
		if typeof(obj[key]) != TYPE_ARRAY:
			return _val_err("client." + key, "must be an array")
		var seen := {}
		var arr: Array = obj[key]
		for i in range(arr.size()):
			var p := "client.%s.%d" % [key, i]
			if typeof(arr[i]) != TYPE_STRING:
				return _val_err(p, "must be a string")
			if String(arr[i]).strip_edges().is_empty():
				return _val_err(p, "must not be empty")
			if seen.has(arr[i]):
				return _val_err(p, "duplicate name")
			seen[arr[i]] = true
	if obj.has("events"):
		if typeof(obj["events"]) != TYPE_ARRAY:
			return _val_err("client.events", "must be an array")
		var seen := {}
		var arr: Array = obj["events"]
		for i in range(arr.size()):
			var p := "client.events.%d" % i
			var err := _validate_event(p, arr[i])
			if not err.is_empty():
				return err
			var name: String = arr[i]["name"]
			if seen.has(name):
				return _val_err(p + ".name", "duplicate event name")
			seen[name] = true
	return {}

static func apply_defaults(root: Dictionary) -> Dictionary:
	var m := root.duplicate(true)
	if not m.has("player_identity") or str(m["player_identity"]).is_empty():
		m["player_identity"] = "seat"
	if m.has("activities") and typeof(m["activities"]) == TYPE_ARRAY:
		for a in m["activities"]:
			if typeof(a) == TYPE_DICTIONARY and not a.has("score_direction"):
				a["score_direction"] = "higher"
	if m.has("events") and typeof(m["events"]) == TYPE_ARRAY:
		for e in m["events"]:
			if typeof(e) == TYPE_DICTIONARY and not e.has("version"):
				e["version"] = 1
	if m.has("commands") and typeof(m["commands"]) == TYPE_ARRAY:
		for c in m["commands"]:
			if typeof(c) == TYPE_DICTIONARY:
				if not c.has("danger"):
					c["danger"] = "low"
				if not c.has("timeout_ms") or int(c.get("timeout_ms", 0)) == 0:
					c["timeout_ms"] = 10000
	if m.has("client") and typeof(m["client"]) == TYPE_DICTIONARY:
		var client: Dictionary = m["client"]
		if client.has("consent") and typeof(client["consent"]) == TYPE_DICTIONARY:
			if not client["consent"].has("diagnostics"):
				client["consent"]["diagnostics"] = "opt_out"
		if client.has("events") and typeof(client["events"]) == TYPE_ARRAY:
			for e in client["events"]:
				if typeof(e) == TYPE_DICTIONARY and not e.has("version"):
					e["version"] = 1
	return m

# Parse and validate manifest JSON text. Returns {"ok", "manifest", "path", "error"}.
static func parse_text(text: String) -> Dictionary:
	if text.to_utf8_buffer().size() > MAX_SIZE:
		return _val_err("", "manifest exceeds %d bytes" % MAX_SIZE)
	var parser := JSON.new()
	if parser.parse(text) != OK:
		return _val_err("", "invalid JSON: " + parser.get_error_message())
	# Godot's JSON parser returns every number as a float. Normalise whole
	# floats to ints so integer manifest fields (manifest_version, max_len,
	# timeout_ms, ...) are sent as JSON integers, which the service requires.
	var data = normalize_numbers(parser.data)
	var v := validate_dict(data)
	if not v["ok"]:
		return v
	var m := apply_defaults(data)
	return {"ok": true, "manifest": m, "path": "", "error": ""}

static func parse_dict(data: Dictionary) -> Dictionary:
	data = normalize_numbers(data)
	var v := validate_dict(data)
	if not v["ok"]:
		return v
	return {"ok": true, "manifest": apply_defaults(data), "path": "", "error": ""}

static func find_feedback_form(manifest: Dictionary, form_id: String) -> Dictionary:
	var forms = manifest.get("feedback", [])
	if typeof(forms) != TYPE_ARRAY:
		return {}
	var best := {}
	var best_version := -1
	for f in forms:
		if typeof(f) != TYPE_DICTIONARY:
			continue
		if str(f.get("id", "")) != form_id:
			continue
		var ver := int(f.get("version", 0))
		if best.is_empty() or ver > best_version:
			best = f
			best_version = ver
	return best

static func _feedback_is_space(cp: int) -> bool:
	if cp == 0x20 or cp == 0x09 or cp == 0x0A or cp == 0x0B or cp == 0x0C or cp == 0x0D:
		return true
	if cp == 0x85 or cp == 0xA0 or cp == 0x1680:
		return true
	if cp >= 0x2000 and cp <= 0x200A:
		return true
	return cp == 0x2028 or cp == 0x2029 or cp == 0x202F or cp == 0x205F or cp == 0x3000

# Remove control characters except newline and tab, then trim Unicode space.
# Returns {"ok", "text"}; ok is false for invalid surrogate code points.
static func _clean_feedback_text(raw: String) -> Dictionary:
	var parts: Array[String] = []
	for i in range(raw.length()):
		var cp := raw.unicode_at(i)
		if cp >= 0xD800 and cp <= 0xDFFF:
			return {"ok": false, "text": ""}
		if ((cp >= 0 and cp <= 0x1F) or (cp >= 0x7F and cp <= 0x9F)) and cp != 0x0A and cp != 0x09:
			continue
		parts.append(String.chr(cp))
	var s := "".join(parts)
	var start := 0
	var end := s.length()
	while start < end and _feedback_is_space(s.unicode_at(start)):
		start += 1
	while end > start and _feedback_is_space(s.unicode_at(end - 1)):
		end -= 1
	return {"ok": true, "text": s.substr(start, end - start)}

# Validate answers against a feedback form. Returns {"ok", "answers", "error"}.
static func validate_feedback_answers(form: Dictionary, answers: Dictionary) -> Dictionary:
	if typeof(form) != TYPE_DICTIONARY or typeof(answers) != TYPE_DICTIONARY:
		return {"ok": false, "answers": {}, "error": "bad_type"}
	var questions = form.get("questions", [])
	if typeof(questions) != TYPE_ARRAY:
		return {"ok": false, "answers": {}, "error": "bad_type"}
	var declared := {}
	for q in questions:
		if typeof(q) == TYPE_DICTIONARY:
			declared[str(q.get("key", ""))] = q
	var unknown: Array[String] = []
	for k in answers.keys():
		var ks := str(k)
		if not declared.has(ks):
			unknown.append(ks)
	if not unknown.is_empty():
		unknown.sort()
		return {"ok": false, "answers": {}, "error": "undeclared_question"}
	var out := {}
	for q in questions:
		if typeof(q) != TYPE_DICTIONARY:
			continue
		var key := str(q.get("key", ""))
		if not answers.has(key):
			continue
		var value = answers[key]
		if typeof(value) == TYPE_NIL:
			continue
		var typ := str(q.get("type", ""))
		match typ:
			"bool":
				if typeof(value) != TYPE_BOOL:
					return {"ok": false, "answers": {}, "error": "bad_type"}
				out[key] = value
			"int":
				var num := 0.0
				if typeof(value) == TYPE_INT:
					num = float(value)
				elif typeof(value) == TYPE_FLOAT:
					if not is_finite(float(value)) or float(value) != floor(float(value)):
						return {"ok": false, "answers": {}, "error": "bad_type"}
					num = float(value)
				else:
					return {"ok": false, "answers": {}, "error": "bad_type"}
				var min_v := float(int(q.get("min", 0)))
				var max_v := float(int(q.get("max", 0)))
				if num < min_v or num > max_v:
					return {"ok": false, "answers": {}, "error": "out_of_range"}
				out[key] = int(value)
			"float":
				if typeof(value) != TYPE_INT and typeof(value) != TYPE_FLOAT:
					return {"ok": false, "answers": {}, "error": "bad_type"}
				var fnum := float(value)
				if not is_finite(fnum):
					return {"ok": false, "answers": {}, "error": "out_of_range"}
				var fmin := float(int(q.get("min", 0)))
				var fmax := float(int(q.get("max", 0)))
				if fnum < fmin or fnum > fmax:
					return {"ok": false, "answers": {}, "error": "out_of_range"}
				out[key] = fnum
			"enum":
				if typeof(value) != TYPE_STRING:
					return {"ok": false, "answers": {}, "error": "bad_type"}
				var values = q.get("values", [])
				if typeof(values) != TYPE_ARRAY or not values.has(value):
					return {"ok": false, "answers": {}, "error": "bad_type"}
				out[key] = value
			"string":
				if typeof(value) != TYPE_STRING:
					return {"ok": false, "answers": {}, "error": "bad_type"}
				var cleaned := _clean_feedback_text(value)
				if not cleaned["ok"]:
					return {"ok": false, "answers": {}, "error": "bad_type"}
				var text: String = cleaned["text"]
				if text.is_empty():
					continue
				if text.length() > int(q.get("max_len", 0)):
					return {"ok": false, "answers": {}, "error": "string_too_long"}
				out[key] = text
			_:
				return {"ok": false, "answers": {}, "error": "bad_type"}
	if out.is_empty():
		return {"ok": false, "answers": {}, "error": "no_answers"}
	return {"ok": true, "answers": out, "error": ""}

# Recursively turn whole-number floats into ints (JSON has one number type;
# Godot parses all numbers as float). Keeps non-integral floats as floats.
static func normalize_numbers(value):
	match typeof(value):
		TYPE_FLOAT:
			var f := float(value)
			if is_finite(f) and f == floor(f) and abs(f) <= 9007199254740992.0:
				return int(f)
			return value
		TYPE_DICTIONARY:
			var out := {}
			for k in value.keys():
				out[k] = normalize_numbers(value[k])
			return out
		TYPE_ARRAY:
			var arr := []
			for item in value:
				arr.append(normalize_numbers(item))
			return arr
		_:
			return value

static func load_file(path: String) -> Dictionary:
	if path.is_empty():
		return _val_err("", "no manifest path")
	if not FileAccess.file_exists(path):
		return _val_err("", "manifest not found: " + path)
	var f := FileAccess.open(path, FileAccess.READ)
	if f == null:
		return _val_err("", "cannot open manifest: " + path)
	return parse_text(f.get_as_text())

# Minimal core-only manifest used when the game has none.
static func core_manifest(game_id: String, display_name: String = "") -> Dictionary:
	return {
		"manifest_version": 1,
		"game_id": game_id,
		"display_name": display_name if not display_name.is_empty() else game_id,
		"capabilities": [],
		"player_identity": "seat",
		"labels": {},
		"activities": [],
		"round_flags": [],
		"metrics": [],
		"events": [],
		"room_fields": {},
		"player_fields": {},
		"commands": [],
		"standard_commands": [],
		"reports": [],
	}

# Canonical JSON (sorted keys, no insignificant whitespace) and sha256 hash.
static func canonical_json(value) -> String:
	return _canonical(value)

static func _canonical(value) -> String:
	match typeof(value):
		TYPE_DICTIONARY:
			var keys: Array = value.keys()
			keys.sort_custom(func(a, b): return str(a) < str(b))
			var parts: Array[String] = []
			for k in keys:
				parts.append(JSON.stringify(str(k)) + ":" + _canonical(value[k]))
			return "{" + ",".join(parts) + "}"
		TYPE_ARRAY:
			var parts: Array[String] = []
			for item in value:
				parts.append(_canonical(item))
			return "[" + ",".join(parts) + "]"
		TYPE_FLOAT:
			# Godot's JSON parser yields floats for all numbers; emit whole
			# values without a fractional part to match Go's canonical JSON.
			if is_finite(value) and value == floor(value) and absf(value) < 9007199254740992.0:
				return str(int(value))
			return JSON.stringify(value)
		_:
			return JSON.stringify(value)

static func manifest_hash(manifest: Dictionary) -> String:
	var ctx := HashingContext.new()
	ctx.start(HashingContext.HASH_SHA256)
	ctx.update(canonical_json(manifest).to_utf8_buffer())
	return "sha256:" + ctx.finish().hex_encode()

# Capability negotiation: intersection with the lower version. Unknown server
# capabilities are ignored. Accepts a Dictionary {name: version} or Array of names.
static func negotiate(server_caps, supported: Dictionary = WIRE_SUPPORTED) -> Dictionary:
	var out := {}
	if typeof(server_caps) == TYPE_DICTIONARY:
		for name in server_caps.keys():
			var n := str(name)
			if not supported.has(n):
				continue
			var sv = server_caps[name]
			var sver := 1
			if typeof(sv) == TYPE_INT or typeof(sv) == TYPE_FLOAT:
				sver = int(sv)
			elif typeof(sv) == TYPE_DICTIONARY:
				sver = int(sv.get("version", 1))
			var mine := int(supported[n])
			if sver >= 1 and mine >= 1:
				out[n] = mini(sver, mine)
	elif typeof(server_caps) == TYPE_ARRAY:
		for item in server_caps:
			var n := str(item)
			if supported.has(n):
				out[n] = int(supported[n])
	return out

# Validate one value against a field declaration. Returns true if valid.
static func validate_field_value(decl: Dictionary, value) -> bool:
	if typeof(decl) != TYPE_DICTIONARY:
		return false
	var typ: String = str(decl.get("type", ""))
	match typ:
		"bool":
			return typeof(value) == TYPE_BOOL
		"int":
			return _is_int(value)
		"float", "number":
			return _is_number(value)
		"flag":
			return typeof(value) == TYPE_BOOL or _is_number(value)
		"string":
			if typeof(value) != TYPE_STRING:
				return false
			var max_len := int(decl.get("max_len", 0))
			return max_len <= 0 or String(value).length() <= max_len
		"enum":
			var vals = decl.get("values", [])
			return typeof(vals) == TYPE_ARRAY and vals.has(value)
	return false

# Validate a flat dictionary of declared fields. Returns {"ok","error"}.
static func validate_fields(fields_decl, values, path: String = "") -> Dictionary:
	if typeof(values) != TYPE_DICTIONARY:
		return {"ok": false, "error": "must be an object"}
	if typeof(fields_decl) != TYPE_DICTIONARY:
		return {"ok": false, "error": "no field declarations"}
	for k in values.keys():
		var ks := str(k)
		if is_reserved_key(ks):
			return {"ok": false, "error": "reserved key \"%s\"" % ks}
		if not fields_decl.has(ks):
			return {"ok": false, "error": "undeclared field \"%s\"" % ks}
		if not validate_field_value(fields_decl[ks], values[k]):
			return {"ok": false, "error": "invalid value for field \"%s\"" % ks}
	return {"ok": true, "error": ""}
