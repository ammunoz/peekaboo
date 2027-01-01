extends RefCounted
class_name LiveOps

# Peekaboo static addon facade.
# Usage:
#   const LiveOps = preload("res://addons/peekaboo/live_ops.gd")
#   LiveOps.install_server({"manifest_path": "res://peekaboo.json"})
# No autoload required: install_* creates the singleton node at /root/LiveOps.
# Without configuration every call is inert and nothing touches the network.
# Headless runs need `godot --headless --import` so class_name is registered;
# preloading by path works without the global class cache.

const Wire = preload("res://addons/peekaboo/core/wire.gd")
const BuildInfo = preload("res://addons/peekaboo/core/build_info.gd")
const Auth = preload("res://addons/peekaboo/core/auth.gd")
const Schema = preload("res://addons/peekaboo/core/schema.gd")
const Connection = preload("res://addons/peekaboo/core/connection.gd")
const ClientNode = preload("res://addons/peekaboo/client/client_node.gd")
const Rooms = preload("res://addons/peekaboo/modules/rooms.gd")
const Players = preload("res://addons/peekaboo/modules/players.gd")
const Matches = preload("res://addons/peekaboo/modules/matches.gd")
const Scores = preload("res://addons/peekaboo/modules/scores.gd")
const Participation = preload("res://addons/peekaboo/modules/participation.gd")
const Events = preload("res://addons/peekaboo/modules/events.gd")
const Feedback = preload("res://addons/peekaboo/modules/feedback.gd")

const DEFAULT_URL := "ws://127.0.0.1:8788/v1/server"
const ENV_URL := "PEEKABOO_URL"
const ENV_GAME_ID := "PEEKABOO_GAME_ID"
const ENV_SERVER_ID := "PEEKABOO_SERVER_ID"
const ENV_AUTH_KEY_FILE := "PEEKABOO_AUTH_KEY_FILE"

static var _node: Node = null
static var _role := ""

# ---------------------------------------------------------------------------
# Configuration helpers

static func _opt_string(options: Dictionary, key: String, env_name: String = "", default_value: String = "") -> String:
	if options.has(key) and options[key] != null and typeof(options[key]) == TYPE_STRING and not String(options[key]).is_empty():
		return String(options[key])
	if not env_name.is_empty():
		var env_value := OS.get_environment(env_name)
		if not env_value.is_empty():
			return env_value
	return default_value

static func _resolve_path(path: String) -> String:
	if path.is_empty():
		return ""
	if path.begins_with("res://") or path.begins_with("user://") or path.begins_with("/") or path.is_absolute_path():
		return path
	return ProjectSettings.globalize_path("res://").path_join(path).simplify_path()

static func _load_manifest_for(path: String) -> Dictionary:
	if path.is_empty():
		return {"manifest": {}, "error": ""}
	var loaded := Schema.load_file(_resolve_path(path))
	if not loaded["ok"]:
		push_warning("Peekaboo: manifest rejected: " + str(loaded["error"]))
		return {"manifest": {}, "error": str(loaded["error"])}
	return {"manifest": loaded["manifest"], "error": ""}

static func _root() -> Window:
	var loop := Engine.get_main_loop()
	if loop is SceneTree:
		return (loop as SceneTree).root
	return null

static func _installed_node() -> Node:
	if _node != null and is_instance_valid(_node):
		return _node
	return null

# ---------------------------------------------------------------------------
# Install / status / lifecycle

static func install_server(options: Dictionary = {}) -> Error:
	if _installed_node() != null:
		push_warning("Peekaboo: LiveOps is already installed; install_server is a no-op")
		return ERR_ALREADY_IN_USE
	var url := _opt_string(options, "url", ENV_URL, DEFAULT_URL)
	var game_id := _opt_string(options, "game_id", ENV_GAME_ID, "")
	var server_id := _opt_string(options, "server_id", ENV_SERVER_ID, "")
	var key_file := _opt_string(options, "key_file", ENV_AUTH_KEY_FILE, "")
	var manifest_path := _opt_string(options, "manifest_path", "", "")

	var loaded_manifest := _load_manifest_for(manifest_path)
	var manifest: Dictionary = loaded_manifest["manifest"]
	var key_id := ""
	var secret := PackedByteArray()
	var key_error := ""
	if not key_file.is_empty():
		var key_res := Auth.load_key_file(_resolve_path(key_file))
		if key_res["ok"]:
			key_id = str(key_res["key_id"])
			secret = key_res["secret"]
		else:
			key_error = str(key_res["error"])
			push_warning("Peekaboo: " + key_error)

	var configured := not game_id.is_empty() and not server_id.is_empty() and not key_id.is_empty() and not secret.is_empty()
	if not configured and not game_id.is_empty():
		push_warning("Peekaboo: incomplete config (missing server_id or auth key); staying inert")

	var config := {
		"configured": configured,
		"url": url,
		"game_id": game_id,
		"server_id": server_id,
		"key_file": key_file,
		"key_id": key_id,
		"secret": secret,
		"manifest_path": manifest_path,
		"manifest": manifest,
		"manifest_error": str(loaded_manifest["error"]),
		"key_error": key_error,
		"app_version": _opt_string(options, "app_version", "", str(ProjectSettings.get_setting("application/config/version", "0.0.0"))),
		"build_id": _opt_string(options, "build_id", "", ""),
		"capture_errors": bool(options.get("capture_errors", true)),
	}
	if options.has("error_filter"):
		config["error_filter"] = options["error_filter"]
	var node: Node = Connection.new()
	node.name = "LiveOps"
	node.setup("server", config)
	_attach(node)
	_node = node
	_role = "server"
	return OK

static func install_client(options: Dictionary = {}) -> Error:
	if _installed_node() != null:
		push_warning("Peekaboo: LiveOps is already installed; install_client is a no-op")
		return ERR_ALREADY_IN_USE
	var endpoint := _opt_string(options, "endpoint", "", "")
	var manifest_path := _opt_string(options, "manifest_path", "", "")
	var loaded_manifest := _load_manifest_for(manifest_path)
	var manifest: Dictionary = loaded_manifest["manifest"]
	var game_id := _opt_string(options, "game_id", "", str(manifest.get("game_id", "")))
	var configured := not endpoint.is_empty() and not manifest.is_empty() and not game_id.is_empty()
	var config := {
		"configured": configured,
		"endpoint": endpoint,
		"manifest_path": manifest_path,
		"manifest": manifest,
		"game_id": game_id,
		"game_version": _opt_string(options, "game_version", "", str(ProjectSettings.get_setting("application/config/version", "0.0.0"))),
	}
	if options.has("storage_dir"):
		config["storage_dir"] = options["storage_dir"]
	if options.has("transport_hook"):
		config["transport_hook"] = options["transport_hook"]
	if options.has("clock"):
		config["clock"] = options["clock"]
	if options.has("device_snapshot_hook"):
		config["device_snapshot_hook"] = options["device_snapshot_hook"]
	var node: Node = ClientNode.new()
	node.name = "LiveOps"
	node.setup("client", config)
	_attach(node)
	_node = node
	_role = "client"
	return OK

static func node() -> Node:
	return _installed_node()

static func status() -> Dictionary:
	var n := _installed_node()
	if n != null and n.has_method("status"):
		return n.status()
	return {
		"role": _role,
		"configured": false,
		"state": "unconfigured",
		"game_id": "",
		"server_id": "",
		"addon_version": Wire.ADDON_VERSION,
		"addon_commit": BuildInfo.commit(),
		"schema_hash": "",
		"capabilities": {},
		"queued": {},
		"dropped": {"total": 0},
		"total_dropped": 0,
		"in_flight": 0,
		"last_error": "",
		"noops": {},
		"url": "",
		"endpoint": "",
		"handlers": [],
		"error_filter_dropped": 0,
		"error_filter_errors": 0,
		"error_malformed": 0,
	}

static func shutdown(_timeout_ms: int = 500) -> void:
	var n := _installed_node()
	if n != null:
		if n.has_method("shutdown_gracefully"):
			n.shutdown_gracefully()
		if n.get_parent() != null:
			n.get_parent().remove_child(n)
		n.queue_free()
	_node = null
	_role = ""

# ---------------------------------------------------------------------------
# Server helpers (also inert no-ops without an installed server node)

# Attach the node under /root. Calling add_child on the root while it is still
# setting up its children (e.g. from a main scene's _ready) fails, so defer in
# that case; once the tree is ready, attach immediately.
static func _attach(node: Node) -> void:
	var root := _root()
	if root == null:
		node.set_process(false)
		return
	if root.is_node_ready():
		root.add_child(node)
	else:
		root.call_deferred("add_child", node)

static func _server_node() -> Node:
	var n := _installed_node()
	if n == null:
		return null
	if str(n.get("role")) != "server":
		return null
	return n

static func gauge(name: String, value: float) -> void:
	var n := _server_node()
	if n == null:
		return
	Events.gauge(n, name, value)

static func event(name: String, props: Dictionary = {}, context: Dictionary = {}) -> void:
	var n := _installed_node()
	if n == null:
		return
	if _role == "client" or str(n.get("role")) == "client":
		if n.has_method("client_event"):
			n.client_event(name, props if typeof(props) == TYPE_DICTIONARY else {})
		return
	Events.event(n, name, props, context)

static func feedback_shown(form_id: String, context: Dictionary = {}) -> String:
	var n := _installed_node()
	if n == null:
		return ""
	if _role == "client" or str(n.get("role")) == "client":
		if n.has_method("feedback_shown"):
			return str(n.feedback_shown(form_id, context))
		return ""
	return Feedback.feedback_shown(n, form_id, context)

static func feedback(form_id: String, answers: Dictionary, context: Dictionary = {}) -> bool:
	var n := _installed_node()
	if n == null:
		return false
	if _role == "client" or str(n.get("role")) == "client":
		if n.has_method("feedback"):
			return bool(n.feedback(form_id, answers, context))
		return false
	return Feedback.feedback(n, form_id, answers, context)

static func set_room(room_id: String, state: Dictionary) -> void:
	var n := _server_node()
	if n == null:
		return
	Rooms.set_room(n, room_id, state)

static func clear_room(room_id: String) -> void:
	var n := _server_node()
	if n == null:
		return
	Rooms.clear_room(n, room_id)

static func player_joined(context: Dictionary, player_ref: String) -> void:
	var n := _server_node()
	if n == null:
		return
	Players.player_joined(n, context, player_ref)

static func player_departed(context: Dictionary, player_ref: String, reason: String, info: Dictionary = {}) -> void:
	var n := _server_node()
	if n == null:
		return
	Players.player_departed(n, context, player_ref, reason, info)

static func start_match(context: Dictionary = {}, info: Dictionary = {}) -> String:
	var n := _server_node()
	if n == null:
		if typeof(info) == TYPE_DICTIONARY and info.has("match_id") and Wire.is_opaque_id(info["match_id"]):
			return String(info["match_id"])
		return Wire.random_id("m_", 8)
	return Matches.start_match(n, context, info)

static func end_match(match_id: String, reason: String = "completed", info: Dictionary = {}) -> void:
	var n := _server_node()
	if n == null:
		return
	Matches.end_match(n, match_id, reason, info)

static func start_round(context: Dictionary, info: Dictionary) -> void:
	var n := _server_node()
	if n == null:
		return
	Matches.start_round(n, context, info)

static func finish_round(context: Dictionary, info: Dictionary) -> void:
	var n := _server_node()
	if n == null:
		return
	Matches.finish_round(n, context, info)

static func record_scores(context: Dictionary, result: Dictionary) -> void:
	var n := _server_node()
	if n == null:
		return
	Scores.record_scores(n, context, result)

static func player_round(context: Dictionary, player_ref: String, info: Dictionary) -> void:
	var n := _server_node()
	if n == null:
		return
	Participation.player_round(n, context, player_ref, info)

static func register_command(name: String, handler: Callable) -> Error:
	var n := _server_node()
	if n == null:
		return ERR_UNAVAILABLE
	if n.commands == null:
		return ERR_UNAVAILABLE
	var err: Error = n.commands.register(name, handler)
	if err == OK:
		n.on_handlers_changed()
	return err

static func unregister_command(name: String) -> void:
	var n := _server_node()
	if n == null or n.commands == null:
		return
	n.unregister_command(name)

static func complete_command(command_id: String, result: Dictionary) -> void:
	var n := _server_node()
	if n == null or n.commands == null:
		return
	var body: Dictionary = n.commands.complete(command_id, result, Wire.now_ms())
	if not body.is_empty():
		n._emit_command_result(body)

static func flush() -> void:
	var n := _installed_node()
	if n == null:
		return
	if str(n.get("role")) == "server":
		n.flush_now()
	else:
		n.client_flush()

# ---------------------------------------------------------------------------
# Client helpers (backed by addons/peekaboo/client/client_node.gd)

static func _client_node() -> Node:
	var n := _installed_node()
	if n == null:
		return null
	if str(n.get("role")) != "client":
		return null
	return n

static func first_run_needed() -> bool:
	var n := _client_node()
	if n == null or not n.has_method("first_run_needed"):
		return false
	return bool(n.first_run_needed())

static func submit_first_run_consent(diagnostics: bool, analytics: bool) -> void:
	var n := _client_node()
	if n == null or not n.has_method("submit_first_run_consent"):
		return
	n.submit_first_run_consent(diagnostics, analytics)

static func set_diagnostics(enabled: bool) -> void:
	var n := _client_node()
	if n == null:
		return
	n.set_diagnostics(enabled)

static func set_analytics(enabled: bool) -> void:
	var n := _client_node()
	if n == null:
		return
	n.set_analytics(enabled)

static func screen(name: String, extra: Dictionary = {}) -> void:
	var n := _client_node()
	if n == null:
		return
	n.screen(name, extra)

static func funnel(step: String, extra: Dictionary = {}) -> void:
	var n := _client_node()
	if n == null:
		return
	n.funnel(step, extra)

static func connection_failed(stage: String, reason: String, elapsed_ms: int) -> void:
	var n := _client_node()
	if n == null:
		return
	n.connection_failed(stage, reason, elapsed_ms)

static func disconnected(reason: String, initiated_by: String) -> void:
	var n := _client_node()
	if n == null:
		return
	n.disconnected(reason, initiated_by)

static func load_time(stage: String, ms: int) -> void:
	var n := _client_node()
	if n == null:
		return
	n.load_time(stage, ms)

static func breadcrumb(kind: String, name: String, data: Dictionary = {}) -> void:
	var n := _client_node()
	if n == null:
		return
	n.breadcrumb(kind, name, data)

static func set_match_context(room_id: String, match_id: String, round_num: int) -> void:
	var n := _client_node()
	if n == null:
		return
	n.set_match_context(room_id, match_id, round_num)

static func set_server_id(server_id: String) -> void:
	var n := _client_node()
	if n == null:
		return
	n.set_server_id(server_id)

static func redact(value: String) -> void:
	var n := _installed_node()
	if n == null or not n.has_method("redact"):
		return
	n.redact(value)

static func forget_this_device() -> void:
	var n := _client_node()
	if n == null:
		return
	n.forget_this_device()
