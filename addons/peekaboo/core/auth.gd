extends RefCounted

# Mutual HMAC-SHA256 auth helpers for the peekaboo.v1 protocol.
# All proofs and nonces are raw base64url without padding.
# Use via preload: const Auth = preload("res://addons/peekaboo/core/auth.gd")

const PROTOCOL_VERSION := "peekaboo-auth-v1"

static func b64url_encode(bytes: PackedByteArray) -> String:
	var s := Marshalls.raw_to_base64(bytes)
	s = s.replace("+", "-").replace("/", "_")
	while s.ends_with("="):
		s = s.substr(0, s.length() - 1)
	return s

static func b64url_decode(text: String) -> PackedByteArray:
	var s := text.replace("-", "+").replace("_", "/")
	while s.length() % 4 != 0:
		s += "="
	return Marshalls.base64_to_raw(s)

static func random_bytes(n: int) -> PackedByteArray:
	var crypto := Crypto.new()
	return crypto.generate_random_bytes(n)

static func random_nonce() -> String:
	return b64url_encode(random_bytes(32))

static func transcript(game_id: String, server_id: String, key_id: String, client_nonce: String, server_nonce: String) -> String:
	return PROTOCOL_VERSION + "\n" + game_id + "\n" + server_id + "\n" + key_id + "\n" + client_nonce + "\n" + server_nonce

static func hmac_sha256(secret: PackedByteArray, data: String) -> PackedByteArray:
	var ctx := HMACContext.new()
	if ctx.start(HashingContext.HASH_SHA256, secret) != OK:
		return PackedByteArray()
	ctx.update(data.to_utf8_buffer())
	return ctx.finish()

static func proof(secret: PackedByteArray, side: String, transcript_text: String) -> String:
	return b64url_encode(hmac_sha256(secret, side + "\n" + transcript_text))

static func client_proof(secret: PackedByteArray, transcript_text: String) -> String:
	return proof(secret, "C", transcript_text)

static func service_proof(secret: PackedByteArray, transcript_text: String) -> String:
	return proof(secret, "S", transcript_text)

# Constant-time comparison of two byte arrays (lengths are allowed to leak).
static func constant_time_eq(a: PackedByteArray, b: PackedByteArray) -> bool:
	var diff: int = a.size() ^ b.size()
	var n: int = maxi(a.size(), b.size())
	for i in range(n):
		var x: int = a[i] if i < a.size() else 0
		var y: int = b[i] if i < b.size() else 0
		diff |= x ^ y
	return diff == 0

static func constant_time_eq_string(a: String, b: String) -> bool:
	return constant_time_eq(a.to_utf8_buffer(), b.to_utf8_buffer())

# Parse key file JSON: {"key_id":"k1","secret":"<base64url 32 bytes>"}.
# Returns {"ok": bool, "key_id": String, "secret": PackedByteArray, "error": String}.
static func parse_key_json(text: String) -> Dictionary:
	var parsed = JSON.parse_string(text)
	if typeof(parsed) != TYPE_DICTIONARY:
		return {"ok": false, "key_id": "", "secret": PackedByteArray(), "error": "auth key: invalid JSON"}
	var key_id = parsed.get("key_id", null)
	if typeof(key_id) != TYPE_STRING or String(key_id).is_empty():
		return {"ok": false, "key_id": "", "secret": PackedByteArray(), "error": "auth key: key_id is required"}
	var secret_text = parsed.get("secret", null)
	if typeof(secret_text) != TYPE_STRING:
		return {"ok": false, "key_id": "", "secret": PackedByteArray(), "error": "auth key: secret is required"}
	var secret := b64url_decode(String(secret_text))
	if secret.size() != 32:
		return {"ok": false, "key_id": "", "secret": PackedByteArray(), "error": "auth key: secret must decode to 32 bytes, got %d" % secret.size()}
	return {"ok": true, "key_id": String(key_id), "secret": secret, "error": ""}

static func load_key_file(path: String) -> Dictionary:
	if path.is_empty():
		return {"ok": false, "key_id": "", "secret": PackedByteArray(), "error": "auth key: no path"}
	if not FileAccess.file_exists(path):
		return {"ok": false, "key_id": "", "secret": PackedByteArray(), "error": "auth key: file not found: " + path}
	var f := FileAccess.open(path, FileAccess.READ)
	if f == null:
		return {"ok": false, "key_id": "", "secret": PackedByteArray(), "error": "auth key: cannot open: " + path}
	return parse_key_json(f.get_as_text())
