extends RefCounted

const Schema = preload("res://addons/peekaboo/core/schema.gd")
const Wire = preload("res://addons/peekaboo/core/wire.gd")
const Rooms = preload("res://addons/peekaboo/modules/rooms.gd")
const Players = preload("res://addons/peekaboo/modules/players.gd")
const Matches = preload("res://addons/peekaboo/modules/matches.gd")
const Scores = preload("res://addons/peekaboo/modules/scores.gd")
const Participation = preload("res://addons/peekaboo/modules/participation.gd")
const Events = preload("res://addons/peekaboo/modules/events.gd")

class MockCore:
	var caps: Dictionary = {}
	var manifest: Dictionary = {}
	var events: Array = []
	var rooms: Array = []
	var gauges: Array = []
	var noops: Dictionary = {}
	var clock: int = 1000

	func get_manifest() -> Dictionary:
		return manifest
	func has_capability(cap: String) -> bool:
		return caps.has(cap)
	func mark_noop(cap: String) -> void:
		if not noops.has(cap):
			noops[cap] = 0
		noops[cap] = int(noops[cap]) + 1
	func queue_event(entry: Dictionary) -> void:
		events.append(entry)
	func queue_room(room_id: String, state) -> void:
		rooms.append({"room_id": room_id, "state": state})
	func queue_gauge(name: String, value: float) -> void:
		gauges.append({"name": name, "value": value})
	func now_ms() -> int:
		return clock

func _manifest() -> Dictionary:
	var path := ProjectSettings.globalize_path("res://").path_join("../../examples/minimal-game/peekaboo.json").simplify_path()
	var res := Schema.load_file(path)
	return res["manifest"] if res["ok"] else {}

func _core(caps: Array) -> MockCore:
	var c := MockCore.new()
	c.manifest = _manifest()
	for cap in caps:
		c.caps[cap] = 1
	return c

func _hex_id_ok(id: String, prefix: String) -> bool:
	if not id.begins_with(prefix):
		return false
	var hex := id.substr(prefix.length())
	if hex.length() != 16:
		return false
	for i in range(hex.length()):
		var ch := hex.unicode_at(i)
		if not ((ch >= 48 and ch <= 57) or (ch >= 97 and ch <= 102)):
			return false
	return true

func test_random_ids_valid_pattern() -> Array:
	for i in range(20):
		var rid := Rooms.generate_room_id()
		if not _hex_id_ok(rid, "r_"):
			return [false, "bad room id: " + rid]
		var mid := Wire.random_id("m_", 8)
		if not _hex_id_ok(mid, "m_"):
			return [false, "bad match id: " + mid]
	var c := _core(["matches"])
	var got := Matches.start_match(c, {"room_id": "r_abc"}, {"planned_rounds": 2})
	if not _hex_id_ok(got, "m_"):
		return [false, "start_match returned bad id: " + got]
	return [true, "ok"]

func test_rooms_helpers() -> Array:
	var c := _core(["rooms"])
	if not Rooms.set_room(c, "r_abc", {"phase": "playing", "players": [{"ref": "seat-1", "seat": "1", "score": 3}]}):
		return [false, "valid room rejected"]
	if c.rooms.size() != 1 or c.rooms[0]["state"]["phase"] != "playing":
		return [false, "room not queued"]
	if Rooms.set_room(c, "r_abc", {"phase": "bogus"}):
		return [false, "invalid enum accepted"]
	if Rooms.set_room(c, "r_abc", {"phase": "waiting", "name": "bob"}):
		return [false, "reserved key in room state accepted"]
	if Rooms.set_room(c, "r_abc", {"undeclared": 1}):
		return [false, "undeclared room field accepted"]
	if Rooms.set_room(c, "bad id!", {"phase": "waiting"}):
		return [false, "invalid room id accepted"]
	if Rooms.set_room(c, "r_abc", {"phase": "waiting", "players": [{"ref": "seat-1", "token": "x"}]}):
		return [false, "reserved player field accepted"]
	if not Rooms.clear_room(c, "r_abc"):
		return [false, "clear_room rejected valid id"]
	if c.rooms[1]["state"] != null:
		return [false, "clear_room did not queue null state"]
	# Not negotiated -> counted no-op, nothing queued.
	var c2 := _core([])
	if Rooms.set_room(c2, "r_abc", {"phase": "waiting"}):
		return [false, "set_room succeeded without capability"]
	if c2.rooms.size() != 0 or int(c2.noops.get("rooms", 0)) != 1:
		return [false, "unnegotiated rooms call not counted no-op"]
	if Rooms.clear_room(c2, "r_abc") or int(c2.noops.get("rooms", 0)) != 2:
		return [false, "clear_room unnegotiated not counted"]
	return [true, "ok"]

func test_players_helpers() -> Array:
	var c := _core(["players"])
	if not Players.player_joined(c, {"room_id": "r_abc"}, "seat-1"):
		return [false, "player_joined rejected"]
	var e0: Dictionary = c.events[0]
	if e0["name"] != "player.joined" or e0["player_ref"] != "seat-1" or e0["room_id"] != "r_abc" or int(e0["at_ms"]) != 1000:
		return [false, "player.joined entry wrong: " + str(e0)]
	if e0.has("match_id") or e0.has("round"):
		return [false, "absent context fields added"]
	if not Players.player_departed(c, {"room_id": "r_abc"}, "seat-1", "dropped_lost", {"away_ms": 500, "standing": {"round": 1, "score": 3, "placement": 2, "connected": false}}):
		return [false, "player_departed rejected"]
	var e1: Dictionary = c.events[1]
	if e1["name"] != "player.departed" or e1["props"]["reason"] != "dropped_lost" or int(e1["props"]["away_ms"]) != 500:
		return [false, "player.departed entry wrong"]
	if e1["props"]["standing"]["placement"] != 2:
		return [false, "standing missing"]
	if Players.player_departed(c, {}, "seat-1", "bogus", {}):
		return [false, "invalid departure reason accepted"]
	if Players.player_joined(c, {}, "not valid!"):
		return [false, "invalid player_ref accepted"]
	var c2 := _core([])
	if Players.player_joined(c2, {}, "seat-1") or c2.events.size() != 0 or int(c2.noops.get("players", 0)) != 1:
		return [false, "unnegotiated players call not counted no-op"]
	return [true, "ok"]

func test_matches_helpers() -> Array:
	var c := _core(["matches"])
	var mid := Matches.start_match(c, {"room_id": "r_abc"}, {"planned_rounds": 2})
	if c.events.size() != 1 or c.events[0]["name"] != "match.started":
		return [false, "match.started not queued"]
	if c.events[0]["match_id"] != mid or int(c.events[0]["props"]["planned_rounds"]) != 2:
		return [false, "match.started entry wrong"]
	if not Matches.start_round(c, {"room_id": "r_abc", "match_id": mid, "round": 0}, {"activity": "gather", "planned_duration_ms": 30000}):
		return [false, "start_round rejected"]
	var rs: Dictionary = c.events[1]
	if rs["name"] != "round.started" or int(rs["round"]) != 0 or rs["props"]["activity"] != "gather":
		return [false, "round.started entry wrong: " + str(rs)]
	if not Matches.finish_round(c, {"room_id": "r_abc", "match_id": mid, "round": 0}, {"activity": "gather", "duration_ms": 12000, "end_reason": "completed", "flags": ["overtime"]}):
		return [false, "finish_round rejected"]
	var rf: Dictionary = c.events[2]
	if rf["name"] != "round.finished" or rf["props"]["end_reason"] != "completed" or rf["props"]["flags"][0] != "overtime":
		return [false, "round.finished entry wrong"]
	if Matches.start_round(c, {"match_id": mid, "round": 0}, {"activity": "nope"}):
		return [false, "undeclared activity accepted"]
	if Matches.start_round(c, {"match_id": mid, "round": -1}, {"activity": "gather"}):
		return [false, "negative round accepted"]
	if not Matches.end_match(c, mid, "completed", {"rounds_played": 1, "duration_ms": 9000}):
		return [false, "end_match rejected"]
	var me: Dictionary = c.events[3]
	if me["name"] != "match.ended" or me["props"]["reason"] != "completed" or int(me["props"]["rounds_played"]) != 1:
		return [false, "match.ended entry wrong"]
	if Matches.end_match(c, mid, "bogus"):
		return [false, "invalid end reason accepted"]
	# Unnegotiated still returns a valid id and counts the no-op.
	var c2 := _core([])
	var mid2 := Matches.start_match(c2, {}, {})
	if not _hex_id_ok(mid2, "m_") or c2.events.size() != 0 or int(c2.noops.get("matches", 0)) != 1:
		return [false, "unnegotiated start_match not counted no-op"]
	return [true, "ok"]

func test_scores_helpers() -> Array:
	var c := _core(["scores"])
	var ctx := {"room_id": "r_abc", "match_id": "m_0123456789abcdef", "round": 1}
	var result := {"activity": "gather", "rules_version": "gather-1", "results": [
		{"player_ref": "seat-1", "score": 12, "placement": 1, "stats": {"full_bag": false}},
		{"player_ref": "seat-2", "stats": {"full_bag": true}},
	]}
	if not Scores.record_scores(c, ctx, result):
		return [false, "valid scores rejected"]
	var e0: Dictionary = c.events[0]
	if e0["name"] != "scores.recorded" or e0["props"]["activity"] != "gather" or e0["props"]["results"].size() != 2:
		return [false, "scores.recorded entry wrong"]
	if e0["props"]["results"][1].has("score"):
		return [false, "absent score was filled in"]
	if Scores.record_scores(c, ctx, {"activity": "nope", "rules_version": "x", "results": [{"player_ref": "seat-1"}]}):
		return [false, "undeclared activity accepted"]
	if Scores.record_scores(c, ctx, {"activity": "gather", "rules_version": "wrong", "results": [{"player_ref": "seat-1"}]}):
		return [false, "rules_version mismatch accepted"]
	if Scores.record_scores(c, ctx, {"activity": "gather", "rules_version": "gather-1", "results": [{"player_ref": "seat-1", "bogus": 1}]}):
		return [false, "undeclared result field accepted"]
	var many: Array = []
	for i in range(65):
		many.append({"player_ref": "p_%d" % i})
	if Scores.record_scores(c, ctx, {"activity": "gather", "rules_version": "gather-1", "results": many}):
		return [false, "65 results accepted (max 64)"]
	if Scores.record_scores(c, ctx, {"activity": "gather", "rules_version": "gather-1", "results": [{"player_ref": "seat-1", "stats": {"nope": 1}}]}):
		return [false, "undeclared stat accepted"]
	var c2 := _core([])
	if Scores.record_scores(c2, {}, result) or c2.events.size() != 0 or int(c2.noops.get("scores", 0)) != 1:
		return [false, "unnegotiated scores call not counted no-op"]
	return [true, "ok"]

func test_participation_classifier_and_helper() -> Array:
	# offline > half -> disconnected
	var info := {"possible_ms": 1000, "offline_ms": 600, "actions": [100, 200]}
	if Participation.classify(info) != "disconnected":
		return [false, "offline > half should be disconnected, got " + Participation.classify(info)]
	# exactly half offline is not > half
	if Participation.classify({"possible_ms": 1000, "offline_ms": 500, "actions": [100, 200]}) == "disconnected":
		return [false, "exactly half offline classified disconnected"]
	# no opportunity -> no_chance
	if Participation.classify({"possible_ms": 0, "actions": []}) != "no_chance":
		return [false, "no opportunity should be no_chance"]
	# no actions -> idle
	if Participation.classify({"possible_ms": 1000, "actions": []}) != "idle":
		return [false, "no actions should be idle"]
	# longest actionless stretch > half -> partly_active
	if Participation.classify({"possible_ms": 1000, "actions": [100]}) != "partly_active":
		return [false, "long actionless stretch should be partly_active"]
	if Participation.classify({"possible_ms": 1000, "actions": [100, 600]}) != "active":
		return [false, "well spread actions should be active"]
	if Participation.classify({"possible_ms": 1000, "actions": [100]}, false) != "active":
		return [false, "disabled partly_active should return active"]
	# integer count form
	if Participation.classify({"possible_ms": 60000, "actions": 9}) != "partly_active":
		return [false, "action count should be partly_active"]
	if Participation.classify({"possible_ms": 60000, "actions": 9}, false) != "active":
		return [false, "disabled partly_active count should return active"]
	if Participation.classify({"possible_ms": 60000, "actions": 0}) != "idle":
		return [false, "zero action count should be idle"]
	# window + offline interval form
	var w_info := {
		"opportunity_windows": [[0, 1000]],
		"offline_intervals": [[0, 700]],
		"actions": [100],
	}
	if Participation.classify(w_info) != "disconnected":
		return [false, "window offline > half should be disconnected"]
	# player_round helper
	var c := _core(["participation", "matches", "players"])
	var ctx := {"room_id": "r_abc", "match_id": "m_0123456789abcdef", "round": 0}
	if not Participation.player_round(c, ctx, "seat-1", {"activity": "gather", "status": "active", "possible_ms": 1000, "active_ms": 800, "actions": 5}):
		return [false, "player_round rejected valid info"]
	var e0: Dictionary = c.events[0]
	if e0["name"] != "player.round" or e0["props"]["status"] != "active" or e0["player_ref"] != "seat-1" or int(e0["props"]["possible_ms"]) != 1000:
		return [false, "player.round entry wrong: " + str(e0)]
	if Participation.player_round(c, ctx, "seat-1", {"activity": "gather", "status": "bogus"}):
		return [false, "invalid status accepted"]
	var c2 := _core([])
	if Participation.player_round(c2, ctx, "seat-1", {"activity": "gather", "status": "idle"}) or c2.events.size() != 0 or int(c2.noops.get("participation", 0)) != 1:
		return [false, "unnegotiated participation call not counted no-op"]
	return [true, "ok"]

func test_events_and_gauges() -> Array:
	var c := _core(["events", "gauges"])
	if not Events.gauge(c, "rooms.open", 3.0):
		return [false, "valid gauge rejected"]
	if c.gauges.size() != 1 or float(c.gauges[0]["value"]) != 3.0:
		return [false, "gauge not queued"]
	if Events.gauge(c, "x", NAN) or Events.gauge(c, "", 1.0):
		return [false, "invalid gauge accepted"]
	if not Events.event(c, "game.powerup", {"kind": "speed"}, {"room_id": "r_abc"}):
		return [false, "declared event rejected"]
	var e0: Dictionary = c.events[0]
	if e0["name"] != "game.powerup" or e0["props"]["kind"] != "speed" or e0["room_id"] != "r_abc":
		return [false, "custom event entry wrong: " + str(e0)]
	if Events.event(c, "game.powerup", {"kind": "bogus"}):
		return [false, "invalid enum prop accepted"]
	if Events.event(c, "game.undeclared", {}):
		return [false, "undeclared event accepted"]
	if Events.event(c, "game.powerup", {"kind": "speed", "name": "bob"}):
		return [false, "reserved key in event props accepted"]
	if Events.event(c, "player.joined", {}):
		return [false, "core event name accepted as custom event"]
	var c2 := _core([])
	if Events.gauge(c2, "rooms.open", 1.0) or Events.event(c2, "game.powerup", {"kind": "speed"}) or c2.events.size() != 0 or c2.gauges.size() != 0:
		return [false, "unnegotiated event/gauge call enqueued data"]
	if int(c2.noops.get("gauges", 0)) != 1 or int(c2.noops.get("events", 0)) != 1:
		return [false, "unnegotiated event/gauge not counted"]
	return [true, "ok"]
