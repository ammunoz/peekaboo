extends RefCounted

# Players module helpers (capability "players").
const Wire = preload("res://addons/peekaboo/core/wire.gd")
const Schema = preload("res://addons/peekaboo/core/schema.gd")
const Events = preload("res://addons/peekaboo/modules/events.gd")

const DEPARTURE_REASONS := ["left", "dropped_returned", "dropped_lost", "removed", "server_ended"]

static func _deny(core, cap: String, reason: String) -> bool:
	if core.has_method("mark_noop"):
		core.mark_noop(cap + "." + reason)
	return false

static func player_joined(core, context: Dictionary, player_ref: String) -> bool:
	if not core.has_capability("players"):
		core.mark_noop("players")
		return false
	if not Wire.is_opaque_id(player_ref):
		return _deny(core, "players", "invalid_player_ref")
	if typeof(context) != TYPE_DICTIONARY:
		return _deny(core, "players", "invalid_context")
	var entry := Events.make_entry(core, "player.joined", context, {}, player_ref)
	if not entry["ok"]:
		return _deny(core, "players", "invalid_context")
	var body: Dictionary = entry["entry"]
	body["props"] = {}
	core.queue_event(body)
	return true

static func player_departed(core, context: Dictionary, player_ref: String, reason: String, info: Dictionary = {}) -> bool:
	if not core.has_capability("players"):
		core.mark_noop("players")
		return false
	if not Wire.is_opaque_id(player_ref):
		return _deny(core, "players", "invalid_player_ref")
	if not DEPARTURE_REASONS.has(reason):
		return _deny(core, "players", "invalid_reason")
	if typeof(context) != TYPE_DICTIONARY or typeof(info) != TYPE_DICTIONARY:
		return _deny(core, "players", "invalid_context")
	for k in info.keys():
		if not ["standing", "away_ms", "command_id"].has(str(k)):
			return _deny(core, "players", "unknown_info_key")
	var props: Dictionary = {"reason": reason}
	if info.has("standing"):
		if typeof(info["standing"]) != TYPE_DICTIONARY:
			return _deny(core, "players", "invalid_standing")
		var s: Dictionary = info["standing"]
		var st: Dictionary = {}
		for k in s.keys():
			if not ["round", "score", "placement", "connected"].has(str(k)):
				return _deny(core, "players", "invalid_standing")
			var v = s[k]
			match str(k):
				"round":
					if typeof(v) != TYPE_INT or int(v) < 0:
						return _deny(core, "players", "invalid_standing")
				"score":
					if not Wire.is_finite_number(v):
						return _deny(core, "players", "invalid_standing")
				"placement":
					if typeof(v) != TYPE_INT or int(v) < 1:
						return _deny(core, "players", "invalid_standing")
				"connected":
					if typeof(v) != TYPE_BOOL:
						return _deny(core, "players", "invalid_standing")
			st[str(k)] = v
		props["standing"] = st
	if info.has("away_ms"):
		var away = info["away_ms"]
		if typeof(away) != TYPE_INT or int(away) < 0:
			return _deny(core, "players", "invalid_away_ms")
		props["away_ms"] = away
	if info.has("command_id"):
		if not Wire.is_opaque_id(info["command_id"]):
			return _deny(core, "players", "invalid_command_id")
		props["command_id"] = String(info["command_id"])
	var entry := Events.make_entry(core, "player.departed", context, {}, player_ref)
	if not entry["ok"]:
		return _deny(core, "players", "invalid_context")
	var body: Dictionary = entry["entry"]
	body["props"] = props
	core.queue_event(body)
	return true
