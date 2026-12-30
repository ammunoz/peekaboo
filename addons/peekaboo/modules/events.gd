extends RefCounted

# Events and gauges helpers (capabilities "events" and "gauges").
# Also provides the shared core-event entry builder used by the other modules.
const Wire = preload("res://addons/peekaboo/core/wire.gd")
const Schema = preload("res://addons/peekaboo/core/schema.gd")

const CORE_EVENT_NAMES := [
	"player.joined", "player.departed", "match.started", "match.ended",
	"round.started", "round.finished", "scores.recorded", "player.round",
]
const FEEDBACK_EVENT_NAMES := ["feedback.submitted", "feedback.shown"]

static func _deny(core, cap: String, reason: String) -> bool:
	if core.has_method("mark_noop"):
		core.mark_noop(cap + "." + reason)
	return false

# Build a core-event entry: {"name","at_ms", optional context fields, "props"}.
# Returns {"ok": bool, "entry": Dictionary, "error": String}.
static func make_entry(core, name: String, context: Dictionary, props: Dictionary, player_ref: String = "") -> Dictionary:
	if not CORE_EVENT_NAMES.has(name) and not FEEDBACK_EVENT_NAMES.has(name) and not name.begins_with("game."):
		return {"ok": false, "entry": {}, "error": "unknown event name"}
	if typeof(context) != TYPE_DICTIONARY:
		return {"ok": false, "entry": {}, "error": "invalid context"}
	var entry: Dictionary = {"name": name, "at_ms": int(core.now_ms())}
	if context.has("room_id") and context["room_id"] != null:
		if not Wire.is_opaque_id(context["room_id"]):
			return {"ok": false, "entry": {}, "error": "invalid room_id"}
		entry["room_id"] = String(context["room_id"])
	if context.has("match_id") and context["match_id"] != null:
		if not Wire.is_opaque_id(context["match_id"]):
			return {"ok": false, "entry": {}, "error": "invalid match_id"}
		entry["match_id"] = String(context["match_id"])
	if context.has("round") and context["round"] != null:
		if typeof(context["round"]) != TYPE_INT or int(context["round"]) < 0:
			return {"ok": false, "entry": {}, "error": "invalid round"}
		entry["round"] = int(context["round"])
	var pref := player_ref
	if pref.is_empty() and context.has("player_ref") and context["player_ref"] != null:
		pref = str(context["player_ref"])
	if not pref.is_empty():
		if not Wire.is_opaque_id(pref):
			return {"ok": false, "entry": {}, "error": "invalid player_ref"}
		entry["player_ref"] = pref
	entry["props"] = props.duplicate(true) if typeof(props) == TYPE_DICTIONARY else {}
	return {"ok": true, "entry": entry, "error": ""}

static func gauge(core, name: String, value: float) -> bool:
	if not core.has_capability("gauges"):
		core.mark_noop("gauges")
		return false
	if typeof(name) != TYPE_STRING or name.is_empty() or name.length() > 64:
		return _deny(core, "gauges", "invalid_name")
	if not Wire.is_finite_number(value):
		return _deny(core, "gauges", "invalid_value")
	core.queue_gauge(name, float(value))
	return true

static func event(core, name: String, props: Dictionary = {}, context: Dictionary = {}) -> bool:
	if typeof(name) != TYPE_STRING or name.is_empty():
		core.mark_noop("events")
		return false
	if not name.begins_with("game."):
		# Only declared custom game.* events go through event(); core events use helpers.
		core.mark_noop("events")
		return false
	if not core.has_capability("events"):
		core.mark_noop("events")
		return false
	if typeof(props) != TYPE_DICTIONARY or typeof(context) != TYPE_DICTIONARY:
		return _deny(core, "events", "invalid_args")
	if not Schema.find_reserved_key(props).is_empty():
		return _deny(core, "events", "reserved_key")
	var manifest: Dictionary = core.get_manifest()
	var decl: Dictionary = {}
	for e in manifest.get("events", []):
		if typeof(e) == TYPE_DICTIONARY and str(e.get("name", "")) == name:
			decl = e
			break
	if decl.is_empty():
		return _deny(core, "events", "undeclared_event")
	var prop_decl: Dictionary = decl.get("props", {}) if typeof(decl.get("props", {})) == TYPE_DICTIONARY else {}
	for k in props.keys():
		if not prop_decl.has(str(k)):
			return _deny(core, "events", "undeclared_prop")
		if not Schema.validate_field_value(prop_decl[str(k)], props[k]):
			return _deny(core, "events", "invalid_prop")
	var entry := make_entry(core, name, context, {})
	if not entry["ok"]:
		return _deny(core, "events", "invalid_context")
	var body: Dictionary = entry["entry"]
	body["name"] = name
	body["props"] = props.duplicate(true)
	core.queue_event(body)
	return true
