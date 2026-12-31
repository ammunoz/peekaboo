extends RefCounted

const Facade = preload("res://addons/peekaboo/live_ops.gd")
const LogSink = preload("res://addons/peekaboo/core/log_sink.gd")
const Queue = preload("res://addons/peekaboo/client/queue.gd")

class FakeTransport:
	var calls: Array = []
	var responses: Array = []
	var default_code := 202

	func deliver(url: String, body: String, callback: Callable) -> void:
		calls.append({"url": url, "body": body})
		var code := default_code
		var retry := 0
		var text := ""
		if not responses.is_empty():
			var r = responses.pop_front()
			code = int(r.get("code", default_code))
			retry = int(r.get("retry_after", 0))
			text = str(r.get("text", ""))
		callback.call(code, retry, text)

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

func _install(consent: Dictionary, fake, clock_state = null, feedback_forms: Array = []) -> int:
	var src := ProjectSettings.globalize_path("res://").path_join("../../examples/minimal-game/peekaboo.json").simplify_path()
	var f := FileAccess.open(src, FileAccess.READ)
	var doc = JSON.parse_string(f.get_as_text())
	f.close()
	doc["client"]["consent"] = consent
	if not feedback_forms.is_empty():
		doc["feedback"] = feedback_forms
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

func _all_type(node, typ: String) -> Array:
	var out: Array = []
	for e in node.queue.entries:
		if str(e["record"].get("type", "")) == typ:
			out.append(e["record"])
	return out

func _feedback_forms() -> Array:
	var full := [
		{"key": "fun", "type": "int", "min": 1, "max": 5},
		{"key": "length", "type": "enum", "values": ["short", "right", "long"]},
		{"key": "again", "type": "bool"},
		{"key": "fair", "type": "float", "min": 0, "max": 10},
		{"key": "comment", "type": "string", "max_len": 1000},
	]
	var short_qs := [{"key": "comment", "type": "string", "max_len": 10}]
	var anon_qs := [
		{"key": "fun", "type": "int", "min": 1, "max": 5},
		{"key": "comment", "type": "string", "max_len": 1000},
	]
	return [
		{"id": "post_match", "version": 1, "questions": short_qs},
		{"id": "post_match", "version": 2, "questions": full},
		{"id": "short", "version": 1, "questions": short_qs},
		{"id": "anon", "version": 1, "anonymous": true, "questions": anon_qs},
	]

func _has_record_with_answer(node, key: String, value: String) -> bool:
	for rec in _all_type(node, "feedback.submitted"):
		var answers = rec.get("data", {}).get("answers", {})
		if typeof(answers) == TYPE_DICTIONARY and str(answers.get(key, "")) == value:
			return true
	return false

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


func test_feedback_client_submission_consent_and_long_comment() -> Array:
	var fake = FakeTransport.new()
	_install({"analytics": "opt_in", "diagnostics": "opt_in"}, fake, null, _feedback_forms())
	var node = Facade.node()
	# Analytics is off; submissions still queue, shown is refused.
	if not Facade.feedback("post_match", {"fun": 4, "comment": "great"}):
		return [false, "feedback rejected with analytics off"]
	if Facade.feedback_shown("post_match") != "":
		return [false, "feedback_shown returned an id without analytics consent"]
	if Facade.feedback("post_match", {"fun": 99}):
		return [false, "out-of-range answer accepted"]
	if Facade.feedback("post_match", {"bogus": 1}):
		return [false, "undeclared question accepted"]
	if Facade.feedback("nope", {"fun": 4}):
		return [false, "undeclared form accepted"]
	var sub := _find_type(node, "feedback.submitted")
	if sub.is_empty():
		return [false, "feedback.submitted not queued"]
	if sub["data"]["form"] != "post_match" or int(sub["data"]["version"]) != 2:
		return [false, "highest form version not chosen: " + str(sub["data"])]
	if int(sub["data"]["answers"]["fun"]) != 4 or sub["data"]["answers"]["comment"] != "great":
		return [false, "answers not stored: " + str(sub["data"]["answers"])]
	if sub["data"].has("submission_id"):
		return [false, "HTTP client record must not carry submission_id"]
	if str(sub["context"]["install_id"]).length() != 32:
		return [false, "real install_id missing"]
	if int(Facade.status()["queued"].get("feedback", -1)) != 1:
		return [false, "status queued feedback count wrong: " + str(Facade.status()["queued"])]
	# With analytics on, feedback_shown queues and returns its prompt id.
	Facade.set_analytics(true)
	var pid := Facade.feedback_shown("post_match", {"activity": "gather"})
	if pid.length() != 32 or not pid.to_lower() == pid:
		return [false, "feedback_shown returned bad prompt id: " + pid]
	var shown := _find_type(node, "feedback.shown")
	if shown.is_empty() or shown["data"]["prompt_id"] != pid or shown["data"]["form"] != "post_match" or int(shown["data"]["version"]) != 2:
		return [false, "feedback.shown record wrong: " + str(shown)]
	if shown["data"]["activity"] != "gather":
		return [false, "feedback.shown activity missing"]
	# Withdrawing analytics purges unsent shown records, not submitted ones.
	Facade.set_analytics(false)
	if not _find_type(node, "feedback.shown").is_empty():
		return [false, "feedback.shown survived analytics withdrawal"]
	if _find_type(node, "feedback.submitted").is_empty():
		return [false, "feedback.submitted purged with analytics"]
	Facade.set_diagnostics(false)
	if _find_type(node, "feedback.submitted").is_empty():
		return [false, "feedback.submitted purged with diagnostics"]
	# A 1000-code-point multi-byte comment survives queue, save and load.
	var long_comment := String.chr(0x1F600).repeat(1000)
	if not Facade.feedback("post_match", {"comment": long_comment}, {"prompt_id": pid}):
		return [false, "long multi-byte comment rejected"]
	if not _has_record_with_answer(node, "comment", long_comment):
		return [false, "long comment mutated in queue"]
	var path := _dir.path_join("feedback_queue.json")
	if not node.queue.save(path):
		return [false, "queue save failed"]
	var q2 = Queue.new()
	if not q2.load(path):
		return [false, "queue load failed"]
	var found := false
	for e in q2.entries:
		var rec: Dictionary = e.get("record", {})
		if str(rec.get("type", "")) != "feedback.submitted":
			continue
		var answers = rec.get("data", {}).get("answers", {})
		if typeof(answers) == TYPE_DICTIONARY and str(answers.get("comment", "")) == long_comment:
			found = true
			break
	if not found:
		return [false, "long comment did not survive save and load"]
	return [true, "ok"]

func test_feedback_client_redaction_and_anonymous() -> Array:
	var fake = FakeTransport.new()
	_install({"analytics": "opt_out", "diagnostics": "opt_out"}, fake, null, _feedback_forms())
	var node = Facade.node()
	Facade.redact("abc")
	if not Facade.feedback("short", {"comment": "abcdef"}):
		return [false, "short comment rejected"]
	var rec := _find_type(node, "feedback.submitted")
	var comment := str(rec["data"]["answers"]["comment"])
	if comment.length() > 10:
		return [false, "redacted comment exceeded max_len: %s (%d)" % [comment, comment.length()]]
	if comment != "[redacted]":
		return [false, "redacted comment wrong: " + comment]
	# Anonymous submitted and shown records get fresh ids and no match context.
	Facade.set_match_context("r_abc", "m_0123456789abcdef", 2)
	var real_install := str(node.install_id)
	var real_run := str(node.app_run_id)
	if not Facade.feedback("anon", {"fun": 3, "comment": "hidden"}):
		return [false, "anonymous feedback rejected"]
	var pid := Facade.feedback_shown("anon")
	if pid == "":
		return [false, "anonymous feedback_shown refused"]
	var anon_sub := {}
	for r in _all_type(node, "feedback.submitted"):
		if str(r["data"]["form"]) == "anon":
			anon_sub = r
			break
	var anon_shown := {}
	for r in _all_type(node, "feedback.shown"):
		if str(r["data"]["form"]) == "anon":
			anon_shown = r
			break
	if anon_sub.is_empty() or anon_shown.is_empty():
		return [false, "anonymous records missing"]
	var sub_ctx: Dictionary = anon_sub["context"]
	var shown_ctx: Dictionary = anon_shown["context"]
	for ctx in [sub_ctx, shown_ctx]:
		if str(ctx["install_id"]).length() != 32 or str(ctx["app_run_id"]).length() != 32:
			return [false, "anonymous ids missing: " + str(ctx)]
		if str(ctx["install_id"]) == real_install or str(ctx["app_run_id"]) == real_run:
			return [false, "anonymous record reused real ids: " + str(ctx)]
		if ctx["room_id"] != null or ctx["match_id"] != null or ctx["round"] != null:
			return [false, "anonymous record kept match context: " + str(ctx)]
	if sub_ctx["install_id"] == shown_ctx["install_id"] or sub_ctx["app_run_id"] == shown_ctx["app_run_id"]:
		return [false, "anonymous records shared ids"]
	# Other records and node identity are unaffected.
	if str(node.install_id) != real_install or str(node.app_run_id) != real_run:
		return [false, "anonymous submission changed node ids"]
	if not Facade.feedback("post_match", {"fun": 5}):
		return [false, "normal feedback after anonymous rejected"]
	var normal := {}
	for r in _all_type(node, "feedback.submitted"):
		if str(r["data"]["form"]) == "post_match":
			normal = r
	if normal.is_empty() or str(normal["context"]["install_id"]) != real_install or normal["context"]["room_id"] != "r_abc":
		return [false, "normal record context changed by anonymous form: " + str(normal)]
	return [true, "ok"]

func test_redaction_replaces_longer_values_first_and_json_escaped() -> Array:
	var fake = FakeTransport.new()
	_install({"analytics": "opt_out", "diagnostics": "opt_out"}, fake)
	var node = Facade.node()
	Facade.redact("abc")
	Facade.redact("abcdef")
	Facade.connection_failed("abcdef", "abc", 1)
	var rec := _find_type(node, "connection_failed")
	if str(rec["data"]["stage"]) != "[redacted]" or str(rec["data"]["reason"]) != "[redacted]":
		return [false, "longer value not replaced first: " + str(rec["data"])]
	# A value containing JSON-escaped characters is caught in-structure and in
	# the queued body text when redacted after queueing.
	Facade.redact("raw\"queued\nsecret")
	node.queue.push({
		"record_id": "r_raw",
		"type": "load_time",
		"time": 1,
		"game_id": "minimal-game",
		"server_id": "client",
		"context": {},
		"data": {"stage": "raw\"queued\nsecret", "ms": 1},
	}, "diagnostics")
	Facade.flush()
	for c in fake.calls:
		var body := str(c["body"])
		if body.contains("raw\"queued") or body.contains("raw\\\"queued"):
			return [false, "escaped secret leaked in body: " + body]
		if typeof(JSON.parse_string(body)) != TYPE_DICTIONARY:
			return [false, "scrubbing escaped secret broke JSON: " + body]
	return [true, "ok"]

func test_feedback_rejected_response_count() -> Array:
	var fake = FakeTransport.new()
	_install({"analytics": "opt_out", "diagnostics": "opt_in"}, fake, null, _feedback_forms())
	var node = Facade.node()
	if not node.screen("lobby"):
		return [false, "screen rejected"]
	if not Facade.feedback("post_match", {"fun": 4}):
		return [false, "feedback rejected"]
	fake.responses = [{"code": 200, "text": "{\"accepted\":1,\"rejected\":[{\"index\":0,\"code\":\"x\"}]}"}]
	Facade.flush()
	if int(node.queue.dropped.get("rejected", 0)) != 1:
		return [false, "rejected count not recorded: " + str(node.queue.dropped)]
	fake.responses = [{"code": 202, "text": "{\"accepted\":1,\"rejected\":[{\"index\":0,\"code\":\"x\"}]}"}]
	if not node.screen("menu"):
		return [false, "second screen rejected"]
	Facade.flush()
	if int(node.queue.dropped.get("rejected", 0)) != 1:
		return [false, "202 response counted rejected records"]
	return [true, "ok"]
