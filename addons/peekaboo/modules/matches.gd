extends RefCounted

# Matches and rounds module helpers (capability "matches").
const Wire = preload("res://addons/peekaboo/core/wire.gd")
const Schema = preload("res://addons/peekaboo/core/schema.gd")
const Events = preload("res://addons/peekaboo/modules/events.gd")

const END_REASONS := ["completed", "abandoned", "server_ended"]
const ROUND_END_REASONS := ["completed", "early", "forfeit", "server_ended"]

static func _deny(core, cap: String, reason: String) -> bool:
	if core.has_method("mark_noop"):
		core.mark_noop(cap + "." + reason)
	return false

static func _declared_activity(manifest: Dictionary, activity) -> bool:
	if typeof(activity) != TYPE_STRING or String(activity).is_empty():
		return false
	var acts = manifest.get("activities", [])
	if typeof(acts) != TYPE_ARRAY or acts.is_empty():
		return true
	for a in acts:
		if typeof(a) == TYPE_DICTIONARY and str(a.get("id", "")) == String(activity):
			return true
	return false

static func start_match(core, context: Dictionary = {}, info: Dictionary = {}) -> String:
	var match_id := ""
	if typeof(info) == TYPE_DICTIONARY and info.has("match_id") and Wire.is_opaque_id(info["match_id"]):
		match_id = String(info["match_id"])
	else:
		match_id = Wire.random_id("m_", 8)
	if not core.has_capability("matches"):
		core.mark_noop("matches")
		return match_id
	if typeof(context) != TYPE_DICTIONARY or typeof(info) != TYPE_DICTIONARY:
		_deny(core, "matches", "invalid_args")
		return match_id
	var props: Dictionary = {}
	if info.has("planned_rounds"):
		var pr = info["planned_rounds"]
		if typeof(pr) != TYPE_INT or int(pr) < 0:
			_deny(core, "matches", "invalid_planned_rounds")
			return match_id
		props["planned_rounds"] = pr
	var ctx: Dictionary = context.duplicate(true)
	ctx["match_id"] = match_id
	var entry := Events.make_entry(core, "match.started", ctx, {}, "")
	if not entry["ok"]:
		_deny(core, "matches", "invalid_context")
		return match_id
	var body: Dictionary = entry["entry"]
	body["props"] = props
	core.queue_event(body)
	return match_id

static func end_match(core, match_id: String, reason: String = "completed", info: Dictionary = {}) -> bool:
	if not core.has_capability("matches"):
		core.mark_noop("matches")
		return false
	if not Wire.is_opaque_id(match_id) or not END_REASONS.has(reason):
		return _deny(core, "matches", "invalid_args")
	if typeof(info) != TYPE_DICTIONARY:
		return _deny(core, "matches", "invalid_info")
	var props: Dictionary = {"reason": reason}
	if info.has("rounds_played"):
		var rp = info["rounds_played"]
		if typeof(rp) != TYPE_INT or int(rp) < 0:
			return _deny(core, "matches", "invalid_info")
		props["rounds_played"] = rp
	if info.has("duration_ms"):
		var d = info["duration_ms"]
		if typeof(d) != TYPE_INT or int(d) < 0:
			return _deny(core, "matches", "invalid_info")
		props["duration_ms"] = d
	var entry := Events.make_entry(core, "match.ended", {"match_id": match_id}, {}, "")
	if not entry["ok"]:
		return _deny(core, "matches", "invalid_context")
	var body: Dictionary = entry["entry"]
	body["props"] = props
	core.queue_event(body)
	return true

static func start_round(core, context: Dictionary, info: Dictionary) -> bool:
	if not core.has_capability("matches"):
		core.mark_noop("matches")
		return false
	if typeof(context) != TYPE_DICTIONARY or typeof(info) != TYPE_DICTIONARY:
		return _deny(core, "matches", "invalid_args")
	var match_id = context.get("match_id", info.get("match_id", null))
	var round_num = context.get("round", info.get("round", null))
	if not Wire.is_opaque_id(match_id):
		return _deny(core, "matches", "invalid_match_id")
	if typeof(round_num) != TYPE_INT or int(round_num) < 0:
		return _deny(core, "matches", "invalid_round")
	var activity = info.get("activity", null)
	var manifest: Dictionary = core.get_manifest()
	if not _declared_activity(manifest, activity):
		return _deny(core, "matches", "undeclared_activity")
	var props: Dictionary = {"activity": String(activity)}
	if info.has("planned_duration_ms"):
		var pd = info["planned_duration_ms"]
		if typeof(pd) != TYPE_INT or int(pd) < 0:
			return _deny(core, "matches", "invalid_info")
		props["planned_duration_ms"] = pd
	var ctx: Dictionary = context.duplicate(true)
	ctx["match_id"] = String(match_id)
	ctx["round"] = int(round_num)
	var entry := Events.make_entry(core, "round.started", ctx, {}, "")
	if not entry["ok"]:
		return _deny(core, "matches", "invalid_context")
	var body: Dictionary = entry["entry"]
	body["props"] = props
	core.queue_event(body)
	return true

static func finish_round(core, context: Dictionary, info: Dictionary) -> bool:
	if not core.has_capability("matches"):
		core.mark_noop("matches")
		return false
	if typeof(context) != TYPE_DICTIONARY or typeof(info) != TYPE_DICTIONARY:
		return _deny(core, "matches", "invalid_args")
	var match_id = context.get("match_id", info.get("match_id", null))
	var round_num = context.get("round", info.get("round", null))
	if not Wire.is_opaque_id(match_id):
		return _deny(core, "matches", "invalid_match_id")
	if typeof(round_num) != TYPE_INT or int(round_num) < 0:
		return _deny(core, "matches", "invalid_round")
	var manifest: Dictionary = core.get_manifest()
	var activity = info.get("activity", null)
	if not _declared_activity(manifest, activity):
		return _deny(core, "matches", "undeclared_activity")
	var duration_ms = info.get("duration_ms", null)
	if typeof(duration_ms) != TYPE_INT or int(duration_ms) < 0:
		return _deny(core, "matches", "invalid_info")
	var end_reason = info.get("end_reason", null)
	if typeof(end_reason) != TYPE_STRING or not ROUND_END_REASONS.has(end_reason):
		return _deny(core, "matches", "invalid_info")
	var props: Dictionary = {
		"activity": String(activity),
		"duration_ms": int(duration_ms),
		"end_reason": String(end_reason),
	}
	if info.has("flags"):
		if typeof(info["flags"]) != TYPE_ARRAY:
			return _deny(core, "matches", "invalid_flags")
		var declared := {}
		for f in manifest.get("round_flags", []):
			if typeof(f) == TYPE_DICTIONARY:
				declared[str(f.get("key", ""))] = true
		var flags_out: Array = []
		for flag in info["flags"]:
			if typeof(flag) != TYPE_STRING:
				return _deny(core, "matches", "invalid_flags")
			if not declared.is_empty() and not declared.has(flag):
				return _deny(core, "matches", "undeclared_flag")
			flags_out.append(flag)
		props["flags"] = flags_out
	var ctx: Dictionary = context.duplicate(true)
	ctx["match_id"] = String(match_id)
	ctx["round"] = int(round_num)
	var entry := Events.make_entry(core, "round.finished", ctx, {}, "")
	if not entry["ok"]:
		return _deny(core, "matches", "invalid_context")
	var body: Dictionary = entry["entry"]
	body["props"] = props
	core.queue_event(body)
	return true
