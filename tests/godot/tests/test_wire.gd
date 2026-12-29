extends RefCounted

const Wire = preload("res://addons/peekaboo/core/wire.gd")

func test_envelope_shape() -> Array:
	var env := Wire.envelope("heartbeat", "example-game", "prod", {"seq": 1})
	if int(env["v"]) != 1:
		return [false, "v != 1"]
	if env["type"] != "heartbeat" or env["game_id"] != "example-game" or env["server_id"] != "prod":
		return [false, "envelope fields wrong"]
	if not str(env["id"]).begins_with("m_"):
		return [false, "message id missing m_ prefix"]
	if int(env["ts"]) <= 0:
		return [false, "ts not set"]
	if typeof(env["body"]) != TYPE_DICTIONARY or env["body"]["seq"] != 1:
		return [false, "body wrong"]
	return [true, "ok"]

func test_ids_and_encoding() -> Array:
	var mid := Wire.random_id("m_", 8)
	var rid := Wire.random_id("r_", 8)
	if not mid.begins_with("m_") or not rid.begins_with("r_"):
		return [false, "id prefix wrong"]
	var hex := rid.substr(2)
	if hex.length() != 16:
		return [false, "unexpected hex length"]
	for i in range(hex.length()):
		var c := hex.unicode_at(i)
		var ok := (c >= 48 and c <= 57) or (c >= 97 and c <= 102)
		if not ok:
			return [false, "non-hex char in id"]
	if Wire.random_id("m_", 8) == mid:
		return [false, "ids not random"]
	var text := Wire.encode({"a": 1, "b": "x"})
	var dec := Wire.decode(text)
	if not dec["ok"] or int(dec["value"]["a"]) != 1:
		return [false, "encode/decode failed"]
	if Wire.decode("{not json")["ok"]:
		return [false, "invalid JSON accepted"]
	if not Wire.is_opaque_id("seat-2") or Wire.is_opaque_id("bad id") or Wire.is_opaque_id(""):
		return [false, "opaque id validation wrong"]
	if not Wire.is_finite_number(1) or Wire.is_finite_number(NAN) or Wire.is_finite_number("1"):
		return [false, "finite number check wrong"]
	return [true, "ok"]

func test_check_envelope_wrong_ids() -> Array:
	var env := Wire.envelope("welcome", "g1", "s1", {})
	if not Wire.check_envelope(env, "g1", "s1")["ok"]:
		return [false, "valid envelope rejected"]
	if Wire.check_envelope(env, "g2", "s1")["ok"]:
		return [false, "wrong game_id accepted"]
	if Wire.check_envelope(env, "g1", "s2")["ok"]:
		return [false, "wrong server_id accepted"]
	return [true, "ok"]
