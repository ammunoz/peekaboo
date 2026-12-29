extends RefCounted

const Connection = preload("res://addons/peekaboo/core/connection.gd")
const Auth = preload("res://addons/peekaboo/core/auth.gd")
const Facade = preload("res://addons/peekaboo/live_ops.gd")

var _sent: Array = []

func before_each() -> void:
	_sent = []
	Facade.shutdown()

func after_all() -> void:
	Facade.shutdown()

func _new_conn() -> Node:
	var n := Connection.new()
	n.setup("server", {
		"configured": true,
		"url": "ws://127.0.0.1:1/v1/server",
		"game_id": "example-game",
		"server_id": "prod",
		"key_id": "k1",
		"secret": PackedByteArray([1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 26, 27, 28, 29, 30, 31, 32]),
		"manifest": {},
		"capture_errors": false,
	})
	n._set_send_hook_for_test(func(type: String, body: Dictionary) -> bool:
		_sent.append({"type": type, "body": body.duplicate(true)})
		return true)
	return n

func _last(type: String) -> Dictionary:
	for i in range(_sent.size() - 1, -1, -1):
		if _sent[i]["type"] == type:
			return _sent[i]["body"]
	return {}

func test_hello_reports_handlers_registered_before_ready() -> Array:
	var n := _new_conn()
	if n.commands.register("kick", func(_c): return {"status": "ok"}) != OK:
		return [false, "register failed"]
	# Simulate an authenticated handshake reaching welcome.
	n._transcript = "test-transcript"
	n._secret = PackedByteArray([1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 26, 27, 28, 29, 30, 31, 32])
	var proof := Auth.service_proof(n._secret, n._transcript)
	n._handle_welcome({"server_proof": proof, "heartbeat_ms": 1000, "limits": {}}, 1000)
	if n.state != n.S_HELLO:
		return [false, "state after welcome = %s" % n.state]
	var hello := _last("hello")
	if hello.is_empty():
		return [false, "hello not sent"]
	if hello.get("handlers", null) != ["kick"]:
		return [false, "hello handlers = %s, want [kick]" % str(hello.get("handlers", null))]
	return [true, "ok"]

func test_handler_registered_between_hello_and_ready_reported_once_ready() -> Array:
	var n := _new_conn()
	n._transcript = "test-transcript"
	n._secret = PackedByteArray([1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 26, 27, 28, 29, 30, 31, 32])
	n._handle_welcome({"server_proof": Auth.service_proof(n._secret, n._transcript), "heartbeat_ms": 1000, "limits": {}}, 1000)
	# No handlers in hello, then register one before declarations_ok.
	n.commands.register("message", func(_c): return {"status": "ok"})
	n.on_handlers_changed()
	if not _last("handlers").is_empty():
		return [false, "handlers sent before ready"]
	n._handle_declarations_ok({"schema_hash": "sha256:x"}, 2000)
	if n.state != n.S_READY:
		return [false, "state after declarations_ok = %s" % n.state]
	var body := _last("handlers")
	if body.is_empty() or body.get("names", []) != ["message"]:
		return [false, "handlers after ready = %s" % str(body)]
	return [true, "ok"]

func test_register_and_unregister_when_ready_send_handlers() -> Array:
	var n := _new_conn()
	n._set_ready_for_test({"core": 1, "commands": 1})
	# Reset captured handshake output; only ready-phase messages matter.
	_sent = []
	n.commands.register("kick", func(_c): return {"status": "ok"})
	if n.commands.register("message", func(_c): return {"status": "ok"}) != OK:
		return [false, "second register failed"]
	n.on_handlers_changed()
	var body := _last("handlers")
	if body.get("names", []) != ["kick", "message"]:
		return [false, "handlers after register = %s" % str(body)]
	_sent = []
	n.unregister_command("kick")
	body = _last("handlers")
	if body.get("names", []) != ["message"]:
		return [false, "handlers after unregister = %s" % str(body)]
	# Duplicate registration after ready does not re-run or lose the handler.
	_sent = []
	if n.commands.register("message", func(_c): return {"status": "ok"}) != ERR_ALREADY_EXISTS:
		return [false, "duplicate handler not rejected"]
	return [true, "ok"]

func test_second_install_and_register_before_ready_reports() -> Array:
	if Facade.install_server({}) != OK:
		return [false, "install failed"]
	if Facade.install_server({}) != ERR_ALREADY_IN_USE:
		return [false, "second install not a warned no-op"]
	if Facade.register_command("kick", func(_c): return {"status": "ok"}) != OK:
		return [false, "register after second install failed"]
	var st := Facade.status()
	if not st.has("handlers") or st["handlers"] != ["kick"]:
		return [false, "status handlers = %s" % str(st.get("handlers", null))]
	Facade.unregister_command("kick")
	st = Facade.status()
	if not st["handlers"].is_empty():
		return [false, "status handlers after unregister = %s" % str(st["handlers"])]
	Facade.shutdown()
	return [true, "ok"]
