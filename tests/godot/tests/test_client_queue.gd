extends RefCounted

const Queue = preload("res://addons/peekaboo/client/queue.gd")

func _rec(typ: String, _extra: Dictionary = {}, n: int = 0) -> Dictionary:
	var data := {"n": n}
	if typ == "error":
		data = {
			"kind": "engine_error", "message": "m", "function": "f", "file": "res://a.gd",
			"line": 1, "fingerprint": "fp", "occurrences": 1, "stack": [], "breadcrumbs": [],
		}
	return {
		"record_id": "%032x" % (n + 1),
		"type": typ,
		"time": 1700000000000,
		"game_id": "minimal-game",
		"server_id": "client",
		"context": {
			"game_version": "1", "platform": "linux",
			"app_run_id": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			"install_id": "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
			"room_id": null, "match_id": null, "round": null,
		},
		"data": data,
	}

func test_record_cap_and_drop_priority() -> Array:
	var q = Queue.new()
	# Error is protected while performance records are dropped first.
	q.push(_rec("error", {}, 0), "diagnostics")
	for i in range(250):
		q.push(_rec("frame_rate", {}, i + 1), "diagnostics")
	if q.count() != Queue.CAP_RECORDS:
		return [false, "count %d != %d" % [q.count(), Queue.CAP_RECORDS]]
	if q.total_dropped < 51:
		return [false, "drops %d too low" % q.total_dropped]
	var has_error := false
	for e in q.entries:
		if str(e["record"]["type"]) == "error":
			has_error = true
	if not has_error:
		return [false, "error record was dropped before performance records"]

	# Screen/funnel dropped before connection before errors.
	var q2 = Queue.new()
	q2.push(_rec("error", {}, 1), "diagnostics")
	q2.push(_rec("disconnect", {}, 2), "diagnostics")
	q2.push(_rec("screen_view", {}, 3), "analytics")
	for i in range(250):
		q2.push(_rec("load_time", {}, i + 10), "diagnostics")
	var kept_types: Dictionary = {}
	for e in q2.entries:
		kept_types[str(e["record"]["type"])] = true
	if not kept_types.has("error") or not kept_types.has("disconnect") or not kept_types.has("screen_view"):
		return [false, "priority drop removed higher-priority records: %s" % str(kept_types.keys())]
	return [true, "ok"]

func test_byte_cap() -> Array:
	var q = Queue.new()
	for i in range(200):
		var rec := _rec("load_time", {}, i)
		# Bypass sanitisation: push records with ~2 KiB free-form data.
		rec["data"]["blob"] = "x".repeat(2000)
		q.push(rec, "diagnostics")
	if q.count() > Queue.CAP_RECORDS:
		return [false, "record cap exceeded"]
	if q.total_bytes() > Queue.CAP_BYTES:
		return [false, "bytes %d > cap %d" % [q.total_bytes(), Queue.CAP_BYTES]]
	if q.total_dropped == 0:
		return [false, "byte cap did not drop anything"]
	return [true, "ok"]

func test_ttl_prune() -> Array:
	var now := {"t": 1700000000000}
	var q = Queue.new()
	q.set_clock(func(): return now["t"])
	q.push(_rec("load_time", {}, 1), "diagnostics")
	q.push(_rec("error", {}, 2), "diagnostics")
	now["t"] += Queue.TTL_MS - 1000
	if q.prune_expired(now["t"]) != 0:
		return [false, "pruned before TTL"]
	now["t"] += 2000
	if q.prune_expired(now["t"]) != 2:
		return [false, "TTL did not prune both records"]
	if q.count() != 0:
		return [false, "records left after TTL"]
	if int(q.dropped.get("ttl", 0)) != 2:
		return [false, "ttl drop not counted: %s" % str(q.dropped)]
	# A record pushed after the clock jump triggers pruning too.
	q.set_clock(func(): return 1700000000000)
	q.push(_rec("load_time", {}, 3), "diagnostics")
	q.set_clock(func(): return 1700000000000 + Queue.TTL_MS + 1)
	q.push(_rec("load_time", {}, 4), "diagnostics")
	if q.count() != 1:
		return [false, "stale record not pruned on push"]
	return [true, "ok"]

func test_purge_class() -> Array:
	var q = Queue.new()
	q.push(_rec("error", {}, 1), "diagnostics")
	q.push(_rec("screen_view", {}, 2), "analytics")
	q.push(_rec("funnel_step", {}, 3), "analytics")
	if q.purge_class("analytics") != 2:
		return [false, "purge analytics count wrong"]
	if q.count() != 1 or q.count_class("diagnostics") != 1:
		return [false, "purge removed wrong class"]
	if q.purge_class("analytics") != 0:
		return [false, "purge not idempotent"]
	return [true, "ok"]

func test_batch_limits_40_and_32k() -> Array:
	var q = Queue.new()
	for i in range(45):
		q.push(_rec("load_time", {}, i), "diagnostics")
	var b1: Array = q.take_batch(40, 32768)
	if b1.size() != 40:
		return [false, "first batch %d != 40" % b1.size()]
	if q.count() != 5:
		return [false, "remaining %d != 5" % q.count()]
	var b2: Array = q.take_batch(40, 32768)
	if b2.size() != 5 or q.count() != 0:
		return [false, "second batch %d, left %d" % [b2.size(), q.count()]]

	# 32 KiB cap: 40 records of ~1 KiB each cannot all fit one batch.
	var q2 = Queue.new()
	for i in range(40):
		var rec := _rec("load_time", {}, i)
		rec["data"]["blob"] = "y".repeat(1000)
		q2.push(rec, "diagnostics")
	var batch: Array = q2.take_batch(40, 32768)
	if batch.size() >= 40:
		return [false, "32KiB cap not applied: %d records" % batch.size()]
	var total := 0
	for e in batch:
		total += Queue.record_bytes(e["record"])
	if total > 32768:
		return [false, "batch bytes %d > 32768" % total]
	# Drain the rest.
	var guard := 0
	while q2.count() > 0 and guard < 50:
		guard += 1
		var b: Array = q2.take_batch(40, 32768)
		if b.is_empty():
			return [false, "take_batch stalled"]
	return [true, "ok"]

func test_sanitize_and_fit_record() -> Array:
	var rec := _rec("error", {}, 1)
	rec["data"]["message"] = "m".repeat(5000)
	rec["data"]["kind"] = "k".repeat(400)
	var clean: Dictionary = Queue.sanitize_record(rec)
	if Queue.static_bytes(clean["data"]["message"]) > Queue.MAX_MESSAGE_BYTES:
		return [false, "message not truncated to 1KiB"]
	if Queue.static_bytes(clean["data"]["kind"]) > Queue.MAX_STRING_BYTES:
		return [false, "kind not truncated to 256B"]

	# Oversize due to breadcrumbs and stack: drop oldest breadcrumbs first,
	# then deepest stack frames (keep the top).
	var big := _rec("error", {}, 2)
	var bcs: Array = []
	for i in range(20):
		var data: Dictionary = {}
		for j in range(8):
			data["k%d" % j] = "z".repeat(250)
		bcs.append({"kind": "ui", "name": "b%d" % i, "data": data})
	big["data"]["breadcrumbs"] = bcs
	var stack: Array = []
	for i in range(24):
		stack.append(("frame%d " % i) + "s".repeat(250))
	big["data"]["stack"] = stack
	if Queue.record_bytes(Queue.sanitize_record(big)) <= Queue.MAX_RECORD_BYTES:
		return [false, "test record not oversize before fitting"]
	var fitted: Dictionary = Queue.fit_record(big)
	if fitted.is_empty():
		return [false, "fit_record dropped a record it could fit"]
	if Queue.record_bytes(fitted) > Queue.MAX_RECORD_BYTES:
		return [false, "fitted record still oversize"]
	var kept_bcs: Array = fitted["data"]["breadcrumbs"]
	if kept_bcs.size() >= 20:
		return [false, "oldest breadcrumbs were not dropped"]
	if str(kept_bcs[kept_bcs.size() - 1]["name"]) != "b19":
		return [false, "newest breadcrumb not kept"]
	var kept_stack: Array = fitted["data"]["stack"]
	if kept_stack.is_empty() or not str(kept_stack[0]).begins_with("frame0"):
		return [false, "top stack frame not kept"]
	# Stack trimming happens after breadcrumbs are exhausted: build a record
	# that needs stack trimming and verify deepest frames go first.
	var stack_rec := _rec("error", {}, 4)
	var frames: Array = []
	for i in range(24):
		frames.append(("f%d " % i) + "x".repeat(240))
	stack_rec["data"]["stack"] = frames
	var blob2: Array = []
	var k := 0
	while Queue.record_bytes(Queue.sanitize_record(stack_rec)) <= Queue.MAX_RECORD_BYTES + 500 and k < 10000:
		blob2.append(k)
		stack_rec["data"]["blob"] = blob2
		k += 1
	var fitted2: Dictionary = Queue.fit_record(stack_rec)
	if fitted2.is_empty():
		return [false, "stack record was dropped instead of trimmed"]
	var kept2: Array = fitted2["data"]["stack"]
	if kept2.size() >= 24:
		return [false, "deepest stack frames were not dropped"]
	if not str(kept2[0]).begins_with("f0 "):
		return [false, "top stack frame not kept after trimming"]
	if int(str(kept2[kept2.size() - 1]).split(" ")[0].substr(1)) != kept2.size() - 1:
		return [false, "frames were not dropped from the deepest end"]

	# Record that cannot fit even after trimming is dropped (empty dict).
	var hopeless := _rec("load_time", {}, 3)
	var big_data: Dictionary = {}
	for i in range(120):
		big_data["k%d" % i] = "y".repeat(250)
	hopeless["data"]["blob"] = big_data
	if Queue.record_bytes(hopeless) <= Queue.MAX_RECORD_BYTES:
		return [false, "hopeless record not oversize"]
	if not Queue.fit_record(hopeless).is_empty():
		return [false, "unfit record was not dropped"]
	return [true, "ok"]

func test_persistence_roundtrip() -> Array:
	var path := "user://peekaboo_test_queue_%d.json" % Time.get_ticks_usec()
	var q = Queue.new()
	q.push(_rec("error", {}, 1), "diagnostics")
	q.push(_rec("screen_view", {}, 2), "analytics")
	if not q.save(path):
		return [false, "save failed"]
	var q2 = Queue.new()
	if not q2.load(path):
		return [false, "load failed"]
	if q2.count() != 2 or q2.count_class("analytics") != 1:
		return [false, "loaded queue mismatch"]
	DirAccess.remove_absolute(ProjectSettings.globalize_path(path))
	return [true, "ok"]

func test_load_normalizes_whole_numbers() -> Array:
	var path := "user://peekaboo_test_queue_norm_%d.json" % Time.get_ticks_usec()
	var rec := _rec("feedback.submitted", {}, 1)
	rec["time"] = 1798521784609
	rec["context"]["round"] = 2
	rec["data"] = {"form": "post_match", "version": 1, "answers": {"fun": 4}}
	var q = Queue.new()
	q.push(rec, "feedback")
	if not q.save(path):
		return [false, "save failed"]
	var q2 = Queue.new()
	if not q2.load(path):
		return [false, "load failed"]
	var text := JSON.stringify(q2.entries[0]["record"])
	if text.contains("1798521784609.0"):
		return [false, "time kept .0 after load: " + text]
	if not text.contains("\"time\":1798521784609"):
		return [false, "time not stringified as int: " + text]
	if not text.contains("\"round\":2"):
		return [false, "round not stringified as int: " + text]
	DirAccess.remove_absolute(ProjectSettings.globalize_path(path))
	return [true, "ok"]

func test_feedback_sanitize_preserves_long_answers() -> Array:
	var rec := _rec("feedback.submitted", {}, 1)
	var long_comment := String.chr(0x1F600).repeat(1000)
	rec["data"] = {"form": "post_match", "version": 1, "answers": {"comment": long_comment, "fun": 4}}
	var clean: Dictionary = Queue.sanitize_record(rec)
	if clean["data"]["answers"]["comment"] != long_comment:
		return [false, "long comment answer was truncated: len=%d" % str(clean["data"]["answers"]["comment"]).length()]
	if int(clean["data"]["answers"]["fun"]) != 4:
		return [false, "numeric answer lost"]
	var fitted: Dictionary = Queue.fit_record(rec)
	if fitted.is_empty():
		return [false, "long comment record did not fit"]
	if fitted["data"]["answers"]["comment"] != long_comment:
		return [false, "long comment answer truncated by fit"]
	return [true, "ok"]

func test_feedback_priority_and_cls_counts() -> Array:
	if Queue.type_rank({"type": "feedback.shown"}) != 1:
		return [false, "feedback.shown rank wrong"]
	if Queue.type_rank({"type": "feedback.submitted"}) != 5:
		return [false, "feedback.submitted rank wrong"]
	var q = Queue.new()
	q.push(_rec("feedback.submitted", {}, 1), "feedback")
	if q.class_counts().get("feedback", 0) != 1:
		return [false, "feedback class count missing"]
	q.push(_rec("feedback.shown", {}, 2), "analytics")
	# submitted survives capacity eviction; shown is an analytics record.
	for i in range(260):
		q.push(_rec("screen_view", {}, i + 3), "analytics")
	var has_submitted := false
	for e in q.entries:
		if str(e["record"]["type"]) == "feedback.submitted":
			has_submitted = true
	if not has_submitted:
		return [false, "feedback.submitted was dropped before lower-priority records"]
	return [true, "ok"]
