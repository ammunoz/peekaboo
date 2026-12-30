extends RefCounted

const Facade = preload("res://addons/peekaboo/live_ops.gd")
const Wire = preload("res://addons/peekaboo/core/wire.gd")

func before_each() -> void:
	Facade.shutdown()

func after_all() -> void:
	Facade.shutdown()

func _root() -> Window:
	return (Engine.get_main_loop() as SceneTree).root

func test_inert_without_config() -> Array:
	if not OS.get_environment("PEEKABOO_GAME_ID").is_empty() or not OS.get_environment("PEEKABOO_SERVER_ID").is_empty() or not OS.get_environment("PEEKABOO_AUTH_KEY_FILE").is_empty():
		return [true, "env config present; inert test skipped"]
	var err := Facade.install_server({})
	if err != OK:
		return [false, "install_server({}) returned %d" % err]
	var st := Facade.status()
	if st["configured"]:
		return [false, "unconfigured install reported configured=true"]
	if st["state"] != "unconfigured":
		return [false, "state %s != unconfigured" % str(st["state"])]
	# Every server helper must be a fast inert no-op with no queued data.
	var t0 := Time.get_ticks_msec()
	Facade.gauge("players.online", 1.0)
	Facade.event("game.powerup", {"kind": "speed"}, {"room_id": "r_1"})
	Facade.set_room("r_1", {"phase": "waiting"})
	Facade.clear_room("r_1")
	Facade.player_joined({"room_id": "r_1"}, "seat-1")
	Facade.player_departed({"room_id": "r_1"}, "seat-1", "left")
	var mid := Facade.start_match({"room_id": "r_1"}, {"planned_rounds": 2})
	Facade.end_match(mid, "completed", {"rounds_played": 2})
	Facade.start_round({"room_id": "r_1", "match_id": mid, "round": 0}, {"activity": "gather"})
	Facade.finish_round({"room_id": "r_1", "match_id": mid, "round": 0}, {"activity": "gather", "duration_ms": 100, "end_reason": "completed"})
	Facade.record_scores({"room_id": "r_1"}, {"activity": "gather", "rules_version": "gather-1", "results": [{"player_ref": "seat-1", "score": 3}]})
	Facade.player_round({"room_id": "r_1", "match_id": mid, "round": 0}, "seat-1", {"activity": "gather", "status": "active", "possible_ms": 100, "active_ms": 100, "actions": 3})
	Facade.complete_command("cmd_1", {"status": "ok"})
	if Facade.feedback_shown("post_match") != "":
		return [false, "feedback_shown without node returned an id"]
	if Facade.feedback("post_match", {"fun": 4}):
		return [false, "feedback without node returned true"]
	var rc := Facade.register_command("set_next", func(_c): return {"status": "ok"})
	if rc != OK:
		return [false, "register_command on installed server returned %d" % rc]
	Facade.flush()
	var elapsed := Time.get_ticks_msec() - t0
	if elapsed > 500:
		return [false, "inert calls took %d ms (blocking?)" % elapsed]
	st = Facade.status()
	if st["state"] != "unconfigured" or st["total_dropped"] != 0:
		return [false, "inert calls changed state or dropped: " + str(st)]
	if int(st["queued"]["core_events"]) != 0 or int(st["queued"]["custom_events"]) != 0:
		return [false, "inert calls queued entries"]
	if not str(mid).begins_with("m_") or not Wire.is_opaque_id(mid):
		return [false, "start_match did not return a valid match id: " + mid]
	return [true, "ok"]

func test_node_singleton_behaviour() -> Array:
	if Facade.node() != null:
		Facade.shutdown()
	var err := Facade.install_server({})
	if err != OK:
		return [false, "install_server failed: %d" % err]
	var n := Facade.node()
	if n == null:
		return [false, "node() is null after install"]
	if n.name != "LiveOps":
		return [false, "node name %s != LiveOps" % n.name]
	if String(n.get_path()) != "/root/LiveOps":
		return [false, "node path %s != /root/LiveOps" % String(n.get_path())]
	if _root().get_node_or_null("LiveOps") != n:
		return [false, "node not attached at /root/LiveOps"]
	if Facade.node() != n:
		return [false, "node() not stable across calls"]
	# Second install is a warned no-op.
	var err2 := Facade.install_server({"game_id": "example-game"})
	if err2 != ERR_ALREADY_IN_USE:
		return [false, "second install returned %d, want ERR_ALREADY_IN_USE" % err2]
	if Facade.node() != n:
		return [false, "second install replaced the node"]
	var installs := 0
	for child in _root().get_children():
		if child.name == "LiveOps":
			installs += 1
	if installs != 1:
		return [false, "expected exactly one LiveOps node at /root, found %d" % installs]
	Facade.shutdown()
	if Facade.node() != null:
		return [false, "node() not null after shutdown"]
	if _root().get_node_or_null("LiveOps") != null:
		return [false, "node still at /root/LiveOps after shutdown"]
	return [true, "ok"]

func test_inert_client_and_helpers() -> Array:
	Facade.shutdown()
	if Facade.install_client({}) != OK:
		return [false, "install_client({}) failed"]
	if Facade.status()["configured"]:
		return [false, "unconfigured client reported configured=true"]
	var t0 := Time.get_ticks_msec()
	Facade.set_diagnostics(true)
	Facade.set_diagnostics(false)
	Facade.set_analytics(false)
	Facade.screen("menu", {"x": 1})
	Facade.funnel("opened")
	Facade.connection_failed("connect", "refused", 10)
	Facade.disconnected("quit", "player")
	Facade.load_time("boot", 20)
	Facade.breadcrumb("ui", "click", {"id": "play"})
	Facade.set_match_context("r_1", "m_1", 0)
	Facade.set_server_id("client")
	Facade.redact("secret")
	Facade.event("game.powerup", {"kind": "speed"})
	if Facade.feedback_shown("post_match") != "":
		return [false, "unconfigured client feedback_shown returned an id"]
	if Facade.feedback("post_match", {"fun": 4}):
		return [false, "unconfigured client feedback returned true"]
	Facade.flush()
	Facade.forget_this_device()
	if Time.get_ticks_msec() - t0 > 500:
		return [false, "client helpers blocked"]
	# No node at all: everything is a silent no-op.
	Facade.shutdown()
	Facade.gauge("x", 1.0)
	Facade.flush()
	Facade.set_diagnostics(true)
	if Facade.feedback_shown("post_match") != "" or Facade.feedback("post_match", {"fun": 4}):
		return [false, "feedback without install returned a value"]
	if not Facade.start_match().begins_with("m_"):
		return [false, "start_match without node did not return an id"]
	if Facade.register_command("x", func(_c): return {}) != ERR_UNAVAILABLE:
		return [false, "register_command without install did not return ERR_UNAVAILABLE"]
	if not Facade.status()["queued"].is_empty():
		return [false, "status without node has queued data"]
	return [true, "ok"]

func test_configured_server_without_service_never_blocks() -> Array:
	Facade.shutdown()
	var key_path := "user://peekaboo_test_key.json"
	var kf := FileAccess.open(key_path, FileAccess.WRITE)
	if kf == null:
		return [false, "cannot write temp key file"]
	kf.store_string('{"key_id":"k1","secret":"AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8"}')
	kf.close()
	var manifest_path := ProjectSettings.globalize_path("res://").path_join("../../examples/minimal-game/peekaboo.json").simplify_path()
	var err := Facade.install_server({
		"url": "ws://127.0.0.1:1/v1/server",
		"game_id": "minimal-game",
		"server_id": "prod",
		"key_file": key_path,
		"manifest_path": manifest_path,
		"capture_errors": true,
	})
	if err != OK:
		return [false, "configured install failed: %d" % err]
	var st := Facade.status()
	if not st["configured"]:
		return [false, "valid config not marked configured: " + str(st)]
	var n := Facade.node()
	var t0 := Time.get_ticks_msec()
	# Calls before ready are counted no-ops, never blocking or queueing.
	Facade.gauge("rooms.open", 2.0)
	Facade.set_room("r_abc", {"phase": "waiting"})
	var mid := Facade.start_match({"room_id": "r_abc"}, {})
	Facade.end_match(mid, "completed", {})
	Facade.flush()
	# Drive a few frames; connection goes connecting -> backoff without crashing.
	for i in range(8):
		n._process(0.016)
	var elapsed := Time.get_ticks_msec() - t0
	if elapsed > 500:
		return [false, "configured calls/process took %d ms" % elapsed]
	st = Facade.status()
	if st["state"] != "backoff" and st["state"] != "connecting" and st["state"] != "disconnected":
		return [false, "unexpected state with no service: " + str(st["state"])]
	if int(st["noops"].get("gauges", 0)) < 1 or int(st["noops"].get("rooms", 0)) < 1 or int(st["noops"].get("matches", 0)) < 1:
		return [false, "pre-ready capability calls not counted no-ops: " + str(st["noops"])]
	if int(st["queued"]["core_events"]) != 0 or st["total_dropped"] != 0:
		return [false, "pre-ready calls leaked into queues: " + str(st)]
	Facade.shutdown()
	DirAccess.remove_absolute(ProjectSettings.globalize_path(key_path))
	return [true, "ok"]

func test_log_sink_graceful() -> Array:
	var LogSink = load("res://addons/peekaboo/core/log_sink.gd")
	var info := Engine.get_version_info()
	var is_45 := int(info["major"]) > 4 or (int(info["major"]) == 4 and int(info["minor"]) >= 5)
	LogSink.uninstall()
	if not is_45:
		if LogSink.install():
			return [false, "log sink installed below Godot 4.5"]
		if LogSink.is_active():
			return [false, "log sink active below 4.5"]
		return [true, "ok"]
	if not LogSink.install():
		return [false, "log sink failed to install on 4.5+"]
	if not LogSink.is_active():
		return [false, "log sink not active after install"]
	var impl = LogSink._impl
	impl._log_error("f", "res://x.gd", 12, "E1", "boom", false, 0, [])
	var errs: Array = LogSink.poll_errors(8)
	if errs.size() != 1 or errs[0]["message"] != "boom" or int(errs[0]["line"]) != 12 or errs[0]["function"] != "f":
		return [false, "log sink error entry wrong: " + str(errs)]
	LogSink.uninstall()
	if LogSink.is_active():
		return [false, "log sink still active after uninstall"]
	LogSink.clear()
	return [true, "ok"]

func test_install_server_with_missing_key_stays_inert() -> Array:
	Facade.shutdown()
	Facade.install_server({"game_id": "example-game", "server_id": "prod", "key_file": "/nonexistent/key.json"})
	var st := Facade.status()
	if st["configured"]:
		return [false, "missing key file still configured"]
	if st["state"] != "unconfigured":
		return [false, "state %s != unconfigured" % str(st["state"])]
	Facade.shutdown()
	return [true, "ok"]
