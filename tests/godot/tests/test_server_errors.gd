extends RefCounted

const Connection = preload("res://addons/peekaboo/core/connection.gd")
const Facade = preload("res://addons/peekaboo/live_ops.gd")
const LogSink = preload("res://addons/peekaboo/core/log_sink.gd")
const Wire = preload("res://addons/peekaboo/core/wire.gd")

class FilterBox:
	var mode := "change"
	var received: Array = []
	var replacement := "new message"

	func apply(e: Dictionary) -> Dictionary:
		received.append(e.duplicate(true))
		match mode:
			"change":
				var out := e.duplicate(true)
				out["message"] = replacement
				out["unknown"] = "drop-me"
				return out
			"drop":
				return {}
			"wrong_type":
				return {"message": 17}
			_:
				return e

class NodeFilter extends Node:
	func apply(e: Dictionary) -> Dictionary:
		return e

func _typed_fail(_e: Dictionary) -> Dictionary:
	var x = null
	return x.missing()

func _untyped_fail(_e):
	var x = null
	return x.missing()

var _conns: Array = []

func before_each() -> void:
	_cleanup()

func after_all() -> void:
	_cleanup()

func _cleanup() -> void:
	for c in _conns:
		if is_instance_valid(c):
			c.shutdown_gracefully()
			c.free()
	_conns.clear()
	Facade.shutdown()
	LogSink.uninstall()

func _new_conn(opts: Dictionary = {}) -> Node:
	var c := Connection.new()
	var cfg := {
		"configured": true,
		"url": "ws://127.0.0.1:1/v1/server",
		"game_id": "my-game",
		"server_id": "prod-1",
		"key_id": "k1",
		"secret": PackedByteArray([1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16]),
		"manifest": {},
		"capture_errors": false,
	}
	for k in opts.keys():
		cfg[k] = opts[k]
	c.setup("server", cfg)
	_conns.append(c)
	return c

func _error(message: String, extra: Dictionary = {}) -> Dictionary:
	var e := {
		"at_ms": 1700000000000,
		"kind": "error",
		"message": message,
		"function": "_ready",
		"file": "res://game.gd",
		"line": 42,
		"code": "E1",
		"error_type": 0,
		"stack": ["frame0 res://game.gd"],
	}
	for k in extra.keys():
		e[k] = extra[k]
	return e

func _encoded_queue(c: Node) -> String:
	var body: Dictionary = c.queues.take_batch({"events": 32, "errors": 32, "rooms": 32, "gauges": 64})
	var env := Wire.envelope("batch", "my-game", "prod-1", body)
	return Wire.encode(env)

func test_secret_in_each_field_not_encoded() -> Array:
	var c := _new_conn()
	var secret := "very-secret-token"
	c.redact(secret)
	c.queue_error(_error(
		"message " + secret,
		{
			"code": "code " + secret,
			"function": "fn_" + secret,
			"file": "res://" + secret + ".gd",
			"stack": ["frame " + secret, "second " + secret],
			"extra": "unknown " + secret,
		}))
	var text := _encoded_queue(c)
	if text.contains(secret):
		return [false, "secret leaked into encoded batch: " + text]
	var errs: Array = c.queues.errors
	if not errs.is_empty():
		return [false, "error not drained"]
	# The encoded batch was drained; queue again to inspect normalized fields.
	c.queue_error(_error("message " + secret, {
		"code": "code " + secret,
		"function": "fn_" + secret,
		"file": "res://" + secret + ".gd",
		"stack": ["frame " + secret],
		"extra": "unknown",
	}))
	if c.queues.errors.size() != 1:
		return [false, "error missing from queue"]
	var e: Dictionary = c.queues.errors[0]
	for key in ["message", "code", "function", "file"]:
		var value := str(e.get(key, ""))
		if value.contains(secret) or not value.contains("[redacted]"):
			return [false, "%s not scrubbed: %s" % [key, value]]
	if e.has("extra"):
		return [false, "unknown key kept: " + str(e)]
	if typeof(e["stack"]) != TYPE_ARRAY or e["stack"].size() != 1 or str(e["stack"][0]).contains(secret) or not str(e["stack"][0]).contains("[redacted]"):
		return [false, "stack not scrubbed: " + str(e["stack"])]
	if int(e["line"]) != 42 or int(e["at_ms"]) != 1700000000000 or typeof(e["error_type"]) != TYPE_INT:
		return [false, "known typed fields changed: " + str(e)]
	return [true, "ok"]

func test_overlapping_secrets_and_filter_output_limits() -> Array:
	var c := _new_conn()
	c.redact("abc")
	c.redact("abcdef")
	c.queue_error(_error("abcdef"))
	if str(c.queues.errors[0]["message"]) != "[redacted]":
		return [false, "overlap left fragment: " + str(c.queues.errors[0]["message"])]
	var box = FilterBox.new()
	box.mode = "change"
	box.replacement = "SEC " + "x".repeat(5000)
	_cleanup()
	c = _new_conn({"error_filter": box.apply})
	c.redact("SEC")
	c.queue_error(_error("SEC in " + box.replacement))
	if str(box.received[0]["message"]).contains("SEC") or not str(box.received[0]["message"]).contains("[redacted]"):
		return [false, "filter did not receive scrubbed copy: " + str(box.received[0]["message"])]
	var e: Dictionary = c.queues.errors[0]
	if str(e["message"]).contains("SEC") or not str(e["message"]).contains("[redacted]"):
		return [false, "filter output not scrubbed again: " + str(e["message"])]
	if e.has("unknown"):
		return [false, "filter added unknown key to queue entry"]
	if str(e["message"]).to_utf8_buffer().size() > 1024:
		return [false, "filter message not limited: %d" % str(e["message"]).to_utf8_buffer().size()]
	return [true, "ok"]

func test_secret_crossing_character_512() -> Array:
	_cleanup()
	if not LogSink.install():
		return [true, "log sink unavailable; skipped"]
	var c := _new_conn({"capture_errors": true})
	if not c._log_owned:
		return [false, "connection did not own log sink"]
	var secret := "CROSSING-SECRET-77"
	c.redact(secret)
	var line := "a".repeat(495) + secret + "tail"
	LogSink._impl._log_error("_ready", "res://game.gd", 7, "E1", "msg", false, 0, [line])
	c._drain_log_sink()
	if c.queues.errors.size() != 1:
		return [false, "log sink error not queued: %d" % c.queues.errors.size()]
	var stored := str(c.queues.errors[0]["stack"][0])
	if stored.contains(secret) or stored.contains("CROSSING"):
		return [false, "secret crossing 512 leaked: " + stored]
	if not stored.contains("[redacted]"):
		return [false, "secret crossing 512 not redacted: " + stored]
	if stored.length() > 512:
		return [false, "stack line not truncated after scrub: %d" % stored.length()]
	return [true, "ok"]

func test_secret_added_after_queueing_scrubs_all_stores() -> Array:
	var c := _new_conn()
	c.queue_error(_error("queued secret Q-SECRET"))
	c.redact("Q-SECRET")
	if JSON.stringify(c.queues.errors).contains("Q-SECRET"):
		return [false, "queued error not scrubbed"]
	c = _new_conn()
	var body: Dictionary = c.queues.take_batch({"errors": 32})
	c.queue_error(_error("inflight secret I-SECRET"))
	body = c.queues.take_batch({"errors": 32})
	body["batch_id"] = "b_test"
	body["seq"] = 1
	c._in_flight.append({"batch_id": "b_test", "seq": 1, "body": body, "sent_ms": 0})
	c.redact("I-SECRET")
	if JSON.stringify(c._in_flight).contains("I-SECRET"):
		return [false, "in-flight error not scrubbed"]
	if not JSON.stringify(c._in_flight).contains("[redacted]"):
		return [false, "in-flight error not marked redacted"]
	c = _new_conn()
	c.queue_error(_error("retry secret R-SECRET"))
	body = c.queues.take_batch({"errors": 32})
	body["batch_id"] = "b_retry"
	body["seq"] = 1
	c._retry_batches.append(body)
	c.redact("R-SECRET")
	if JSON.stringify(c._retry_batches).contains("R-SECRET"):
		return [false, "retry batch error not scrubbed"]
	return [true, "ok"]

func test_filter_changes_and_drops() -> Array:
	var box = FilterBox.new()
	box.mode = "change"
	box.replacement = "changed"
	var c := _new_conn({"error_filter": box.apply})
	c.queue_error(_error("original"))
	if c.queues.errors.size() != 1 or str(c.queues.errors[0]["message"]) != "changed":
		return [false, "filter change not applied: " + str(c.queues.errors)]
	if box.received.size() != 1 or str(box.received[0]["message"]) != "original":
		return [false, "filter did not receive a copy: " + str(box.received)]
	box.mode = "drop"
	c.queue_error(_error("drop me"))
	if c.queues.errors.size() != 1 or int(c.status()["error_filter_dropped"]) != 1:
		return [false, "filter drop wrong: " + str(c.status())]
	box.mode = "wrong_type"
	c.queue_error(_error("wrong type"))
	if c.queues.errors.size() != 1 or int(c.status()["error_filter_dropped"]) != 2:
		return [false, "wrong-type filter result accepted"]
	return [true, "ok"]

func test_filter_failure_typed_and_untyped() -> Array:
	for fn in [Callable(self, "_typed_fail"), Callable(self, "_untyped_fail")]:
		_cleanup()
		var c := _new_conn({"capture_errors": true, "error_filter": fn})
		if not c._log_owned:
			return [false, "log sink not installed"]
		var before_seen: int = LogSink._impl.total_seen()
		c.queue_error(_error("filter fails"))
		if not c.queues.errors.is_empty():
			return [false, "failing filter still queued an error"]
		var st: Dictionary = c.status()
		if int(st["error_filter_dropped"]) != 1:
			return [false, "failing filter did not count drop: " + str(st)]
		if int(st["error_filter_errors"]) < 1:
			return [false, "failing filter error not counted: " + str(st)]
		if LogSink.poll_errors(128).size() != 0 or LogSink._impl.total_seen() != before_seen:
			return [false, "failing filter error entered ring (loop risk)"]
		# Draining the sink must not feed the error back into the filter.
		c._drain_log_sink()
		if int(c.status()["error_filter_dropped"]) != 1:
			return [false, "failing filter looped through sink: " + str(c.status())]
	return [true, "ok"]

func test_invalid_filter_option_fails_closed() -> Array:
	for bad in ["not a callable", null, 42]:
		_cleanup()
		var c := _new_conn({"error_filter": bad})
		c.queue_error(_error("must drop"))
		if not c.queues.errors.is_empty():
			return [false, "invalid filter sent error: " + str(bad)]
		if int(c.status()["error_filter_dropped"]) != 1:
			return [false, "invalid filter drop not counted: " + str(c.status())]
		# A second error drops and warns only once.
		c.queue_error(_error("must drop again"))
		if c.queues.errors.size() != 0 or int(c.status()["error_filter_dropped"]) != 2:
			return [false, "invalid filter not fail-closed on later error"]
	return [true, "ok"]

func test_freed_filter_object_fails_closed() -> Array:
	var obj = NodeFilter.new()
	var cb = Callable(obj, "apply")
	var c := _new_conn({"error_filter": cb})
	c.queue_error(_error("before free"))
	if c.queues.errors.size() != 1:
		return [false, "valid filter did not pass error"]
	obj.free()
	c.queue_error(_error("after free"))
	if c.queues.errors.size() != 1:
		return [false, "freed filter still sent error"]
	if int(c.status()["error_filter_dropped"]) != 1:
		return [false, "freed filter drop not counted: " + str(c.status())]
	return [true, "ok"]

func test_facade_redact_and_filter_option() -> Array:
	_cleanup()
	Facade.install_server({})
	var n = Facade.node()
	n.queue_error(_error("facade secret FACADE-SECRET"))
	Facade.redact("FACADE-SECRET")
	if JSON.stringify(n.queues.errors).contains("FACADE-SECRET"):
		return [false, "facade redact did not reach server node"]
	if not JSON.stringify(n.queues.errors).contains("[redacted]"):
		return [false, "facade redact left no marker"]
	_cleanup()
	Facade.install_server({"error_filter": func(e: Dictionary) -> Dictionary:
		e["message"] = "filtered"
		return e
	})
	n = Facade.node()
	n.queue_error(_error("original"))
	if n.queues.errors.size() != 1 or str(n.queues.errors[0]["message"]) != "filtered":
		return [false, "facade kept error_filter option: " + str(n.queues.errors)]
	var st: Dictionary = Facade.status()
	if not st.has("error_filter_dropped") or not st.has("error_filter_errors"):
		return [false, "status missing filter counters: " + str(st)]
	return [true, "ok"]

func test_very_long_message_is_cut_quickly() -> Array:
	var c := _new_conn()
	var started := Time.get_ticks_msec()
	c.queue_error(_error("\u00e9".repeat(1000000)))
	var elapsed := Time.get_ticks_msec() - started
	if c.queues.errors.size() != 1:
		return [false, "long error was not queued"]
	var size := str(c.queues.errors[0]["message"]).to_utf8_buffer().size()
	if size != 1024:
		return [false, "message is %d bytes" % size]
	if elapsed > 2000:
		return [false, "took %d ms" % elapsed]
	return [true, "ok"]

func test_malformed_errors_are_counted() -> Array:
	var c := _new_conn()
	c.queue_error("not a dictionary")
	c.queue_error({})
	if c.queues.errors.size() != 0:
		return [false, "malformed errors were queued"]
	if int(c.status()["error_malformed"]) != 2:
		return [false, "error_malformed = " + str(c.status()["error_malformed"])]
	return [true, "ok"]
