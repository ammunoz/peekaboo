extends RefCounted

# Rooms module helpers (capability "rooms"). Use via preload.
const Wire = preload("res://addons/peekaboo/core/wire.gd")
const Schema = preload("res://addons/peekaboo/core/schema.gd")

const MAX_PLAYERS_PER_ROOM := 256

static func generate_room_id() -> String:
	return Wire.random_id("r_", 8)

static func _deny(core, cap: String, reason: String) -> bool:
	if core.has_method("mark_noop"):
		core.mark_noop(cap + "." + reason)
	return false

static func set_room(core, room_id: String, state: Dictionary) -> bool:
	if not core.has_capability("rooms"):
		core.mark_noop("rooms")
		return false
	if not Wire.is_opaque_id(room_id):
		return _deny(core, "rooms", "invalid_room_id")
	if typeof(state) != TYPE_DICTIONARY:
		return _deny(core, "rooms", "invalid_state")
	var found := Schema.find_reserved_key(state)
	if not found.is_empty():
		return _deny(core, "rooms", "reserved_key")
	var manifest: Dictionary = core.get_manifest()
	var room_fields: Dictionary = manifest.get("room_fields", {}) if typeof(manifest.get("room_fields", {})) == TYPE_DICTIONARY else {}
	var player_fields: Dictionary = manifest.get("player_fields", {}) if typeof(manifest.get("player_fields", {})) == TYPE_DICTIONARY else {}
	var cleaned: Dictionary = {}
	for k in state.keys():
		var ks := str(k)
		if ks == "players":
			if typeof(state[k]) != TYPE_ARRAY:
				return _deny(core, "rooms", "invalid_players")
			var players_in: Array = state[k]
			if players_in.size() > MAX_PLAYERS_PER_ROOM:
				return _deny(core, "rooms", "too_many_players")
			var players_out: Array = []
			for p in players_in:
				if typeof(p) != TYPE_DICTIONARY:
					return _deny(core, "rooms", "invalid_player")
				var pref = p.get("ref", null)
				if not Wire.is_opaque_id(pref):
					return _deny(core, "rooms", "invalid_player_ref")
				var rest: Dictionary = {}
				for pk in p.keys():
					if str(pk) == "ref":
						continue
					rest[pk] = p[pk]
				var pv := Schema.validate_fields(player_fields, rest)
				if not pv["ok"]:
					return _deny(core, "rooms", "invalid_player_field")
				var pclean: Dictionary = {"ref": String(pref)}
				for pk in rest.keys():
					pclean[pk] = rest[pk]
				players_out.append(pclean)
			cleaned["players"] = players_out
		elif room_fields.has(ks):
			if not Schema.validate_field_value(room_fields[ks], state[k]):
				return _deny(core, "rooms", "invalid_room_field")
			cleaned[ks] = state[k]
		else:
			return _deny(core, "rooms", "undeclared_room_field")
	core.queue_room(room_id, cleaned)
	return true

static func clear_room(core, room_id: String) -> bool:
	if not core.has_capability("rooms"):
		core.mark_noop("rooms")
		return false
	if not Wire.is_opaque_id(room_id):
		return _deny(core, "rooms", "invalid_room_id")
	core.queue_room(room_id, null)
	return true
