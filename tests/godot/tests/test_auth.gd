extends RefCounted

const Auth = preload("res://addons/peekaboo/core/auth.gd")

func _golden() -> Dictionary:
	var path := ProjectSettings.globalize_path("res://").path_join("../../contracts/golden/auth.json").simplify_path()
	var f := FileAccess.open(path, FileAccess.READ)
	if f == null:
		return {}
	var parsed = JSON.parse_string(f.get_as_text())
	return parsed if typeof(parsed) == TYPE_DICTIONARY else {}

func test_auth_vector_matches_golden() -> Array:
	var g := _golden()
	if g.is_empty():
		return [false, "cannot read contracts/golden/auth.json"]
	var t := Auth.transcript(g["game_id"], g["server_id"], g["key_id"], g["client_nonce"], g["server_nonce"])
	if t != g["transcript"]:
		return [false, "transcript mismatch: " + t]
	var key := Auth.parse_key_json(JSON.stringify({"key_id": g["key_id"], "secret": g["secret"]}))
	if not key["ok"]:
		return [false, "key parse failed: " + str(key["error"])]
	if key["key_id"] != g["key_id"]:
		return [false, "key_id mismatch"]
	if key["secret"].size() != 32:
		return [false, "secret size != 32"]
	var cp := Auth.client_proof(key["secret"], t)
	if cp != g["client_proof"]:
		return [false, "client_proof mismatch: got %s want %s" % [cp, g["client_proof"]]]
	var sp := Auth.service_proof(key["secret"], t)
	if sp != g["service_proof"]:
		return [false, "service_proof mismatch: got %s want %s" % [sp, g["service_proof"]]]
	return [true, "ok"]

func test_constant_time_compare() -> Array:
	var a := "abcDEF_123".to_utf8_buffer()
	var b := "abcDEF_123".to_utf8_buffer()
	if not Auth.constant_time_eq(a, b):
		return [false, "equal buffers reported unequal"]
	var c := "abcDEF_124".to_utf8_buffer()
	if Auth.constant_time_eq(a, c):
		return [false, "different buffers reported equal"]
	if Auth.constant_time_eq(a, "abcd".to_utf8_buffer()):
		return [false, "different length reported equal"]
	return [true, "ok"]

func test_base64url_roundtrip_and_nonce() -> Array:
	var raw := PackedByteArray([0, 1, 2, 250, 251, 252, 253, 254, 255])
	var enc := Auth.b64url_encode(raw)
	if enc.contains("+") or enc.contains("/") or enc.contains("="):
		return [false, "not raw base64url: " + enc]
	if Auth.b64url_decode(enc) != raw:
		return [false, "roundtrip mismatch"]
	var nonce := Auth.random_nonce()
	if nonce.length() != 43:
		return [false, "nonce length %d != 43" % nonce.length()]
	if Auth.b64url_decode(nonce).size() != 32:
		return [false, "nonce does not decode to 32 bytes"]
	if nonce == Auth.random_nonce():
		return [false, "nonces are not fresh"]
	return [true, "ok"]

func test_key_file_rejects_bad_secret() -> Array:
	var bad := Auth.parse_key_json('{"key_id":"k1","secret":"AAAA"}')
	if bad["ok"]:
		return [false, "short secret accepted"]
	var no_id := Auth.parse_key_json('{"secret":"AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8"}')
	if no_id["ok"]:
		return [false, "missing key_id accepted"]
	return [true, "ok"]
