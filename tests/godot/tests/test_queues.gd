extends RefCounted

const Queues = preload("res://addons/peekaboo/core/queues.gd")
const Connection = preload("res://addons/peekaboo/core/connection.gd")

func test_drop_oldest_core_events() -> Array:
	var q = Queues.new()
	for i in range(300):
		q.push_event({"name": "player.joined", "at_ms": i, "props": {}})
	if q.core_events.size() != 256:
		return [false, "core_events size %d != 256" % q.core_events.size()]
	if int(q.core_events[0]["at_ms"]) != 44:
		return [false, "oldest not dropped first: first at_ms=%d" % int(q.core_events[0]["at_ms"])]
	if int(q.core_events[255]["at_ms"]) != 299:
		return [false, "newest missing"]
	if q.drop_count("core_events", "overflow") != 44:
		return [false, "drop count %d != 44" % q.drop_count("core_events", "overflow")]
	if q.total_dropped() != 44:
		return [false, "total_dropped wrong"]
	return [true, "ok"]

func test_lane_capacities_and_custom_events() -> Array:
	var q = Queues.new()
	if q.capacity["custom_events"] != 512 or q.capacity["errors"] != 128 or q.capacity["rooms"] != 512 or q.capacity["gauges"] != 128:
		return [false, "default capacities wrong"]
	for i in range(520):
		q.push_event({"name": "game.powerup", "at_ms": i, "props": {}})
	if q.custom_events.size() != 512:
		return [false, "custom_events size %d != 512" % q.custom_events.size()]
	if q.drop_count("custom_events", "overflow") != 8:
		return [false, "custom drop count wrong"]
	if q.core_events.size() != 0:
		return [false, "custom events leaked into core lane"]
	for i in range(140):
		q.push_error_entry({"at_ms": i, "message": "e"})
	if q.errors.size() != 128 or q.drop_count("errors", "overflow") != 12:
		return [false, "errors lane cap/drop wrong"]
	return [true, "ok"]

func test_rooms_and_gauges_coalesce_latest() -> Array:
	var q = Queues.new()
	q.set_room_state("r_a", {"phase": "waiting"})
	q.set_room_state("r_a", {"phase": "playing"})
	q.set_gauge("players.online", 1.0)
	q.set_gauge("players.online", 5.0)
	if q.counts()["rooms"] != 1 or q.counts()["gauges"] != 1:
		return [false, "coalescing failed"]
	var b: Dictionary = q.take_batch({"events": 128, "errors": 32, "rooms": 32, "gauges": 64})
	if b["rooms"].size() != 1 or b["rooms"][0]["state"]["phase"] != "playing":
		return [false, "latest room state not kept"]
	if float(b["gauges"]["players.online"]) != 5.0:
		return [false, "latest gauge not kept"]
	# state null (clear) must round-trip
	q.set_room_state("r_a", null)
	b = q.take_batch({"rooms": 32})
	if not b["rooms"][0]["state"] == null:
		return [false, "clear_room null state lost"]
	# room capacity 512, drop oldest key
	for i in range(520):
		q.set_room_state("r_%d" % i, {"n": i})
	if q.counts()["rooms"] != 512 or q.drop_count("rooms", "overflow") != 8:
		return [false, "room cap/drop wrong"]
	b = q.take_batch({"rooms": 1000})
	if b["rooms"][0]["room_id"] != "r_8":
		return [false, "oldest room not dropped first"]
	return [true, "ok"]

func test_take_batch_and_requeue() -> Array:
	var q = Queues.new()
	for i in range(10):
		q.push_event({"name": "player.joined", "at_ms": i, "props": {}})
	for i in range(5):
		q.push_error_entry({"at_ms": i, "message": "e"})
	q.set_gauge("g", 2.0)
	var b: Dictionary = q.take_batch({"events": 4, "errors": 2, "rooms": 32, "gauges": 64})
	if b["events"].size() != 4 or b["errors"].size() != 2 or b["gauges"].size() != 1:
		return [false, "take_batch limits wrong"]
	if b["queued"]["core_events"] != 6 or b["queued"]["errors"] != 3:
		return [false, "queued counts wrong"]
	# Requeue the four events and ensure order and no drop inflation.
	q.prepend_events(b["events"])
	if q.core_events.size() != 10 or int(q.core_events[0]["at_ms"]) != 0:
		return [false, "requeue order/count wrong"]
	if q.total_dropped() != 0:
		return [false, "requeue counted a drop"]
	# drop snapshot has lane/reason structure
	q.record_drop("gauges", "overflow")
	if not q.dropped_snapshot().has("gauges") or q.dropped_snapshot()["gauges"]["overflow"] != 1:
		return [false, "drop snapshot structure wrong"]
	return [true, "ok"]


func test_feedback_lane_for_and_prepend() -> Array:
	if Queues.lane_for("game.powerup") != "custom_events":
		return [false, "game lane wrong"]
	if Queues.lane_for("feedback.submitted") != "custom_events" or Queues.lane_for("feedback.shown") != "custom_events":
		return [false, "feedback lane wrong"]
	if Queues.lane_for("player.joined") != "core_events":
		return [false, "core lane wrong"]
	var q = Queues.new()
	q.push_event({"name": "player.joined", "at_ms": 1, "props": {}})
	for i in range(520):
		q.push_event({"name": "feedback.submitted", "at_ms": i + 2, "props": {"submission_id": "abc"}})
	if q.core_events.size() != 1 or q.custom_events.size() != 512:
		return [false, "feedback burst pushed out core events: core=%d custom=%d" % [q.core_events.size(), q.custom_events.size()]]
	if q.drop_count("custom_events", "overflow") != 8:
		return [false, "feedback overflow drop count wrong"]
	var b: Dictionary = q.take_batch({"events": 1000})
	if b["events"].size() != 513:
		return [false, "take_batch missing events"]
	q.prepend_events(b["events"])
	if q.core_events.size() != 1 or q.custom_events.size() != 512:
		return [false, "prepend_events put feedback in wrong lane: core=%d custom=%d" % [q.core_events.size(), q.custom_events.size()]]
	if str(q.custom_events[0]["name"]) != "feedback.submitted" or str(q.core_events[0]["name"]) != "player.joined":
		return [false, "prepend order/lane wrong"]
	var sid := str(q.custom_events[0]["props"]["submission_id"])
	if sid != "abc":
		return [false, "submission_id changed on prepend"]
	return [true, "ok"]

func test_trim_batch_drops_feedback_in_custom_lane() -> Array:
	var c := Connection.new()
	c.setup("server", {
		"configured": true,
		"url": "ws://127.0.0.1:1/v1/server",
		"game_id": "example-game",
		"server_id": "prod",
		"key_id": "k1",
		"secret": PackedByteArray([1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16]),
		"manifest": {},
		"capture_errors": false,
	})
	var huge := {"name": "feedback.submitted", "at_ms": 1, "props": {"blob": "x".repeat(40000)}}
	var body := {"events": [huge], "errors": [], "rooms": [], "gauges": {}, "batch_id": "b_1", "seq": 1}
	c._trim_batch(body)
	if body["events"].size() != 0:
		return [false, "oversize feedback event not trimmed"]
	if c.queues.drop_count("custom_events", "oversize") != 1:
		return [false, "feedback oversize not counted in custom lane: %s" % str(c.queues.dropped_snapshot())]
	if c.queues.drop_count("core_events", "oversize") != 0:
		return [false, "feedback oversize counted in core lane"]
	c.free()
	return [true, "ok"]
