extends RefCounted

const Facade = preload("res://addons/peekaboo/live_ops.gd")

class FakeTransport:
	var calls: Array = []
	var responses: Array = []
	var default_code := 202

	func deliver(url: String, body: String, callback: Callable) -> void:
		calls.append({"url": url, "body": body})
		var code := default_code
		var retry := 0
		if not responses.is_empty():
			var r = responses.pop_front()
			code = int(r.get("code", default_code))
			retry = int(r.get("retry_after", 0))
		callback.call(code, retry, "")

var _dir := ""

func before_each() -> void:
	Facade.shutdown()
	if not _dir.is_empty():
		_rm_rf(_dir)
	_dir = "user://peekaboo_test_transport_%d" % Time.get_ticks_usec()

func after_all() -> void:
	Facade.shutdown()
	if not _dir.is_empty():
		_rm_rf(_dir)

func _rm_rf(path: String) -> void:
	var abs := ProjectSettings.globalize_path(path)
	var d := DirAccess.open(abs)
	if d == null:
		return
	d.list_dir_begin()
	var n := d.get_next()
	while n != "":
		if n != "." and n != "..":
			var p := abs.path_join(n)
			if d.current_is_dir():
				_rm_rf(p)
			else:
				DirAccess.remove_absolute(p)
		n = d.get_next()
	d.list_dir_end()
	DirAccess.remove_absolute(abs)

func _install(fake, clock_state = null, subdir := "store") -> int:
	var src := ProjectSettings.globalize_path("res://").path_join("../../examples/minimal-game/peekaboo.json").simplify_path()
	var f := FileAccess.open(src, FileAccess.READ)
	var doc = JSON.parse_string(f.get_as_text())
	f.close()
	doc["client"]["consent"] = {"analytics": "opt_out", "diagnostics": "opt_out"}
	DirAccess.make_dir_recursive_absolute(ProjectSettings.globalize_path(_dir))
	var mpath := _dir.path_join("peekaboo.json")
	if not FileAccess.file_exists(mpath):
		var out := FileAccess.open(mpath, FileAccess.WRITE)
		out.store_string(JSON.stringify(doc))
		out.close()
	var opts := {
		"manifest_path": mpath,
		"endpoint": "https://game.example/",
		"game_version": "1.0.0",
		"storage_dir": _dir.path_join(subdir),
		"transport_hook": fake,
	}
	if clock_state != null:
		opts["clock"] = func(): return int(clock_state["now"])
	return Facade.install_client(opts)

func _parse_body(body: String) -> Dictionary:
	var parsed = JSON.parse_string(body)
	if typeof(parsed) != TYPE_DICTIONARY:
		return {}
	return parsed

func test_accepted_200_and_202_remove_batch() -> Array:
	for code in [202, 200]:
		var fake = FakeTransport.new()
		fake.default_code = code
		if _install(fake, null, "s_%d" % code) != OK:
			return [false, "install failed for %d" % code]
		var node = Facade.node()
		Facade.load_time("boot", 10)
		if node.queue.count() == 0:
			return [false, "nothing queued for %d" % code]
		Facade.flush()
		if node.queue.count() != 0:
			return [false, "queue not cleared on %d: %d left" % [code, node.queue.count()]]
		if fake.calls.size() != 1:
			return [false, "expected 1 call for %d, got %d" % [code, fake.calls.size()]]
		if str(fake.calls[0]["url"]) != "https://game.example/telemetry":
			return [false, "wrong URL: " + str(fake.calls[0]["url"])]
		Facade.shutdown()
	return [true, "ok"]

func test_drop_statuses_400_405_415() -> Array:
	for code in [400, 405, 415]:
		var fake = FakeTransport.new()
		fake.default_code = code
		if _install(fake, null, "s_%d" % code) != OK:
			return [false, "install failed for %d" % code]
		var node = Facade.node()
		Facade.load_time("boot", 10)
		var before: int = node.queue.count()
		Facade.flush()
		if node.queue.count() != 0:
			return [false, "batch not dropped on %d: %d left" % [code, node.queue.count()]]
		if fake.calls.size() != 1:
			return [false, "expected 1 call for %d, got %d" % [code, fake.calls.size()]]
		if node.queue.total_dropped < before:
			return [false, "dropped batch not counted for %d" % code]
		Facade.shutdown()
	return [true, "ok"]

func test_429_retry_after_keeps_batch() -> Array:
	var clock := {"now": 1700000000000}
	var fake = FakeTransport.new()
	fake.responses.append({"code": 429, "retry_after": 4})
	if _install(fake, clock) != OK:
		return [false, "install failed"]
	var node = Facade.node()
	Facade.load_time("boot", 10)
	var queued: int = node.queue.count()
	Facade.flush()
	if fake.calls.size() != 1:
		return [false, "first send missing"]
	if node.queue.count() != queued:
		return [false, "batch not kept on 429: %d -> %d" % [queued, node.queue.count()]]
	Facade.flush()
	if fake.calls.size() != 1:
		return [false, "retried before Retry-After elapsed"]
	clock["now"] += 3900
	Facade.flush()
	if fake.calls.size() != 1:
		return [false, "retried too early after 3.9s"]
	clock["now"] += 200
	Facade.flush()
	if fake.calls.size() != 2:
		return [false, "not retried after Retry-After: %d calls" % fake.calls.size()]
	if node.queue.count() != 0:
		return [false, "queue not cleared after retry success"]
	return [true, "ok"]

func test_5xx_backoff_and_retry() -> Array:
	var clock := {"now": 1700000000000}
	var fake = FakeTransport.new()
	fake.default_code = 500
	if _install(fake, clock) != OK:
		return [false, "install failed"]
	var node = Facade.node()
	Facade.load_time("boot", 10)
	var queued: int = node.queue.count()
	Facade.flush()
	if fake.calls.size() != 1 or node.queue.count() != queued:
		return [false, "5xx did not keep batch: calls=%d q=%d" % [fake.calls.size(), node.queue.count()]]
	Facade.flush()
	if fake.calls.size() != 1:
		return [false, "retried immediately after 5xx"]
	clock["now"] += 2500
	Facade.flush()
	if fake.calls.size() != 2:
		return [false, "no retry after first backoff: %d" % fake.calls.size()]
	clock["now"] += 5000
	fake.default_code = 202
	Facade.flush()
	if fake.calls.size() != 3:
		return [false, "no retry after second backoff: %d" % fake.calls.size()]
	if node.queue.count() != 0:
		return [false, "queue not cleared after recovery"]
	if str(Facade.status()["last_error"]) != "":
		return [false, "last_error not reset on success"]
	return [true, "ok"]

func test_413_splits_once_then_succeeds() -> Array:
	var fake = FakeTransport.new()
	fake.responses.append({"code": 413})
	if _install(fake) != OK:
		return [false, "install failed"]
	var node = Facade.node()
	Facade.set_diagnostics(false)
	Facade.screen("lobby")
	Facade.screen("game")
	fake.calls.clear()
	Facade.flush()
	if fake.calls.size() != 3:
		return [false, "expected 1 split + 2 sends, got %d calls" % fake.calls.size()]
	var counts: Array = []
	for c in fake.calls:
		var body: Dictionary = _parse_body(str(c["body"]))
		counts.append(body.get("records", []).size())
	if counts != [2, 1, 1]:
		return [false, "split batch record counts = %s, want [2,1,1]" % str(counts)]
	if node.queue.count() != 0:
		return [false, "queue not empty after split sends"]
	return [true, "ok"]

func test_413_single_record_dropped() -> Array:
	var fake = FakeTransport.new()
	fake.default_code = 413
	if _install(fake) != OK:
		return [false, "install failed"]
	var node = Facade.node()
	Facade.set_diagnostics(false)
	Facade.screen("lobby")
	fake.calls.clear()
	Facade.flush()
	if fake.calls.size() != 1:
		return [false, "expected 1 attempt, got %d" % fake.calls.size()]
	if node.queue.count() != 0:
		return [false, "single oversize record not dropped"]
	if int(node.queue.dropped.get("too_large", 0)) < 1:
		return [false, "too_large drop not counted"]
	# No retry loop after drop.
	Facade.flush()
	if fake.calls.size() != 1:
		return [false, "dropped record was retried"]
	return [true, "ok"]

func test_batch_size_40_records_and_32k_body() -> Array:
	var fake = FakeTransport.new()
	if _install(fake) != OK:
		return [false, "install failed"]
	var node = Facade.node()
	Facade.set_diagnostics(false)
	for i in range(45):
		Facade.screen("lobby")
	if node.queue.count() != 45:
		return [false, "expected 45 queued, got %d" % node.queue.count()]
	fake.calls.clear()
	Facade.flush()
	if fake.calls.size() != 2:
		return [false, "expected 2 batches for 45 records, got %d" % fake.calls.size()]
	var sizes: Array = []
	for c in fake.calls:
		var text := str(c["body"])
		if text.to_utf8_buffer().size() > 32768:
			return [false, "batch body exceeds 32 KiB: %d" % text.to_utf8_buffer().size()]
		var body: Dictionary = _parse_body(text)
		var recs: Array = body.get("records", [])
		if recs.size() > 40:
			return [false, "batch has %d records > 40" % recs.size()]
		sizes.append(recs.size())
	if sizes != [40, 5]:
		return [false, "batch record counts = %s, want [40,5]" % str(sizes)]
	if node.queue.count() != 0:
		return [false, "queue not drained"]
	return [true, "ok"]
