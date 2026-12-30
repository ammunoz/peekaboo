extends RefCounted

const Schema = preload("res://addons/peekaboo/core/schema.gd")

func _example_path() -> String:
	return ProjectSettings.globalize_path("res://").path_join("../../examples/minimal-game/peekaboo.json").simplify_path()

func _minimal() -> Dictionary:
	return {
		"manifest_version": 1,
		"game_id": "example-game",
		"display_name": "Example Game",
	}

func test_load_example_and_defaults() -> Array:
	var res := Schema.load_file(_example_path())
	if not res["ok"]:
		return [false, "example manifest rejected: " + str(res["error"])]
	var m: Dictionary = res["manifest"]
	if m["game_id"] != "minimal-game":
		return [false, "game_id wrong"]
	if m["player_identity"] != "seat":
		return [false, "player_identity default missing"]
	if m["activities"][0]["score_direction"] != "higher":
		return [false, "score_direction default missing"]
	if m["client"]["consent"]["diagnostics"] != "opt_out":
		return [false, "client diagnostics default missing"]
	# A manifest without those keys gets defaults too.
	var d := Schema.parse_dict(_minimal())
	if not d["ok"]:
		return [false, "minimal manifest rejected: " + str(d["error"])]
	if d["manifest"]["player_identity"] != "seat":
		return [false, "default player_identity missing"]
	var with_cmd := {
		"manifest_version": 1, "game_id": "example-game", "display_name": "Example",
		"activities": [{"id": "gather", "rules_version": "c1"}],
		"events": [{"name": "game.powerup"}],
		"commands": [{"name": "set_next", "scope": "room", "role": "operator"}],
		"client": {"consent": {"analytics": "opt_in"}},
	}
	var d2 := Schema.parse_dict(with_cmd)
	if not d2["ok"]:
		return [false, "defaults manifest rejected: " + str(d2["error"])]
	var mm: Dictionary = d2["manifest"]
	if mm["activities"][0]["score_direction"] != "higher":
		return [false, "activity score_direction default missing"]
	if int(mm["events"][0]["version"]) != 1:
		return [false, "event version default missing"]
	if mm["commands"][0]["danger"] != "low" or int(mm["commands"][0]["timeout_ms"]) != 10000:
		return [false, "command defaults missing"]
	if mm["client"]["consent"]["diagnostics"] != "opt_out":
		return [false, "client diagnostics default missing"]
	return [true, "ok"]

func test_rejects_reserved_keys() -> Array:
	var m := _minimal()
	m["room_fields"] = {"player_name": {"type": "string", "max_len": 8}}
	var r := Schema.parse_dict(m)
	if r["ok"]:
		return [false, "reserved room field accepted"]
	var m2 := _minimal()
	m2["player_fields"] = {"token": {"type": "string", "max_len": 8}}
	if Schema.parse_dict(m2)["ok"]:
		return [false, "reserved player field accepted"]
	var m3 := _minimal()
	m3["events"] = [{"name": "game.test", "props": {"email": {"type": "string", "max_len": 32}}}]
	if Schema.parse_dict(m3)["ok"]:
		return [false, "reserved event prop accepted"]
	var m4 := _minimal()
	m4["room_fields"] = {"IP_Address": {"type": "string", "max_len": 8}}
	if Schema.parse_dict(m4)["ok"]:
		return [false, "case-insensitive reserved key accepted"]
	if Schema.find_reserved_key({"a": [{"display_name": "x"}]}) != "a.0.display_name":
		return [false, "find_reserved_key did not find nested reserved key"]
	if not Schema.find_reserved_key({"phase": "playing"}).is_empty():
		return [false, "clean payload flagged"]
	return [true, "ok"]

func test_rejects_bad_manifest_and_limits() -> Array:
	var m := _minimal()
	m["capabilities"] = ["rooms", "bogus"]
	if Schema.parse_dict(m)["ok"]:
		return [false, "unknown capability accepted in manifest"]
	var m2 := _minimal()
	m2["capabilities"] = ["participation"]
	if Schema.parse_dict(m2)["ok"]:
		return [false, "participation without matches/players accepted"]
	# limits
	var m3 := _minimal()
	m3["metrics"] = []
	for i in range(129):
		m3["metrics"].append({"key": "m%d" % i, "label": "M%d" % i})
	if Schema.parse_dict(m3)["ok"]:
		return [false, "129 metrics accepted"]
	var m4 := _minimal()
	m4["room_fields"] = {}
	for i in range(25):
		m4["room_fields"]["f%d" % i] = {"type": "int"}
	if Schema.parse_dict(m4)["ok"]:
		return [false, "25 room fields accepted"]
	var m5 := _minimal()
	m5["commands"] = []
	for i in range(33):
		m5["commands"].append({"name": "c%d" % i, "scope": "server", "role": "operator"})
	if Schema.parse_dict(m5)["ok"]:
		return [false, "33 commands accepted"]
	var m6 := _minimal()
	m6["events"] = [{"name": "game.ok", "props": {}}]
	for i in range(17):
		m6["events"][0]["props"]["p%d" % i] = {"type": "int"}
	if Schema.parse_dict(m6)["ok"]:
		return [false, "17 event props accepted"]
	var m7 := _minimal()
	m7["client"] = {"screens": ["menu"]}
	if Schema.parse_dict(m7)["ok"]:
		return [false, "client without consent.analytics accepted"]
	var m8 := _minimal()
	m8["activities"] = [{"id": "a", "rules_version": "1", "stats": [{"key": "x", "type": "string"}]}]
	if Schema.parse_dict(m8)["ok"]:
		return [false, "string stat without max_len accepted"]
	return [true, "ok"]

func test_capability_negotiation() -> Array:
	var neg := Schema.negotiate({"core": 1, "rooms": 3, "players": 1, "future_thing": 9, "events": 2})
	if not neg.has("core") or int(neg["core"]) != 1:
		return [false, "core missing"]
	if int(neg["rooms"]) != 1:
		return [false, "lower version not chosen: %s" % str(neg["rooms"])]
	if int(neg["events"]) != 1:
		return [false, "events version wrong"]
	if not neg.has("players"):
		return [false, "players missing"]
	if neg.has("future_thing"):
		return [false, "unknown server capability not ignored"]
	var neg_arr := Schema.negotiate(["core", "rooms", "unknown"])
	if not neg_arr.has("rooms") or neg_arr.has("unknown"):
		return [false, "array capability negotiation wrong"]
	if not Schema.negotiate({}).is_empty():
		return [false, "empty server capabilities should negotiate nothing"]
	return [true, "ok"]

func test_manifest_hash_matches_golden() -> Array:
	var gpath := ProjectSettings.globalize_path("res://").path_join("../../contracts/golden/manifest-hash.json").simplify_path()
	var f := FileAccess.open(gpath, FileAccess.READ)
	if f == null:
		return [false, "cannot read manifest-hash golden"]
	var g = JSON.parse_string(f.get_as_text())
	var loaded := Schema.load_file(_example_path())
	if not loaded["ok"]:
		return [false, "example manifest rejected"]
	# Hash the original parsed document (before defaults) like the Go tool does.
	var raw := Schema.parse_text(FileAccess.get_file_as_string(_example_path()))
	if not raw["ok"]:
		return [false, "raw parse failed"]
	var h := Schema.manifest_hash(raw["manifest"])
	if h != g["hash"]:
		return [false, "hash mismatch: got %s want %s" % [h, g["hash"]]]
	return [true, "ok"]

func test_validate_fields() -> Array:
	var decl := {"seat": {"type": "string", "max_len": 4}, "score": {"type": "int"}, "phase": {"type": "enum", "values": ["a", "b"]}}
	var ok := Schema.validate_fields(decl, {"seat": "abc", "score": 3, "phase": "b"})
	if not ok["ok"]:
		return [false, "valid fields rejected"]
	if Schema.validate_fields(decl, {"seat": "toolong"}).has("ok") and Schema.validate_fields(decl, {"seat": "toolong"})["ok"]:
		return [false, "max_len violation accepted"]
	if Schema.validate_fields(decl, {"nope": 1})["ok"]:
		return [false, "undeclared field accepted"]
	if Schema.validate_fields(decl, {"name": "x"})["ok"]:
		return [false, "reserved field accepted"]
	return [true, "ok"]

func _invalid_dir() -> String:
	return ProjectSettings.globalize_path("res://").path_join("../../testdata/games/invalid").simplify_path()

func _coop_path() -> String:
	return ProjectSettings.globalize_path("res://").path_join("../../testdata/games/coop.json").simplify_path()

func _feedback_form() -> Dictionary:
	return {
		"id": "post_match", "version": 2,
		"questions": [
			{"key": "fun", "type": "int", "min": 1, "max": 5},
			{"key": "length", "type": "enum", "values": ["Too short", "About right", "Too long"]},
			{"key": "again", "type": "bool"},
			{"key": "fair", "type": "float", "min": 0, "max": 10},
			{"key": "comment", "type": "string", "max_len": 5},
		],
	}

func test_feedback_invalid_fixtures() -> Array:
	var dir := _invalid_dir()
	var f := FileAccess.open(dir.path_join("cases.json"), FileAccess.READ)
	if f == null:
		return [false, "cannot read invalid cases.json"]
	var cases = JSON.parse_string(f.get_as_text())
	if typeof(cases) != TYPE_ARRAY:
		return [false, "cases.json is not an array"]
	var count := 0
	for c in cases:
		var file := str(c["file"])
		if not file.begins_with("feedback-"):
			continue
		count += 1
		var text := FileAccess.get_file_as_string(dir.path_join(file))
		if text.is_empty():
			return [false, "cannot read " + file]
		var res := Schema.parse_text(text)
		if res["ok"]:
			return [false, "invalid fixture accepted: " + file]
		if res["path"] != str(c["pointer"]):
			return [false, "%s rejected at %s, want %s" % [file, res["path"], c["pointer"]]]
	if count == 0:
		return [false, "no feedback cases found in cases.json"]
	return [true, "ok"]

func test_coop_manifest_and_hash() -> Array:
	var text := FileAccess.get_file_as_string(_coop_path())
	if text.is_empty():
		return [false, "cannot read coop.json"]
	var res := Schema.parse_text(text)
	if not res["ok"]:
		return [false, "coop.json rejected: " + str(res["error"])]
	var m: Dictionary = res["manifest"]
	if not m.has("feedback") or m["feedback"].size() != 1:
		return [false, "coop feedback missing"]
	var form: Dictionary = m["feedback"][0]
	if form["id"] != "post_match" or int(form["version"]) != 2:
		return [false, "coop form wrong"]
	var h := Schema.manifest_hash(m)
	var want := "sha256:0f79fba096fcfc0a8e84fe43b36fc8aa5e790633a2588a01d2a8a014b39200c1"
	if h != want:
		return [false, "coop hash mismatch: got %s want %s" % [h, want]]
	return [true, "ok"]

func test_no_feedback_section_by_default() -> Array:
	var text := JSON.stringify(_minimal())
	var res := Schema.parse_text(text)
	if not res["ok"]:
		return [false, "minimal manifest rejected: " + str(res["error"])]
	if res["manifest"].has("feedback"):
		return [false, "minimal manifest gained a feedback key"]
	if Schema.core_manifest("example-game").has("feedback"):
		return [false, "core_manifest gained a feedback key"]
	return [true, "ok"]

func test_find_feedback_form() -> Array:
	var m := {
		"feedback": [
			{"id": "post_match", "version": 1, "questions": []},
			{"id": "other", "version": 9, "questions": []},
			{"id": "post_match", "version": 3, "questions": []},
			{"id": "post_match", "version": 2, "questions": []},
		],
	}
	var f := Schema.find_feedback_form(m, "post_match")
	if f.is_empty() or int(f.get("version", 0)) != 3:
		return [false, "did not pick highest version"]
	if not Schema.find_feedback_form(m, "missing").is_empty():
		return [false, "missing form did not return empty"]
	if not Schema.find_feedback_form(Schema.core_manifest("example-game"), "x").is_empty():
		return [false, "manifest without feedback did not return empty"]
	var coop := Schema.parse_text(FileAccess.get_file_as_string(_coop_path()))
	if not coop["ok"]:
		return [false, "coop rejected"]
	var cf := Schema.find_feedback_form(coop["manifest"], "post_match")
	if cf.is_empty() or int(cf.get("version", 0)) != 2:
		return [false, "coop form not found"]
	return [true, "ok"]

func test_validate_feedback_answers() -> Array:
	var form := _feedback_form()
	var r := Schema.validate_feedback_answers(form, {
		"fun": 4.0,
		"length": "About right",
		"again": false,
		"fair": 7,
		"comment": "\u0001\n hi ",
	})
	if not r["ok"]:
		return [false, "valid answers rejected: " + str(r["error"])]
	var a: Dictionary = r["answers"]
	if typeof(a["fun"]) != TYPE_INT or int(a["fun"]) != 4:
		return [false, "whole float int answer wrong"]
	if a["length"] != "About right" or a["again"] != false:
		return [false, "enum or bool answer wrong"]
	if typeof(a["fair"]) != TYPE_FLOAT or abs(float(a["fair"]) - 7.0) > 0.0001:
		return [false, "int float answer wrong"]
	if a["comment"] != "hi":
		return [false, "string cleanup wrong: %s" % str(a["comment"])]
	if a.keys() != ["fun", "length", "again", "fair", "comment"]:
		return [false, "answers not in question order"]
	# A valid answer may leave null and blank answers skipped.
	var partial := Schema.validate_feedback_answers(form, {"fun": 3, "comment": null})
	if not partial["ok"] or partial["answers"].size() != 1 or int(partial["answers"]["fun"]) != 3:
		return [false, "null answer not skipped"]
	# Control characters except newline and tab are stripped, then trimmed.
	var tab := Schema.validate_feedback_answers(form, {"comment": "\u0001\nhi\t"})
	if not tab["ok"] or tab["answers"]["comment"] != "hi":
		return [false, "strip/trim order or newline handling wrong: %s" % str(tab["answers"].get("comment", ""))]
	var keep := Schema.validate_feedback_answers(form, {"comment": "a\nb\tc"})
	if not keep["ok"] or keep["answers"]["comment"] != "a\nb\tc":
		return [false, "newline and tab inside text were not kept"]
	# String length counts code points.
	var short_form := {"questions": [{"key": "comment", "type": "string", "max_len": 2}]}
	var emoji_ok := Schema.validate_feedback_answers(short_form, {"comment": "😀😀"})
	if not emoji_ok["ok"]:
		return [false, "two emoji rejected: " + str(emoji_ok["error"])]
	var emoji_bad := Schema.validate_feedback_answers(short_form, {"comment": "😀😀😀"})
	if emoji_bad["ok"] or emoji_bad["error"] != "string_too_long":
		return [false, "three emoji accepted or wrong code: " + str(emoji_bad["error"])]
	# Errors.
	var cases := [
		[{"fun": 3, "nope": 1}, "undeclared_question"],
		[{"fun": 3, "nope": null}, "undeclared_question"],
		[{"fun": "4"}, "bad_type"],
		[{"fun": 3.5}, "bad_type"],
		[{"fun": 6}, "out_of_range"],
		[{"fun": 0}, "out_of_range"],
		[{"fair": 11}, "out_of_range"],
		[{"fair": "7"}, "bad_type"],
		[{"again": 1}, "bad_type"],
		[{"length": "Bad"}, "bad_type"],
		[{"comment": 5}, "bad_type"],
		[{"comment": "123456"}, "string_too_long"],
		[{"fun": null, "comment": " \u0001 "}, "no_answers"],
		[{}, "no_answers"],
	]
	for c in cases:
		var res := Schema.validate_feedback_answers(form, c[0])
		if res["ok"]:
			return [false, "invalid answers accepted for %s" % str(c[0])]
		if res["error"] != c[1]:
			return [false, "error for %s = %s, want %s" % [str(c[0]), str(res["error"]), c[1]]]
	return [true, "ok"]
