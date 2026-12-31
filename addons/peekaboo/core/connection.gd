extends Node

# Server-side connection node for the peekaboo.v1 game-agent WebSocket.
# Owns the socket, auth handshake, capability negotiation, heartbeat, batching,
# command dispatch and reconnect backoff. All socket I/O and serialisation run
# in _process (PROCESS_MODE_ALWAYS); public addon calls only validate and copy
# data into bounded queues. Without configuration nothing here touches the net.

const Wire = preload("res://addons/peekaboo/core/wire.gd")
const BuildInfo = preload("res://addons/peekaboo/core/build_info.gd")
const Auth = preload("res://addons/peekaboo/core/auth.gd")
const Schema = preload("res://addons/peekaboo/core/schema.gd")
const Queues = preload("res://addons/peekaboo/core/queues.gd")
const Commands = preload("res://addons/peekaboo/core/commands.gd")
const LogSink = preload("res://addons/peekaboo/core/log_sink.gd")
const Redactor = preload("res://addons/peekaboo/core/redactor.gd")

signal state_changed(state: String)
signal command_received(command: Dictionary)
signal command_finished(result: Dictionary)

const S_UNCONFIGURED := "unconfigured"
const S_DISCONNECTED := "disconnected"
const S_CONNECTING := "connecting"
const S_AUTHENTICATING := "authenticating"
const S_HELLO := "hello"
const S_DECLARATIONS := "declarations"
const S_READY := "ready"
const S_BACKOFF := "backoff"
const S_CLOSED := "closed"

const SUBPROTOCOL := "peekaboo.v1"
const BACKOFF_SCHEDULE := [1.0, 2.0, 4.0, 8.0, 15.0, 30.0]
const AUTH_TIMEOUT_MS := 5000
const UNRESPONSIVE_MS := 7000
const MAX_IN_FLIGHT := 4
const ERROR_MESSAGE_MAX_BYTES := 1024
const ERROR_STRING_MAX_BYTES := 256
const ERROR_STACK_MAX := 24
const ERROR_STACK_LINE_MAX_CHARS := 512
const ERROR_KEYS := ["at_ms", "kind", "message", "function", "file", "line", "code", "error_type", "stack"]

var role := "server"
var config: Dictionary = {}
var configured := false
var state := S_UNCONFIGURED
var manifest: Dictionary = {}
var schema_hash := ""

var queues = null
var commands = null

# Negotiated wire capabilities {name: version}.
var negotiated: Dictionary = {}
var noop_counts: Dictionary = {}

# Handshake / auth state.
var _ws: WebSocketPeer = null
var _key_id := ""
var _secret := PackedByteArray()
var _client_nonce := ""
var _server_nonce := ""
var _transcript := ""
var _instance_id := ""
var _started_at_ms := 0
var _limits: Dictionary = {}
var _heartbeat_ms := 1000
var _ack_timeout_ms := 3000
var _flush_interval_ms := 250
var _batch_target_bytes := 16384
var _batch_max_bytes := 32768
var _max_in_flight := MAX_IN_FLIGHT
var _max_events := 128
var _max_errors := 32
var _max_rooms := 32
var _max_gauges := 64

# Connection timers.
var _attempt := 0
var _next_connect_ms := 0
var _auth_deadline_ms := 0
var _connect_deadline_ms := 0
var _last_rx_ms := 0
var _last_heartbeat_ms := 0
var _last_flush_ms := 0
var _heartbeat_seq := 0
var _last_echo_seq := 0
var _server_time_offset_ms := 0
var _batch_seq := 0
var _in_flight: Array = []      # [{batch_id, seq, body, sent_ms}]
var _retry_batches: Array = []  # bodies waiting to be resent (same batch_id/seq)
var _outbox_results: Array = []
var _pending_incoming: Array = []
var _dirty := false
var _last_error := ""
var _last_close_code := 0
var _log_owned := false
var _handlers_dirty := false
var _reported_handlers: Array = []
var _send_hook_for_test: Callable = Callable()
var _redactor = Redactor.new(1024)
var _error_filter_set := false
var _error_filter: Callable = Callable()
var _error_filter_warned := false
var _error_filter_dropped := 0
var _error_filter_errors := 0
var _error_malformed := 0
var _filter_depth := 0
var _filter_muted_before := 0

# Client-side minimal state; the server transport never touches it.
var client_enabled: Dictionary = {"diagnostics": false, "analytics": false}
var client_counts: Dictionary = {}
var client_context: Dictionary = {"room_id": "", "match_id": "", "round": -1}
var client_server_id := "client"
var client_loading := false

func setup(p_role: String, p_config: Dictionary) -> void:
	role = p_role
	config = p_config.duplicate(true)
	queues = Queues.new()
	commands = Commands.new()
	_instance_id = Wire.instance_id()
	_started_at_ms = Wire.now_ms() - Time.get_ticks_msec()
	process_mode = Node.PROCESS_MODE_ALWAYS
	set_process(true)
	if role == "server":
		configured = bool(config.get("configured", false))
		manifest = config.get("manifest", {}) if typeof(config.get("manifest", {})) == TYPE_DICTIONARY else {}
		_key_id = str(config.get("key_id", ""))
		_secret = config.get("secret", PackedByteArray())
		_error_filter_set = config.has("error_filter")
		if _error_filter_set:
			var filter_value = config["error_filter"]
			if typeof(filter_value) == TYPE_CALLABLE:
				_error_filter = filter_value
			else:
				_error_filter = Callable()
			if not _error_filter.is_valid():
				_warn_invalid_error_filter()
		if configured:
			state = S_DISCONNECTED
			_next_connect_ms = 0
			if bool(config.get("capture_errors", true)) and LogSink.install():
				_log_owned = true
		else:
			state = S_UNCONFIGURED
	else:
		configured = bool(config.get("configured", false))
		manifest = config.get("manifest", {}) if typeof(config.get("manifest", {})) == TYPE_DICTIONARY else {}
		state = S_CLOSED  # client telemetry runs through client/client_node.gd
		client_enabled = {"diagnostics": true, "analytics": false}

# ---------------------------------------------------------------------------
# Module-facing API (called from LiveOps and modules; never does network I/O)

func get_manifest() -> Dictionary:
	return manifest

func is_ready() -> bool:
	return role == "server" and state == S_READY

func has_capability(cap: String) -> bool:
	if role != "server":
		return false
	if not is_ready():
		return false
	return negotiated.has(cap)

func mark_noop(cap: String) -> void:
	if not noop_counts.has(cap):
		noop_counts[cap] = 0
	noop_counts[cap] = int(noop_counts[cap]) + 1

func queue_event(entry: Dictionary) -> void:
	queues.push_event(entry)
	_dirty = true

func queue_error(entry: Dictionary) -> void:
	_accept_error(entry)

func redact(value: String) -> void:
	if value.is_empty():
		return
	_redactor.add(value)
	_scrub_queued_errors()

func queue_room(room_id: String, room_state) -> void:
	queues.set_room_state(room_id, room_state)
	_dirty = true

func queue_gauge(name: String, value: float) -> void:
	queues.set_gauge(name, value)
	_dirty = true

func now_ms() -> int:
	return Wire.now_ms()

func status() -> Dictionary:
	return {
		"role": role,
		"configured": configured,
		"state": state,
		"url": str(config.get("url", "")),
		"endpoint": str(config.get("endpoint", "")),
		"game_id": str(config.get("game_id", "")),
		"server_id": str(config.get("server_id", client_server_id)),
		"addon_version": Wire.ADDON_VERSION,
		"addon_commit": BuildInfo.commit(),
		"schema_hash": schema_hash,
		"capabilities": negotiated.duplicate(true),
		"queued": queues.counts() if queues != null else {},
		"dropped": queues.dropped_snapshot() if queues != null else {},
		"total_dropped": queues.total_dropped() if queues != null else 0,
		"noops": noop_counts.duplicate(true),
		"in_flight": _in_flight.size(),
		"retry_batches": _retry_batches.size(),
		"seq": _batch_seq,
		"last_error": _last_error,
		"last_close_code": _last_close_code,
		"handlers": _current_handler_names(),
		"error_filter_dropped": _error_filter_dropped,
		"error_filter_errors": _error_filter_errors,
		"error_malformed": _error_malformed,
	}

# For tests: force negotiated state without a live service.
func _set_ready_for_test(caps: Dictionary) -> void:
	negotiated = caps.duplicate(true)
	state = S_READY
	_last_rx_ms = Wire.now_ms()
	_reported_handlers = _current_handler_names()

# For tests: capture outbound messages without a live WebSocket.
func _set_send_hook_for_test(cb: Callable) -> void:
	_send_hook_for_test = cb

func _current_handler_names() -> Array:
	if commands == null:
		return []
	var names: Array = commands.handler_names()
	names.sort()
	return names

# Called after register_command/unregister_command. While ready, report the
# current handler list to the service; before ready the next hello/ready sync
# carries it.
func on_handlers_changed() -> void:
	_handlers_dirty = true
	_sync_handlers()

func unregister_command(name: String) -> void:
	if commands != null:
		commands.unregister(name)
	on_handlers_changed()

func _sync_handlers() -> void:
	if role != "server" or not configured or state != S_READY:
		return
	var names := _current_handler_names()
	if names == _reported_handlers:
		_handlers_dirty = false
		return
	if _send("handlers", {"names": names}):
		_reported_handlers = names.duplicate()
		_handlers_dirty = false

# ---------------------------------------------------------------------------
# Public flush / shutdown

func flush_now() -> void:
	if role != "server" or not configured or state != S_READY:
		return
	if _ws == null or _ws.get_ready_state() != WebSocketPeer.STATE_OPEN:
		return
	_drain_log_sink()
	var now := Wire.now_ms()
	var guard := 0
	while guard < 8 and _in_flight.size() < _max_in_flight:
		guard += 1
		if not _send_one_batch(now):
			break
	_last_flush_ms = now
	if queues.queued_total() == 0 and _retry_batches.is_empty():
		_dirty = false

func shutdown_gracefully() -> void:
	if role == "server" and configured and _ws != null:
		if _ws.get_ready_state() == WebSocketPeer.STATE_OPEN:
			_send("goodbye", {"reason": "shutdown"})
			_ws.poll()
			_ws.close(1000, "shutdown")
		# Give the goodbye frame a non-blocking moment to flush.
		_ws.poll()
	state = S_CLOSED
	configured = false
	if _log_owned:
		LogSink.uninstall()
		_log_owned = false
	_ws = null

# ---------------------------------------------------------------------------
# Client-side local counters (client telemetry is handled in client/client_node.gd)

func client_record(kind: String, name: String = "", data: Dictionary = {}) -> void:
	if role != "client":
		return
	var key := kind if name.is_empty() else kind + ":" + name
	if not client_counts.has(key):
		client_counts[key] = 0
	client_counts[key] = int(client_counts[key]) + 1

func client_flush() -> void:
	# Client flushing is handled by client/client_node.gd.
	pass

# ---------------------------------------------------------------------------
# Main loop

func _process(_delta: float) -> void:
	if role != "server" or not configured:
		return
	var now := Wire.now_ms()

	# Command deadlines and deferred completion results run even while offline.
	_process_pending_commands()
	_tick_commands(now)
	_drain_outbox_results()

	if state == S_BACKOFF or state == S_DISCONNECTED:
		if now >= _next_connect_ms:
			_start_connect(now)
		return

	if _ws == null:
		return

	_ws.poll()
	_read_packets(now)
	if _ws == null:
		return
	var rs := _ws.get_ready_state()

	if (state == S_CONNECTING) and rs == WebSocketPeer.STATE_OPEN:
		_on_socket_open(now)
	elif (state == S_AUTHENTICATING or state == S_HELLO or state == S_DECLARATIONS) and now > _auth_deadline_ms:
		_fail_connect("handshake timeout", 4408, now)
	elif state == S_CONNECTING and _connect_deadline_ms > 0 and now > _connect_deadline_ms:
		_fail_connect("connect timeout", 4408, now)
	elif rs == WebSocketPeer.STATE_CLOSED:
		_on_socket_closed(now)
		return
	elif rs == WebSocketPeer.STATE_CLOSING:
		return

	if state == S_READY and _ws != null and _ws.get_ready_state() == WebSocketPeer.STATE_OPEN:
		_drain_log_sink()
		_check_heartbeat(now)
		_check_in_flight(now)
		if now - _last_rx_ms > UNRESPONSIVE_MS:
			_fail_connect("service unresponsive", 0, now)
			return
		if _dirty and (now - _last_flush_ms) >= _flush_interval_ms and _in_flight.size() < _max_in_flight:
			_send_one_batch(now)
			_last_flush_ms = now

func _tick_commands(now: int) -> void:
	if commands == null:
		return
	var expired: Array = commands.tick(now)
	for body in expired:
		_emit_command_result(body)

func _emit_command_result(body: Dictionary) -> void:
	command_finished.emit(body.duplicate(true))
	if role == "server" and configured and state == S_READY and _ws != null and _ws.get_ready_state() == WebSocketPeer.STATE_OPEN:
		if not _send("command_result", body):
			_outbox_results.append(body)
	else:
		_outbox_results.append(body)
		while _outbox_results.size() > 128:
			_outbox_results.pop_front()

func _drain_outbox_results() -> void:
	if _outbox_results.is_empty():
		return
	if role != "server" or not configured or state != S_READY:
		return
	if _ws == null or _ws.get_ready_state() != WebSocketPeer.STATE_OPEN:
		return
	while not _outbox_results.is_empty():
		var body: Dictionary = _outbox_results.pop_front()
		if not _send("command_result", body):
			_outbox_results.push_front(body)
			break

func _drain_log_sink() -> void:
	if not _log_owned or not LogSink.is_active():
		return
	var errs: Array = LogSink.poll_errors(64)
	for e in errs:
		if typeof(e) == TYPE_DICTIONARY:
			_accept_error(e)

func _warn_invalid_error_filter() -> void:
	if _error_filter_warned:
		return
	_error_filter_warned = true
	push_warning("Peekaboo: error_filter is not a valid Callable; dropping server errors")

func _error_filter_valid() -> bool:
	if not _error_filter_set:
		return true
	if _error_filter.is_valid():
		return true
	_warn_invalid_error_filter()
	return false

static func _truncate_utf8(text: String, max_bytes: int) -> String:
	if text.to_utf8_buffer().size() <= max_bytes:
		return text
	# A character is at least one byte, so this first cut keeps the loop short
	# even for a very long message.
	var out := text.substr(0, max_bytes)
	while not out.is_empty() and out.to_utf8_buffer().size() > max_bytes:
		out = out.substr(0, out.length() - 1)
	return out

func _normalize_error(entry) -> Dictionary:
	if typeof(entry) != TYPE_DICTIONARY:
		return {}
	var out: Dictionary = {}
	for key in ERROR_KEYS:
		if not entry.has(key):
			continue
		var value = entry[key]
		match key:
			"at_ms", "line", "error_type":
				if typeof(value) == TYPE_INT:
					out[key] = value
			"kind", "message", "function", "file", "code":
				if typeof(value) == TYPE_STRING:
					out[key] = value
			"stack":
				if typeof(value) == TYPE_ARRAY:
					var stack: Array = []
					for frame in value:
						if typeof(frame) == TYPE_STRING:
							stack.append(frame)
							if stack.size() >= ERROR_STACK_MAX:
								break
					out[key] = stack
	return out

func _truncate_error(entry: Dictionary) -> Dictionary:
	var out: Dictionary = {}
	for key in ERROR_KEYS:
		if not entry.has(key):
			continue
		var value = entry[key]
		match key:
			"message":
				out[key] = _truncate_utf8(str(value), ERROR_MESSAGE_MAX_BYTES)
			"kind", "code", "function", "file":
				out[key] = _truncate_utf8(str(value), ERROR_STRING_MAX_BYTES)
			"stack":
				var stack: Array = []
				if typeof(value) == TYPE_ARRAY:
					for frame in value:
						var text := str(frame)
						if text.length() > ERROR_STACK_LINE_MAX_CHARS:
							text = text.substr(0, ERROR_STACK_LINE_MAX_CHARS)
						stack.append(text)
				out[key] = stack
			_:
				out[key] = value
	return out

func _accept_error(entry) -> void:
	if typeof(entry) != TYPE_DICTIONARY:
		_error_malformed += 1
		return
	var candidate = _redactor.scrub_value(entry)
	if typeof(candidate) != TYPE_DICTIONARY:
		_error_malformed += 1
		return
	if _error_filter_set:
		if not _error_filter_valid():
			_error_filter_dropped += 1
			return
		# A filter may itself report an error on this thread, running this
		# function again. Mute once for the outermost call and unmute at its end.
		if _filter_depth == 0:
			_filter_muted_before = LogSink.muted_errors()
			LogSink.set_muted_thread(OS.get_thread_caller_id())
		_filter_depth += 1
		var result = _error_filter.call(candidate.duplicate(true))
		_filter_depth -= 1
		if _filter_depth == 0:
			LogSink.clear_muted_thread()
			_error_filter_errors += LogSink.muted_errors() - _filter_muted_before
		if typeof(result) != TYPE_DICTIONARY:
			_error_filter_dropped += 1
			return
		var filtered_message = result.get("message", null)
		if typeof(filtered_message) != TYPE_STRING or String(filtered_message).is_empty():
			_error_filter_dropped += 1
			return
		candidate = result
	var normalized := _normalize_error(candidate)
	if normalized.is_empty() or not normalized.has("message") or str(normalized["message"]).is_empty():
		if _error_filter_set:
			_error_filter_dropped += 1
		else:
			_error_malformed += 1
		return
	normalized = _redactor.scrub_value(normalized)
	if typeof(normalized) != TYPE_DICTIONARY:
		if _error_filter_set:
			_error_filter_dropped += 1
		else:
			_error_malformed += 1
		return
	normalized = _truncate_error(normalized)
	queues.push_error_entry(normalized)
	_dirty = true

func _redact_error_entry(entry):
	var scrubbed = _redactor.scrub_value(entry)
	if typeof(scrubbed) != TYPE_DICTIONARY:
		return entry
	return _truncate_error(scrubbed)

func _scrub_queued_errors() -> void:
	if queues != null and typeof(queues.errors) == TYPE_ARRAY:
		for i in range(queues.errors.size()):
			queues.errors[i] = _redact_error_entry(queues.errors[i])
	for body in _retry_batches:
		if typeof(body) == TYPE_DICTIONARY:
			_scrub_body_errors(body)
	for entry in _in_flight:
		if typeof(entry) == TYPE_DICTIONARY and typeof(entry.get("body", null)) == TYPE_DICTIONARY:
			_scrub_body_errors(entry["body"])

func _scrub_body_errors(body: Dictionary) -> void:
	var errs = body.get("errors", null)
	if typeof(errs) != TYPE_ARRAY:
		return
	for i in range(errs.size()):
		errs[i] = _redact_error_entry(errs[i])

# ---------------------------------------------------------------------------
# Socket lifecycle

func _start_connect(now: int) -> void:
	var url := str(config.get("url", ""))
	if url.is_empty():
		state = S_UNCONFIGURED
		configured = false
		return
	_ws = WebSocketPeer.new()
	_ws.supported_protocols = PackedStringArray([SUBPROTOCOL])
	var err := _ws.connect_to_url(url)
	if err != OK:
		_ws = null
		_last_error = "connect_to_url failed: %d" % err
		_schedule_backoff(now)
		return
	state = S_CONNECTING
	state_changed.emit(state)
	_auth_deadline_ms = now + AUTH_TIMEOUT_MS
	_connect_deadline_ms = now + AUTH_TIMEOUT_MS

func _on_socket_open(now: int) -> void:
	var proto := _ws.get_selected_protocol()
	if proto != SUBPROTOCOL:
		_fail_connect("bad subprotocol \"%s\"" % proto, 4400, now)
		return
	_client_nonce = Auth.random_nonce()
	_server_nonce = ""
	_transcript = ""
	state = S_AUTHENTICATING
	state_changed.emit(state)
	_auth_deadline_ms = now + AUTH_TIMEOUT_MS
	_send("auth_init", {
		"key_id": _key_id,
		"client_nonce": _client_nonce,
		"protocol": {"min": 1, "max": 1},
	})

func _on_socket_closed(now: int) -> void:
	_last_close_code = _ws.get_close_code() if _ws != null else 0
	var reason := _ws.get_close_reason() if _ws != null else ""
	_last_error = "closed: %d %s" % [_last_close_code, reason]
	_ws = null
	_requeue_in_flight()
	_clear_session_state()
	if _last_close_code == 4001:
		# Superseded by a newer process: do not fight over the slot.
		state = S_CLOSED
		configured = false
		state_changed.emit(state)
		return
	_schedule_backoff(now)

func _fail_connect(reason: String, close_code: int, now: int) -> void:
	_last_error = reason
	if _ws != null:
		_last_close_code = close_code
		if _ws.get_ready_state() == WebSocketPeer.STATE_OPEN:
			_ws.close(close_code, reason)
		_ws = null
	_requeue_in_flight()
	_clear_session_state()
	_schedule_backoff(now)

func _clear_session_state() -> void:
	negotiated = {}
	_transcript = ""
	_server_nonce = ""
	_limits = {}
	_heartbeat_ms = 1000
	_ack_timeout_ms = 3000
	_flush_interval_ms = 250
	_batch_target_bytes = 16384
	_batch_max_bytes = 32768
	_max_in_flight = MAX_IN_FLIGHT
	_max_events = 128
	_max_errors = 32
	_max_rooms = 32
	_max_gauges = 64
	_reported_handlers = []
	_handlers_dirty = false

func _schedule_backoff(now: int) -> void:
	var base: float = float(BACKOFF_SCHEDULE[mini(_attempt, BACKOFF_SCHEDULE.size() - 1)])
	_attempt += 1
	var jitter := randf_range(0.8, 1.2)
	_next_connect_ms = now + int(base * 1000.0 * jitter)
	state = S_BACKOFF
	state_changed.emit(state)

func _send(type: String, body: Dictionary) -> bool:
	if _send_hook_for_test.is_valid():
		return bool(_send_hook_for_test.call(type, body))
	if _ws == null or _ws.get_ready_state() != WebSocketPeer.STATE_OPEN:
		return false
	var env := Wire.envelope(type, str(config.get("game_id", "")), str(config.get("server_id", "")), body)
	var text := Wire.encode(env)
	if text.to_utf8_buffer().size() > 64 * 1024:
		return false
	var err := _ws.send_text(text)
	return err == OK

# ---------------------------------------------------------------------------
# Incoming messages

func _read_packets(now: int) -> void:
	if _ws == null:
		return
	while _ws != null and _ws.get_available_packet_count() > 0:
		var packet := _ws.get_packet()
		if not _ws.was_string_packet():
			continue
		var text := packet.get_string_from_utf8()
		var decoded := Wire.decode(text)
		if not decoded["ok"]:
			_last_error = "invalid frame: " + str(decoded["error"])
			continue
		var env = decoded["value"]
		var check := Wire.check_envelope(env, str(config.get("game_id", "")), str(config.get("server_id", "")))
		if not check["ok"]:
			_fail_connect(str(check["error"]), 4400, now)
			return
		_last_rx_ms = now
		_handle_message(env, now)
		if _ws == null:
			return

func _handle_message(env: Dictionary, now: int) -> void:
	var type := str(env["type"])
	var body: Dictionary = env["body"]
	match type:
		"error":
			_handle_error_message(body, now)
			return
		"goodbye":
			_ws = null
			_requeue_in_flight()
			_clear_session_state()
			state = S_BACKOFF
			_next_connect_ms = now + 1000
			state_changed.emit(state)
			return
	if state == S_AUTHENTICATING:
		match type:
			"challenge":
				_handle_challenge(body, now)
			"welcome":
				_handle_welcome(body, now)
			_:
				pass
	elif state == S_HELLO:
		if type == "hello_ok":
			_handle_hello_ok(body, now)
	elif state == S_DECLARATIONS:
		if type == "declarations_ok":
			_handle_declarations_ok(body, now)
	elif state == S_READY:
		match type:
			"heartbeat_ok":
				_last_echo_seq = int(body.get("echo_seq", _last_echo_seq))
				if body.has("server_time_ms"):
					_server_time_offset_ms = int(body["server_time_ms"]) - now
			"heartbeat":
				_send("heartbeat_ok", {"echo_seq": int(body.get("seq", 0)), "server_time_ms": now})
			"batch_ack":
				_handle_batch_ack(body)
			"command":
				_on_command(body)
			"command_result":
				# Service may cancel/ignore; nothing to do on the game side.
				pass
			"batch":
				# Incoming service batches are not used in v1; ignore.
				pass
			_:
				# Unknown non-fatal types are ignored.
				pass

func _handle_error_message(body: Dictionary, now: int) -> void:
	_last_error = "%s: %s" % [str(body.get("code", "error")), str(body.get("message", ""))]
	push_warning("Peekaboo service error: " + _last_error)
	if bool(body.get("fatal", false)):
		_fail_connect(_last_error, 0, now)

# ---------------------------------------------------------------------------
# Auth and handshake

func _handle_challenge(body: Dictionary, now: int) -> void:
	var challenge_key_id := str(body.get("key_id", _key_id))
	if challenge_key_id != _key_id:
		_fail_connect("challenge key_id mismatch", 4401, now)
		return
	var sn = body.get("server_nonce", null)
	if typeof(sn) != TYPE_STRING or String(sn).is_empty():
		_fail_connect("challenge missing server_nonce", 4400, now)
		return
	_server_nonce = String(sn)
	_transcript = Auth.transcript(
		str(config.get("game_id", "")),
		str(config.get("server_id", "")),
		_key_id,
		_client_nonce,
		_server_nonce)
	var proof := Auth.client_proof(_secret, _transcript)
	_auth_deadline_ms = now + AUTH_TIMEOUT_MS
	_send("auth", {"proof": proof})

func _handle_welcome(body: Dictionary, now: int) -> void:
	if _transcript.is_empty():
		_fail_connect("welcome before challenge", 4400, now)
		return
	var given := str(body.get("server_proof", ""))
	var expected := Auth.service_proof(_secret, _transcript)
	if not Auth.constant_time_eq_string(expected, given):
		_fail_connect("service proof mismatch", 4401, now)
		return
	_heartbeat_ms = clampi(int(body.get("heartbeat_ms", 1000)), 100, 60000)
	if body.has("server_time_ms"):
		_server_time_offset_ms = int(body["server_time_ms"]) - now
	var lim = body.get("limits", {})
	if typeof(lim) == TYPE_DICTIONARY:
		_limits = lim
		_apply_limits()
	state = S_HELLO
	state_changed.emit(state)
	var vi := Engine.get_version_info()
	var handler_names := _current_handler_names()
	if _send("hello", {
		"build": {
			"app_version": str(config.get("app_version", "0.0.0")),
			"build_id": str(config.get("build_id", "")),
			"engine": str(vi.get("string", "godot")),
		},
		"addon": {"version": Wire.ADDON_VERSION, "commit": BuildInfo.commit()},
		"instance": {
			"id": _instance_id,
			"pid": OS.get_process_id(),
			"started_at_ms": _started_at_ms,
		},
		"capabilities": Schema.WIRE_SUPPORTED.duplicate(true),
		"handlers": handler_names,
	}):
		_reported_handlers = handler_names.duplicate()
		_handlers_dirty = false

func _apply_limits() -> void:
	_max_events = maxi(1, mini(128, _limit_int(["events", "max_events", "events_per_batch"], 128)))
	_max_errors = maxi(1, mini(32, _limit_int(["errors", "max_errors", "errors_per_batch"], 32)))
	_max_rooms = maxi(1, mini(32, _limit_int(["rooms", "max_rooms", "rooms_per_batch"], 32)))
	_max_gauges = maxi(1, mini(64, _limit_int(["gauges", "max_gauges", "gauges_per_batch"], 64)))
	_max_in_flight = maxi(1, mini(16, _limit_int(["in_flight", "max_in_flight"], MAX_IN_FLIGHT)))
	_ack_timeout_ms = maxi(250, mini(30000, _limit_int(["ack_timeout_ms", "ack_timeout"], 3000)))
	_flush_interval_ms = maxi(50, mini(5000, _limit_int(["flush_interval_ms", "flush_interval"], 250)))
	_batch_target_bytes = maxi(1024, mini(65536, _limit_int(["batch_target_bytes", "batch_target"], 16384)))
	_batch_max_bytes = maxi(_batch_target_bytes, mini(65536, _limit_int(["batch_max_bytes", "batch_max"], 32768)))
	if _limits.has("heartbeat_ms"):
		_heartbeat_ms = clampi(int(_limits["heartbeat_ms"]), 100, 60000)

func _limit_int(keys: Array, default_value: int) -> int:
	for k in keys:
		if _limits.has(k):
			var v = _limits[k]
			if typeof(v) == TYPE_INT or typeof(v) == TYPE_FLOAT:
				return int(v)
	return default_value

func _handle_hello_ok(body: Dictionary, now: int) -> void:
	var server_caps = body.get("capabilities", {})
	var neg := Schema.negotiate(server_caps, Schema.WIRE_SUPPORTED)
	if neg.is_empty() and (typeof(server_caps) != TYPE_DICTIONARY or server_caps.is_empty()):
		# A minimal service that omits capabilities still has core.
		neg = {"core": 1}
	# Store the intersection now so declarations can be validated/enqueued later.
	negotiated = neg
	state = S_DECLARATIONS
	state_changed.emit(state)
	var decl := manifest
	if decl.is_empty():
		decl = Schema.core_manifest(str(config.get("game_id", "")), str(config.get("display_name", "")))
	_send("declarations", decl)

func _handle_declarations_ok(body: Dictionary, now: int) -> void:
	schema_hash = str(body.get("schema_hash", ""))
	_attempt = 0
	_last_rx_ms = now
	_last_flush_ms = now
	_last_heartbeat_ms = now
	state = S_READY
	state_changed.emit(state)
	_sync_handlers()
	# Flush anything queued before the session became ready (if its capability
	# was negotiated; non-negotiated calls were counted no-ops at call time).
	if _dirty:
		_send_one_batch(now)

# ---------------------------------------------------------------------------
# Heartbeat and batching

func _check_heartbeat(now: int) -> void:
	if now - _last_heartbeat_ms < _heartbeat_ms:
		return
	_last_heartbeat_ms = now
	_heartbeat_seq += 1
	_send("heartbeat", {
		"seq": _heartbeat_seq,
		"mono_ms": Wire.mono_ms(),
		"queued": queues.counts(),
		"dropped": queues.dropped_snapshot(),
	})

func _check_in_flight(now: int) -> void:
	if _in_flight.is_empty():
		return
	var still: Array = []
	for entry in _in_flight:
		if now - int(entry["sent_ms"]) >= _ack_timeout_ms:
			# Timed out: resend with the same batch_id (stable across retries).
			_retry_batches.append(entry["body"])
			while _retry_batches.size() > 64:
				var evicted: Dictionary = _retry_batches.pop_front()
				queues.record_drop("events", "overflow", "retry")
				for ev in evicted.get("events", []):
					queues.push_event(ev)
		else:
			still.append(entry)
	_in_flight = still

func _handle_batch_ack(body: Dictionary) -> void:
	var bid := str(body.get("batch_id", ""))
	if bid.is_empty():
		return
	var still: Array = []
	for entry in _in_flight:
		if str(entry["batch_id"]) != bid:
			still.append(entry)
	_in_flight = still
	if not bool(body.get("accepted", true)):
		push_warning("Peekaboo: batch %s rejected by service" % bid)
		var rejects: Array = body.get("rejects", [])
		for r in rejects:
			var path := str(r.get("path", "")) if typeof(r) == TYPE_DICTIONARY else ""
			queues.record_drop("events", "invalid", path)
		if rejects.is_empty():
			queues.record_drop("events", "invalid", "batch")

# Returns true when a batch was sent (or a retry was attempted).
func _send_one_batch(now: int) -> bool:
	if not _retry_batches.is_empty():
		var retry_body: Dictionary = _retry_batches.pop_front()
		var retry_env := Wire.envelope("batch", str(config.get("game_id", "")), str(config.get("server_id", "")), retry_body)
		var retry_text := Wire.encode(retry_env)
		if _ws == null or _ws.get_ready_state() != WebSocketPeer.STATE_OPEN:
			_retry_batches.push_front(retry_body)
			return false
		if _ws.send_text(retry_text) != OK:
			_retry_batches.push_front(retry_body)
			return false
		_in_flight.append({
			"batch_id": str(retry_body["batch_id"]),
			"seq": int(retry_body.get("seq", 0)),
			"body": retry_body,
			"sent_ms": now,
		})
		return true

	if queues.queued_total() == 0:
		return false
	var limits := {
		"events": _max_events,
		"errors": _max_errors,
		"rooms": _max_rooms,
		"gauges": _max_gauges,
	}
	var body: Dictionary = queues.take_batch(limits)
	_trim_batch(body)
	body["batch_id"] = Wire.batch_id()
	_batch_seq += 1
	body["seq"] = _batch_seq
	body["queued"] = queues.counts()
	body["dropped"] = queues.dropped_snapshot()
	var env := Wire.envelope("batch", str(config.get("game_id", "")), str(config.get("server_id", "")), body)
	var text := Wire.encode(env)
	if _ws == null or _ws.get_ready_state() != WebSocketPeer.STATE_OPEN:
		# Put everything back; keep the batch_id for the retry.
		_requeue_batch_body(body)
		return false
	if _ws.send_text(text) != OK:
		_requeue_batch_body(body)
		return false
	_in_flight.append({
		"batch_id": str(body["batch_id"]),
		"seq": int(body["seq"]),
		"body": body,
		"sent_ms": now,
	})
	if queues.queued_total() == 0 and _retry_batches.is_empty():
		_dirty = false
	return true

func _batch_wire_size(body: Dictionary) -> int:
	var env := Wire.envelope("batch", str(config.get("game_id", "")), str(config.get("server_id", "")), body)
	return Wire.encode(env).to_utf8_buffer().size()

# Trim a drained batch to the size budget, putting removed entries back at the
# front of their queues (or counting oversize drops for a single huge item).
func _trim_batch(body: Dictionary) -> void:
	var removed_events: Array = []
	var removed_errors: Array = []
	var removed_rooms: Array = []
	var removed_gauges: Dictionary = {}
	var guard := 0
	while guard < 512:
		guard += 1
		var item_count: int = body["events"].size() + body["errors"].size() + body["rooms"].size() + body["gauges"].size()
		if item_count == 0:
			break
		var size := _batch_wire_size(body)
		if size <= _batch_target_bytes:
			break
		# Single remaining item that exceeds the hard max must be dropped.
		if item_count == 1 and size <= _batch_max_bytes:
			break
		var oversize := item_count == 1 and size > _batch_max_bytes
		if body["events"].size() > 0:
			var ev: Dictionary = body["events"].pop_back()
			if oversize:
				var lane: String = Queues.lane_for(str(ev.get("name", "")))
				queues.record_drop(lane, "oversize")
			else:
				removed_events.push_front(ev)
		elif body["errors"].size() > 0:
			var er: Dictionary = body["errors"].pop_back()
			if oversize:
				queues.record_drop("errors", "oversize")
			else:
				removed_errors.push_front(er)
		elif body["rooms"].size() > 0:
			var rm: Dictionary = body["rooms"].pop_back()
			if oversize:
				queues.record_drop("rooms", "oversize")
			else:
				removed_rooms.push_front(rm)
		else:
			var keys: Array = body["gauges"].keys()
			var k = keys[keys.size() - 1]
			var gv = body["gauges"][k]
			body["gauges"].erase(k)
			if oversize:
				queues.record_drop("gauges", "oversize")
			else:
				removed_gauges[k] = gv
	if not removed_events.is_empty():
		queues.prepend_events(removed_events)
	if not removed_errors.is_empty():
		queues.prepend_errors(removed_errors)
	if not removed_rooms.is_empty():
		queues.restore_rooms(removed_rooms)
	if not removed_gauges.is_empty():
		queues.restore_gauges(removed_gauges)

func _requeue_batch_body(body: Dictionary) -> void:
	if not body.get("events", []).is_empty():
		queues.prepend_events(body["events"])
	if not body.get("errors", []).is_empty():
		queues.prepend_errors(body["errors"])
	if not body.get("rooms", []).is_empty():
		queues.restore_rooms(body["rooms"])
	if not body.get("gauges", {}).is_empty():
		queues.restore_gauges(body["gauges"])

func _requeue_in_flight() -> void:
	for entry in _in_flight:
		_retry_batches.append(entry["body"])
	_in_flight.clear()

# ---------------------------------------------------------------------------
# Commands

func _on_command(body: Dictionary) -> void:
	if OS.get_thread_caller_id() == OS.get_main_thread_id():
		_dispatch_command(body)
	else:
		_pending_incoming.append(body)

func _dispatch_command(body: Dictionary) -> void:
	var now := Wire.now_ms()
	command_received.emit(body.duplicate(true))
	if commands == null:
		return
	var result: Dictionary = commands.dispatch(body.duplicate(true), now)
	if not result.is_empty():
		_emit_command_result(result)

func _process_pending_commands() -> void:
	if _pending_incoming.is_empty():
		return
	var list := _pending_incoming
	_pending_incoming = []
	for body in list:
		_dispatch_command(body)
