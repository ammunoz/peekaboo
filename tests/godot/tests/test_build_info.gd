extends RefCounted

const Facade = preload("res://addons/peekaboo/live_ops.gd")
const Connection = preload("res://addons/peekaboo/core/connection.gd")
const Auth = preload("res://addons/peekaboo/core/auth.gd")
const Wire = preload("res://addons/peekaboo/core/wire.gd")
const BuildInfo = preload("res://addons/peekaboo/core/build_info.gd")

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

func test_build_info_commit_value() -> Array:
	if BuildInfo.commit_value("") != "dev":
		return [false, "empty commit should read as dev"]
	if BuildInfo.commit_value("$Format:%H$") != "dev":
		return [false, "placeholder commit should read as dev"]
	if BuildInfo.commit_value("$Format") != "dev":
		return [false, "any value starting with $ should read as dev"]
	if BuildInfo.commit_value("0123456789abcdef") != "0123456789abcdef":
		return [false, "real commit changed"]
	var expected := BuildInfo.commit_value(BuildInfo.COMMIT)
	if BuildInfo.commit() != expected:
		return [false, "commit() does not match commit_value(COMMIT)"]
	return [true, "ok"]

func test_status_reports_addon_version_and_commit() -> Array:
	var expected_commit := BuildInfo.commit()
	var st := Facade.status()
	if st.get("addon_version", "") != Wire.ADDON_VERSION:
		return [false, "inert status addon_version = %s" % str(st.get("addon_version", ""))]
	if st.get("addon_commit", null) != expected_commit:
		return [false, "inert status addon_commit = %s, want %s" % [str(st.get("addon_commit", null)), expected_commit]]
	if Facade.install_server({}) != OK:
		return [false, "install_server failed"]
	st = Facade.status()
	if st.get("addon_version", "") != Wire.ADDON_VERSION:
		return [false, "server status addon_version = %s" % str(st.get("addon_version", ""))]
	if st.get("addon_commit", null) != expected_commit:
		return [false, "server status addon_commit = %s" % str(st.get("addon_commit", null))]
	Facade.shutdown()
	if Facade.install_client({}) != OK:
		return [false, "install_client failed"]
	st = Facade.status()
	if st.get("addon_commit", null) != expected_commit:
		return [false, "client status addon_commit = %s" % str(st.get("addon_commit", null))]
	return [true, "ok"]

func test_hello_reports_addon_version_and_commit() -> Array:
	var n := _new_conn()
	n._transcript = "test-transcript"
	n._secret = PackedByteArray([1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 26, 27, 28, 29, 30, 31, 32])
	n._handle_welcome({
		"server_proof": Auth.service_proof(n._secret, n._transcript),
		"heartbeat_ms": 1000,
		"limits": {},
	}, 1000)
	if n.state != n.S_HELLO:
		return [false, "state after welcome = %s" % n.state]
	var hello := _last("hello")
	if hello.is_empty():
		return [false, "hello not sent"]
	var addon = hello.get("addon", null)
	if typeof(addon) != TYPE_DICTIONARY:
		return [false, "hello addon = %s" % str(addon)]
	if addon.get("version", "") != Wire.ADDON_VERSION:
		return [false, "hello addon version = %s" % str(addon.get("version", ""))]
	if addon.get("commit", "") != BuildInfo.commit():
		return [false, "hello addon commit = %s" % str(addon.get("commit", ""))]
	return [true, "ok"]
