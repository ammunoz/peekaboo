extends RefCounted

const Facade = preload("res://addons/peekaboo/live_ops.gd")
const LogSink = preload("res://addons/peekaboo/core/log_sink.gd")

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
	_dir = "user://peekaboo_test_node_%d" % Time.get_ticks_usec()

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

func _install(consent: Dictionary, fake, clock_state = null) -> int:
	var src := ProjectSettings.globalize_path("res://").path_join("../../examples/minimal-game/peekaboo.json").simplify_path()
	var f := FileAccess.open(src, FileAccess.READ)
	var doc = JSON.parse_string(f.get_as_text())
	f.close()
	doc["client"]["consent"] = consent
	DirAccess.make_dir_recursive_absolute(ProjectSettings.globalize_path(_dir))
	var mpath := _dir.path_join("peekaboo.json")
	var out := FileAccess.open(mpath, FileAccess.WRITE)
	out.store_string(JSON.stringify(doc))
	out.close()
	var opts := {
		"manifest_path": mpath,
		"endpoint": "https://game.example/",
		"game_version": "2.0.0",
		"storage_dir": _dir.path_join("store"),
		"transport_hook": fake,
	}
	if clock_state != null:
		opts["clock"] = func(): return int(clock_state["now"])
	return Facade.install_client(opts)

func _analytics_records(node) -> Array:
	var out: Array = []
	for e in node.queue.entries:
		if str(e.get("cls", "")) == "analytics":
			out.append(e["record"])
	return out

func _find_type(node, typ: String) -> Dictionary:
	for e in node.queue.entries:
		if str(e["record"].get("type", "")) == typ:
			return e["record"]
	return {}

func test_screen_funnel_declaration_validation() -> Array:
	var fake = FakeTransport.new()
	_install({"analytics": "opt_out", "diagnostics": "opt_out"}, fake)
	var node = Facade.node()
	if not node.screen("lobby"):
		return [false, "declared screen rejected"]
	if node.screen("credits"):
		return [false, "undeclared screen accepted"]
	if node.screen("lobby", {"previous": "menu"}) != true:
		return [false, "declared previous screen rejected"]
	if node.screen("lobby", {"previous": "credits"}):
		return [false, "undeclared previous accepted"]
	if node.screen("lobby", {"bogus": 1}):
		return [false, "undeclared extra prop accepted"]
	if not node.funnel("joined"):
		return [false, "declared funnel step rejected"]
	if node.funnel("nope"):
		return [false, "undeclared funnel step accepted"]
	if node.funnel("joined", {"extra": 1}):
		return [false, "undeclared funnel extra prop accepted"]
	# Custom events declared in the manifest with typed props only.
	if not node.client_event("game.powerup", {"kind": "speed"}):
		return [false, "declared custom event rejected"]
	if node.client_event("game.powerup", {"kind": "nope"}):
		return [false, "bad enum prop accepted"]
	if node.client_event("game.powerup", {"other": 1}):
		return [false, "undeclared custom prop accepted"]
	if node.client_event("game.unknown", {}):
		return [false, "undeclared custom event accepted"]
	var recs := _analytics_records(node)
	if recs.size() != 4:
		return [false, "expected 4 accepted analytics records, got %d" % recs.size()]
	var types: Array = []
	for r in recs:
		types.append(str(r["type"]))
	if not (types.has("screen_view") and types.has("funnel_step") and types.has("game.powerup")):
		return [false, "analytics record types wrong: %s" % str(types)]
	return [true, "ok"]

func test_context_and_server_id() -> Array:
	var fake = FakeTransport.new()
	_install({"analytics": "opt_out", "diagnostics": "opt_out"}, fake)
	var node = Facade.node()
	Facade.set_match_context("r_abc", "m_def", 3)
	Facade.set_server_id("prod")
	Facade.screen("game")
	var rec := _find_type(node, "screen_view")
	if rec.is_empty():
		return [false, "screen record missing"]
	var ctx: Dictionary = rec["context"]
	if ctx["room_id"] != "r_abc" or ctx["match_id"] != "m_def" or int(ctx["round"]) != 3:
		return [false, "match context not applied: " + str(ctx)]
	if rec["server_id"] != "prod":
		return [false, "server_id not applied: " + str(rec["server_id"])]
	if ctx["game_version"] != "2.0.0" or str(ctx["install_id"]).length() != 32 or str(ctx["app_run_id"]).length() != 32:
		return [false, "context identity fields wrong: " + str(ctx)]
	Facade.set_match_context("", "", -1)
	Facade.load_time("lobby", 12)
	var rec2 := _find_type(node, "load_time")
	if rec2["context"]["room_id"] != null or rec2["context"]["match_id"] != null or rec2["context"]["round"] != null:
		return [false, "empty context should be null: " + str(rec2["context"])]
	return [true, "ok"]

func test_redaction_scrubs_outgoing_messages() -> Array:
	var fake = FakeTransport.new()
	_install({"analytics": "opt_out", "diagnostics": "opt_out"}, fake)
	var node = Facade.node()
	Facade.redact("SECRET-TOKEN-42")
	Facade.connection_failed("login SECRET-TOKEN-42", "token=SECRET-TOKEN-42", 10)
	Facade.screen("lobby")
	# Plant the token directly into a queued record to prove serialisation scrubs too.
	Facade.load_time("SECRET-TOKEN-42", 5)
	var rec := _find_type(node, "connection_failed")
	if str(rec["data"]["reason"]).contains("SECRET-TOKEN-42") or str(rec["data"]["stage"]).contains("SECRET-TOKEN-42"):
		return [false, "redaction did not scrub queued record data: " + str(rec["data"])]
	if not str(rec["data"]["reason"]).contains("[redacted]"):
		return [false, "redaction marker missing"]
	Facade.flush()
	if fake.calls.is_empty():
		return [false, "nothing was sent"]
	for c in fake.calls:
		if str(c["body"]).contains("SECRET-TOKEN-42"):
			return [false, "outgoing batch leaked redacted token"]
	return [true, "ok"]

func test_error_capture_from_log_sink() -> Array:
	var fake = FakeTransport.new()
	var clock_state := {"now": 1700000000000}
	_install({"analytics": "opt_out", "diagnostics": "opt_out"}, fake, clock_state)
	var node = Facade.node()
	if not LogSink.is_active():
		return [false, "log sink not active on 4.5+"]
	Facade.breadcrumb("ui", "click", {"id": "play"})
	fake.default_code = 500
	LogSink._impl._log_error("_ready", "res://game.gd", 42, "E1", "boom happened", false, 0, ["frame0 res://game.gd"])
	node._process(0.016)
	var rec := _find_type(node, "error")
	if rec.is_empty():
		return [false, "error record not produced from log sink (owned=%s active=%s q=%d)" % [str(node._log_owned), str(LogSink.is_active()), node.queue.count()]]
	var data: Dictionary = rec["data"]
	if data["kind"] != "script_error" or data["message"] != "boom happened":
		return [false, "error fields wrong: " + str(data)]
	if int(data["line"]) != 42 or data["function"] != "_ready" or data["file"] != "res://game.gd":
		return [false, "error location wrong: " + str(data)]
	if typeof(data["stack"]) != TYPE_ARRAY or data["stack"].size() != 1:
		return [false, "stack missing: " + str(data["stack"])]
	if typeof(data["breadcrumbs"]) != TYPE_ARRAY or data["breadcrumbs"].size() != 1:
		return [false, "breadcrumbs not attached: " + str(data["breadcrumbs"])]
	if int(data["occurrences"]) != 1 or str(data["fingerprint"]).length() != 16:
		return [false, "occurrences/fingerprint wrong: " + str(data)]
	fake.default_code = 202
	clock_state["now"] += 10000
	Facade.flush()
	var found := false
	for c in fake.calls:
		if str(c["body"]).contains('"type":"error"') and str(c["body"]).contains("boom happened"):
			found = true
	if not found:
		return [false, "error record not sent"]
	return [true, "ok"]
