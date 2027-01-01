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
	_dir = "user://peekaboo_test_consent_%d" % Time.get_ticks_usec()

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

func _manifest(consent: Dictionary) -> String:
	var src := ProjectSettings.globalize_path("res://").path_join("../../examples/minimal-game/peekaboo.json").simplify_path()
	var f := FileAccess.open(src, FileAccess.READ)
	var doc = JSON.parse_string(f.get_as_text())
	f.close()
	doc["client"]["consent"] = consent
	DirAccess.make_dir_recursive_absolute(ProjectSettings.globalize_path(_dir))
	var path := _dir.path_join("peekaboo.json")
	var out := FileAccess.open(path, FileAccess.WRITE)
	out.store_string(JSON.stringify(doc))
	out.close()
	return path

func _install(consent: Dictionary, fake, clock_state = null, subdir := "store", snapshot_hook = null) -> int:
	var opts := {
		"manifest_path": _manifest(consent),
		"endpoint": "https://game.example",
		"game_version": "1.0.0",
		"storage_dir": _dir.path_join(subdir),
		"transport_hook": fake,
	}
	if clock_state != null:
		opts["clock"] = func(): return int(clock_state["now"])
	if snapshot_hook != null:
		opts["device_snapshot_hook"] = snapshot_hook
	return Facade.install_client(opts)

func _has_type(node, typ: String) -> bool:
	for e in node.queue.entries:
		if str(e["record"].get("type", "")) == typ:
			return true
	return false

func _find_record(node, typ: String) -> Dictionary:
	var recs := _records_of_type(node, typ)
	return recs[0] if not recs.is_empty() else {}

func _records_of_type(node, typ: String) -> Array:
	var out: Array = []
	for e in node.queue.entries:
		if str(e["record"].get("type", "")) == typ:
			out.append(e["record"])
	return out

func test_opt_in_defaults_disable_until_enabled() -> Array:
	var fake = FakeTransport.new()
	if _install({"analytics": "opt_in", "diagnostics": "opt_in"}, fake) != OK:
		return [false, "install failed"]
	var st: Dictionary = Facade.status()
	if not st["configured"]:
		return [false, "not configured"]
	if st["consent"]["diagnostics"] or st["consent"]["analytics"]:
		return [false, "opt_in defaults should be disabled: " + str(st["consent"])]
	var node = Facade.node()
	if node.queue.count() != 0:
		return [false, "queued telemetry while both opt_in classes disabled"]
	Facade.screen("lobby")
	if node.queue.count() != 0:
		return [false, "screen queued under disabled analytics"]
	Facade.set_diagnostics(true)
	if node.queue.count_class("diagnostics") < 1 or not _has_type(node, "run_start"):
		return [false, "enabling diagnostics did not queue run_start"]
	Facade.screen("lobby")
	if node.queue.count_class("analytics") != 0:
		return [false, "analytics queued while still disabled"]
	Facade.set_analytics(true)
	Facade.screen("lobby")
	if node.queue.count_class("analytics") != 1:
		return [false, "screen not queued after enabling analytics"]
	Facade.set_analytics(false)
	if node.queue.count_class("analytics") != 0:
		return [false, "disabling analytics did not purge analytics records"]
	if node.queue.count_class("diagnostics") == 0:
		return [false, "disabling analytics purged diagnostics too"]
	Facade.set_diagnostics(false)
	if node.queue.count_class("diagnostics") != 0 or node.queue.count() != 0:
		return [false, "disabling diagnostics did not purge diagnostics records"]
	Facade.set_analytics(true)
	Facade.screen("lobby")
	if node.queue.count_class("analytics") != 1:
		return [false, "analytics not queued after re-enable"]
	return [true, "ok"]

func test_opt_out_defaults_enabled() -> Array:
	var fake = FakeTransport.new()
	if _install({"analytics": "opt_out", "diagnostics": "opt_out"}, fake) != OK:
		return [false, "install failed"]
	var st: Dictionary = Facade.status()
	if not st["consent"]["diagnostics"] or not st["consent"]["analytics"]:
		return [false, "opt_out defaults should be enabled: " + str(st["consent"])]
	var node = Facade.node()
	if not _has_type(node, "run_start") or not _has_type(node, "device_info") or not _has_type(node, "device_snapshot"):
		return [false, "startup diagnostics not queued (queue=%s)" % str(node.queue.class_counts())]
	Facade.screen("lobby")
	if node.queue.count_class("analytics") != 1:
		return [false, "analytics not queued under opt_out default"]
	Facade.set_diagnostics(false)
	if node.queue.count_class("diagnostics") != 0:
		return [false, "diagnostics not purged on opt-out"]
	if node.queue.count_class("analytics") != 1:
		return [false, "analytics purged when only diagnostics disabled"]
	# Breadcrumb still works (buffered locally, not a queued record).
	Facade.breadcrumb("ui", "click", {"id": "play"})
	if node.queue.count_class("diagnostics") != 0:
		return [false, "breadcrumb queued a diagnostics record"]
	return [true, "ok"]

func test_stored_choice_wins_and_first_run() -> Array:
	var fake = FakeTransport.new()
	_install({"analytics": "opt_out", "diagnostics": "opt_out"}, fake)
	var node = Facade.node()
	if not Facade.first_run_needed():
		return [false, "first_run_needed false before any stored choice"]
	Facade.submit_first_run_consent(false, false)
	if Facade.first_run_needed():
		return [false, "first_run_needed true after submit"]
	if node.queue.count() != 0:
		return [false, "queue not purged after declining consent"]
	if Facade.status()["consent"]["diagnostics"] or Facade.status()["consent"]["analytics"]:
		return [false, "declined consent still enabled"]
	Facade.shutdown()
	# Reinstall over the same storage: stored player choice wins over opt_out default.
	var fake2 = FakeTransport.new()
	_install({"analytics": "opt_out", "diagnostics": "opt_out"}, fake2)
	var st: Dictionary = Facade.status()
	if st["consent"]["diagnostics"] or st["consent"]["analytics"]:
		return [false, "stored decline did not win after reload: " + str(st["consent"])]
	if Facade.first_run_needed():
		return [false, "first_run_needed true after reload"]
	if Facade.node().queue.count() != 0:
		return [false, "telemetry queued despite stored decline"]
	return [true, "ok"]

func test_identity_persistence_and_forget() -> Array:
	var fake = FakeTransport.new()
	_install({"analytics": "opt_out", "diagnostics": "opt_out"}, fake)
	var node = Facade.node()
	var id1: String = str(Facade.status()["install_id"])
	if id1.length() != 32:
		return [false, "install_id not 32 hex: %s" % id1]
	Facade.shutdown()
	var fake2 = FakeTransport.new()
	_install({"analytics": "opt_out", "diagnostics": "opt_out"}, fake2)
	if str(Facade.status()["install_id"]) != id1:
		return [false, "install_id not persisted across launches"]
	node = Facade.node()
	Facade.screen("lobby")
	if node.queue.count() == 0:
		return [false, "expected queued records before forget"]
	Facade.forget_this_device()
	var id2: String = str(Facade.status()["install_id"])
	if id2 == id1 or id2.length() != 32:
		return [false, "install_id not regenerated on forget"]
	if node.queue.count() != 0:
		return [false, "queue not cleared on forget"]
	var found_delete := false
	for c in fake2.calls:
		if str(c["body"]).contains('"op":"delete_install"') and str(c["body"]).contains(id1):
			found_delete = true
	if not found_delete:
		return [false, "delete_install with old install_id not sent"]
	Facade.shutdown()
	var fake3 = FakeTransport.new()
	_install({"analytics": "opt_out", "diagnostics": "opt_out"}, fake3)
	if str(Facade.status()["install_id"]) != id2:
		return [false, "new install_id not persisted"]
	# Forced storage dir cleanup of delete.pending check.
	if FileAccess.file_exists(_dir.path_join("store").path_join("delete.pending")):
		var pf := FileAccess.open(_dir.path_join("store").path_join("delete.pending"), FileAccess.READ)
		var parsed = JSON.parse_string(pf.get_as_text())
		pf.close()
		if typeof(parsed) == TYPE_DICTIONARY and parsed.get("install_ids", []).size() > 0:
			return [false, "delete.pending not cleared after 202"]
	return [true, "ok"]

func test_delete_retries_independently() -> Array:
	var clock_state := {"now": 1700000000000}
	var fake = FakeTransport.new()
	fake.default_code = 500
	_install({"analytics": "opt_out", "diagnostics": "opt_out"}, fake, clock_state)
	Facade.forget_this_device()
	if fake.calls.size() != 1:
		return [false, "expected one delete attempt, got %d" % fake.calls.size()]
	var pending_path := _dir.path_join("store").path_join("delete.pending")
	if not FileAccess.file_exists(pending_path):
		return [false, "delete.pending missing after failed delete"]
	# Immediate retry is backed off.
	fake.default_code = 202
	Facade.flush()
	if fake.calls.size() != 1:
		return [false, "delete retried before backoff elapsed"]
	clock_state["now"] += 10000
	Facade.flush()
	if fake.calls.size() != 2:
		return [false, "delete not retried after backoff: %d" % fake.calls.size()]
	var f := FileAccess.open(pending_path, FileAccess.READ)
	var parsed = JSON.parse_string(f.get_as_text())
	f.close()
	if typeof(parsed) != TYPE_DICTIONARY or parsed.get("install_ids", []).size() != 0:
		return [false, "delete.pending not cleared after retry success"]
	return [true, "ok"]

func test_unclean_exit_with_injected_state() -> Array:
	var fake = FakeTransport.new()
	_install({"analytics": "opt_out", "diagnostics": "opt_out"}, fake)
	Facade.shutdown()
	var store_dir := _dir.path_join("store")
	var old_run := "1234567890abcdef1234567890abcdef"
	var session_path := store_dir.path_join("session.json")
	var sf := FileAccess.open(session_path, FileAccess.WRITE)
	sf.store_string(JSON.stringify({
		"app_run_id": old_run,
		"clean": false,
		"last_screen": "game",
		"breadcrumbs": [{"kind": "ui", "name": "click", "data": {"id": "play"}}],
	}))
	sf.close()
	var fake2 = FakeTransport.new()
	_install({"analytics": "opt_out", "diagnostics": "opt_out"}, fake2)
	var node = Facade.node()
	var rec: Dictionary = _find_record(node, "unclean_exit")
	if rec.is_empty():
		return [false, "unclean_exit not queued on startup after unclean session"]
	var data: Dictionary = rec["data"]
	if str(data["previous_app_run_id"]) != old_run:
		return [false, "wrong previous_app_run_id: " + str(data["previous_app_run_id"])]
	if str(data["last_screen"]) != "game":
		return [false, "last_screen not carried: " + str(data["last_screen"])]
	if typeof(data["breadcrumbs"]) != TYPE_ARRAY or data["breadcrumbs"].size() != 1:
		return [false, "breadcrumbs not carried"]
	if str(rec["context"]["app_run_id"]) == old_run:
		return [false, "unclean_exit context should use the new app_run_id"]
	if node.queue.class_counts()["diagnostics"] < 1:
		return [false, "unclean_exit not classified diagnostics"]

	# Diagnostics disabled at startup: no unclean_exit queued.
	Facade.shutdown()
	# Overwrite session unclean again; stored consent diagnostics=false.
	_install({"analytics": "opt_out", "diagnostics": "opt_out"}, FakeTransport.new())
	Facade.set_diagnostics(false)
	Facade.shutdown()
	var sf2 := FileAccess.open(session_path, FileAccess.WRITE)
	sf2.store_string(JSON.stringify({"app_run_id": old_run, "clean": false, "last_screen": "menu", "breadcrumbs": []}))
	sf2.close()
	_install({"analytics": "opt_out", "diagnostics": "opt_out"}, FakeTransport.new())
	if _has_type(Facade.node(), "unclean_exit"):
		return [false, "unclean_exit queued while diagnostics disabled"]
	return [true, "ok"]

func test_clean_close_marker_prevents_unclean_exit() -> Array:
	var fake = FakeTransport.new()
	_install({"analytics": "opt_out", "diagnostics": "opt_out"}, fake)
	var node = Facade.node()
	node.notification(Node.NOTIFICATION_WM_CLOSE_REQUEST)
	var sess_path := _dir.path_join("store").path_join("session.json")
	var f := FileAccess.open(sess_path, FileAccess.READ)
	var sess = JSON.parse_string(f.get_as_text())
	f.close()
	if typeof(sess) != TYPE_DICTIONARY or not bool(sess.get("clean", false)):
		return [false, "session not marked clean on close request"]
	var found_end := false
	for e in node.queue.entries:
		if str(e["record"].get("type", "")) == "run_end" and str(e["record"]["data"].get("reason", "")) == "quit":
			found_end = true
	for c in fake.calls:
		if str(c["body"]).contains('"type":"run_end"') and str(c["body"]).contains('"reason":"quit"'):
			found_end = true
	if not found_end:
		return [false, "run_end(quit) not queued or sent on close request"]
	Facade.shutdown()
	var fake2 = FakeTransport.new()
	_install({"analytics": "opt_out", "diagnostics": "opt_out"}, fake2)
	if _has_type(Facade.node(), "unclean_exit"):
		return [false, "unclean_exit queued after clean close marker"]
	return [true, "ok"]


func test_device_snapshot_once_per_run() -> Array:
	var calls := {"n": 0}
	var hook := func():
		calls["n"] += 1
		return {
			"os_version": "14.2",
			"gpu_name": "Test GPU",
			"gpu_type": "discrete",
			"ram_bucket": "8-16GB",
			"cpu_cores": 8,
		}
	var fake = FakeTransport.new()
	if _install({"analytics": "opt_out", "diagnostics": "opt_out"}, fake, null, "store", hook) != OK:
		return [false, "install failed"]
	var node = Facade.node()
	var recs := _records_of_type(node, "device_snapshot")
	if recs.size() != 1:
		return [false, "expected one snapshot on startup, got %d" % recs.size()]
	var data: Dictionary = recs[0]["data"]
	if str(data.get("os_version", "")) != "14.2" or str(data.get("gpu_name", "")) != "Test GPU":
		return [false, "snapshot data wrong: " + str(data)]
	if int(data.get("cpu_cores", 0)) != 8 or str(data.get("gpu_type", "")) != "discrete":
		return [false, "snapshot fields wrong: " + str(data)]
	Facade.set_diagnostics(true)
	if _records_of_type(node, "device_snapshot").size() != 1 or int(calls["n"]) != 1:
		return [false, "snapshot sent twice while diagnostics stayed on (calls=%d)" % int(calls["n"])]
	Facade.set_diagnostics(false)
	if _records_of_type(node, "device_snapshot").size() != 0:
		return [false, "disabling diagnostics did not purge snapshot"]
	Facade.set_diagnostics(true)
	if _records_of_type(node, "device_snapshot").size() != 1 or int(calls["n"]) != 2:
		return [false, "re-enabling diagnostics did not send a fresh snapshot"]
	Facade.forget_this_device()
	if _records_of_type(node, "device_snapshot").size() != 0:
		return [false, "snapshot survived forget_this_device"]
	if int(calls["n"]) != 2:
		return [false, "forget_this_device sent a snapshot immediately"]
	Facade.shutdown()
	var fake2 = FakeTransport.new()
	var hook2 := func():
		calls["n"] += 1
		return {"os_version": "14.2"}
	if _install({"analytics": "opt_out", "diagnostics": "opt_out"}, fake2, null, "store", hook2) != OK:
		return [false, "second install failed"]
	var node2 = Facade.node()
	if _records_of_type(node2, "device_snapshot").size() != 1:
		return [false, "snapshot not sent on the next app run"]
	return [true, "ok"]

func test_device_snapshot_requires_diagnostics() -> Array:
	var calls := {"n": 0}
	var hook := func():
		calls["n"] += 1
		return {"os_version": "14.2", "gpu_name": "Test GPU"}
	var fake = FakeTransport.new()
	if _install({"analytics": "opt_in", "diagnostics": "opt_in"}, fake, null, "store", hook) != OK:
		return [false, "install failed"]
	var node = Facade.node()
	if not _records_of_type(node, "device_snapshot").is_empty() or int(calls["n"]) != 0:
		return [false, "snapshot collected or queued with diagnostics off"]
	Facade.set_diagnostics(true)
	if _records_of_type(node, "device_snapshot").size() != 1 or int(calls["n"]) != 1:
		return [false, "snapshot not sent when diagnostics was enabled"]
	return [true, "ok"]

func test_device_snapshot_omits_empty_values() -> Array:
	var hook := func():
		return {
			"os_version": "",
			"device_model": "GenericDevice",
			"cpu_name": "   ",
			"cpu_cores": 0,
			"ram_bucket": "8-16GB",
			"gpu_name": "Test GPU",
			"gpu_vendor": "",
			"gpu_type": "integrated",
			"graphics_api": "vulkan",
			"graphics_api_version": "",
			"renderer": "mobile",
			"vsync": "enabled",
			"screen_w": -1,
			"screen_h": 1920,
			"screen_scale": 0.0,
			"screen_dpi": 0,
			"refresh_hz": -1,
			"window_w": 0,
			"window_h": 1080,
			"bogus": "drop me",
		}
	var fake = FakeTransport.new()
	if _install({"analytics": "opt_out", "diagnostics": "opt_out"}, fake, null, "store", hook) != OK:
		return [false, "install failed"]
	var node = Facade.node()
	var rec := _find_record(node, "device_snapshot")
	if rec.is_empty():
		return [false, "device_snapshot not queued"]
	var data: Dictionary = rec["data"]
	var omitted := [
		"os_version", "device_model", "cpu_name", "cpu_cores", "gpu_vendor",
		"graphics_api_version", "screen_w", "screen_scale", "screen_dpi",
		"refresh_hz", "window_w", "bogus",
	]
	for key in omitted:
		if data.has(key):
			return [false, "empty/negative value not omitted for %s: %s" % [key, str(data)]]
	if str(data.get("ram_bucket", "")) != "8-16GB" or str(data.get("gpu_name", "")) != "Test GPU":
		return [false, "valid strings missing: " + str(data)]
	if str(data.get("gpu_type", "")) != "integrated" or str(data.get("renderer", "")) != "mobile" or str(data.get("vsync", "")) != "enabled":
		return [false, "valid enums missing: " + str(data)]
	if int(data.get("screen_h", 0)) != 1920 or int(data.get("window_h", 0)) != 1080:
		return [false, "positive ints missing: " + str(data)]
	return [true, "ok"]
