extends RefCounted

# Wire helpers: envelope, identifiers, time, JSON encode/decode.
# Use via preload: const Wire = preload("res://addons/peekaboo/core/wire.gd")

const PROTOCOL_VERSION := 1
const ADDON_VERSION := "0.3.1"

static var _crypto: Crypto = null

static func _get_crypto() -> Crypto:
	if _crypto == null:
		_crypto = Crypto.new()
	return _crypto

static func random_bytes(n: int) -> PackedByteArray:
	return _get_crypto().generate_random_bytes(n)

static func random_hex(n: int) -> String:
	return random_bytes(n).hex_encode()

static func random_id(prefix: String, nbytes: int = 8) -> String:
	return prefix + random_hex(nbytes)

static func instance_id() -> String:
	return random_id("i_", 8)

static func batch_id() -> String:
	return random_id("b_", 8)

static func now_ms() -> int:
	return int(Time.get_unix_time_from_system() * 1000.0)

static func mono_ms() -> int:
	return Time.get_ticks_msec()

static func new_message_id() -> String:
	return random_id("m_", 8)

# Build the standard envelope for every message.
static func envelope(type: String, game_id: String, server_id: String, body: Dictionary, id: String = "", ts: int = 0) -> Dictionary:
	return {
		"v": PROTOCOL_VERSION,
		"type": type,
		"game_id": game_id,
		"server_id": server_id,
		"id": id if not id.is_empty() else new_message_id(),
		"ts": ts if ts > 0 else now_ms(),
		"body": body,
	}

# Validate an incoming envelope. Returns {"ok": bool, "error": String}.
static func check_envelope(env, expected_game_id: String, expected_server_id: String) -> Dictionary:
	if typeof(env) != TYPE_DICTIONARY:
		return {"ok": false, "error": "envelope is not an object"}
	if int(env.get("v", 0)) != PROTOCOL_VERSION:
		return {"ok": false, "error": "unsupported protocol version"}
	if typeof(env.get("type", null)) != TYPE_STRING:
		return {"ok": false, "error": "missing type"}
	if expected_game_id != "" and str(env.get("game_id", "")) != expected_game_id:
		return {"ok": false, "error": "wrong game_id"}
	if expected_server_id != "" and str(env.get("server_id", "")) != expected_server_id:
		return {"ok": false, "error": "wrong server_id"}
	if typeof(env.get("body", null)) != TYPE_DICTIONARY:
		return {"ok": false, "error": "body is not an object"}
	return {"ok": true, "error": ""}

static func encode(value) -> String:
	return JSON.stringify(value)

static func decode(text: String) -> Dictionary:
	var parser := JSON.new()
	var err := parser.parse(text)
	if err != OK:
		return {"ok": false, "value": null, "error": "invalid JSON: " + parser.get_error_message()}
	return {"ok": true, "value": parser.data, "error": ""}

static func is_opaque_id(value) -> bool:
	if typeof(value) != TYPE_STRING:
		return false
	var s: String = value
	if s.is_empty() or s.length() > 64:
		return false
	for i in range(s.length()):
		var c := s.unicode_at(i)
		var ok := (c >= 48 and c <= 57) or (c >= 65 and c <= 90) or (c >= 97 and c <= 122) or c == 95 or c == 45
		if not ok:
			return false
	return true

static func is_finite_number(v) -> bool:
	if typeof(v) == TYPE_INT:
		return true
	if typeof(v) == TYPE_FLOAT:
		return is_finite(v)
	return false
