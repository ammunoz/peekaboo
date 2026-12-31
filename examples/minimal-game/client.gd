extends Node

# View-only client for the minimal example server.
# Connects to the server's status WebSocket, shows the latest status snapshot
# (connection state, phase, time left, build id) and never sends anything.
# On a Web export it tries the same origin's /ws first and falls back to the
# local demo when no snapshot arrives. Native --connect never falls back.

signal fallback_to_demo

const MAX_PACKET_BYTES := 65536
const FIRST_ATTEMPT_TIMEOUT_S := 3.0
const ATTEMPT_TIMEOUT_S := 5.0
const RECONNECT_MIN_S := 0.25
const RECONNECT_MAX_S := 5.0
const MAX_BUILD_LEN := 128
const MAX_PHASE_LEN := 32

var _url := ""
var _allow_fallback := false
var _exit_after := 0.0

var _peer: WebSocketPeer = null
var _state := "connecting"
var _had_snapshot := false
var _retry_delay := RECONNECT_MIN_S
var _retry_at_ms := 0
var _attempt_started_ms := 0
var _started_ms := 0
var _exiting := false

var _build_id := ""
var _phase := ""
var _remaining_ms := 0
var _last_line := ""
var _last_key := ""
var _status_label: Label = null

func configure(url: String, allow_fallback: bool, exit_after: float) -> void:
	_url = url
	_allow_fallback = allow_fallback
	_exit_after = exit_after

# Pure: http(s) page URL -> same-origin ws(s) URL for the status socket.
# Keeps the host and optional port; returns "" for any other scheme.
static func ws_url_from_page(page_url: String) -> String:
	var lower := page_url.to_lower()
	var scheme := ""
	var rest := ""
	if lower.begins_with("https://"):
		scheme = "wss://"
		rest = page_url.substr(8)
	elif lower.begins_with("http://"):
		scheme = "ws://"
		rest = page_url.substr(7)
	else:
		return ""
	var end := rest.length()
	for sep in ["/", "?", "#"]:
		var at := rest.find(sep)
		if at >= 0 and at < end:
			end = at
	var authority := rest.substr(0, end).strip_edges()
	if authority.is_empty():
		return ""
	for ch in authority:
		var c := ch.unicode_at(0)
		if c <= 32 or c == 127:
			return ""
	return scheme + authority + "/ws"

# All JavaScript access lives here.
func page_url() -> String:
	if not OS.has_feature("web"):
		return ""
	if not Engine.has_singleton("JavaScriptBridge"):
		return ""
	var bridge = Engine.get_singleton("JavaScriptBridge")
	var value = bridge.eval("window.location.href", true)
	if value == null:
		return ""
	return str(value)

func _ready() -> void:
	_started_ms = Time.get_ticks_msec()
	_setup_ui()
	print("minimal-game-client: state=connecting url=%s" % _url)
	_last_key = "%s|%s|%s" % [_state, _build_id, _phase]
	_update_label()
	_connect()

func _setup_ui() -> void:
	var layer := CanvasLayer.new()
	add_child(layer)
	_status_label = Label.new()
	_status_label.position = Vector2(16, 16)
	_status_label.add_theme_font_size_override("font_size", 20)
	_status_label.add_theme_color_override("font_color", Color.WHITE)
	_status_label.add_theme_color_override("font_outline_color", Color.BLACK)
	_status_label.add_theme_constant_override("outline_size", 4)
	layer.add_child(_status_label)

func _process(_delta: float) -> void:
	if _exiting:
		return
	var now := Time.get_ticks_msec()
	if _exit_after > 0.0 and now - _started_ms >= int(_exit_after * 1000.0):
		_exiting = true
		_drop_peer()
		print("minimal-game-client: exit after %s s" % str(_exit_after))
		get_tree().quit(0)
		return
	if _allow_fallback and not _had_snapshot and now - _started_ms >= int(FIRST_ATTEMPT_TIMEOUT_S * 1000.0):
		_exiting = true
		_drop_peer()
		_state = "fallback"
		_emit_line()
		print("minimal-game-client: no snapshot from %s; running the demo" % _url)
		fallback_to_demo.emit()
		return
	if _peer != null:
		_poll_peer(now)
	elif now >= _retry_at_ms:
		_connect()

func _connect() -> void:
	_peer = WebSocketPeer.new()
	_attempt_started_ms = Time.get_ticks_msec()
	var err := _peer.connect_to_url(_url)
	if err != OK:
		_peer = null
		_schedule_retry()

func _poll_peer(now: int) -> void:
	_peer.poll()
	var ws_state := _peer.get_ready_state()
	if ws_state == WebSocketPeer.STATE_CONNECTING:
		if now - _attempt_started_ms >= int(ATTEMPT_TIMEOUT_S * 1000.0):
			_drop_peer()
			_schedule_retry()
		return
	if ws_state == WebSocketPeer.STATE_OPEN:
		if _state != "connected":
			_state = "connected"
			_emit_line()
		while _peer != null and _peer.get_available_packet_count() > 0:
			_handle_packet(_peer.get_packet())
		return
	if ws_state == WebSocketPeer.STATE_CLOSED:
		_peer = null
		_schedule_retry()

func _drop_peer() -> void:
	if _peer != null:
		_peer.close()
		_peer = null

func _schedule_retry() -> void:
	_state = "reconnecting"
	_emit_line()
	_retry_at_ms = Time.get_ticks_msec() + int(_retry_delay * 1000.0)
	_retry_delay = minf(RECONNECT_MAX_S, _retry_delay * 2.0)

func _handle_packet(packet: PackedByteArray) -> void:
	if packet.size() <= 0 or packet.size() > MAX_PACKET_BYTES:
		return
	var parser := JSON.new()
	if parser.parse(packet.get_string_from_utf8()) != OK:
		return
	var data = parser.data
	if typeof(data) != TYPE_DICTIONARY:
		return
	var dict: Dictionary = data
	var build = dict.get("build_id", "")
	# Anything without a build id or phase is not a status snapshot.
	if typeof(dict.get("build_id")) != TYPE_STRING and typeof(dict.get("phase")) != TYPE_STRING:
		return
	_build_id = _safe_text(build, MAX_BUILD_LEN) if typeof(build) == TYPE_STRING else ""
	var phase = dict.get("phase", "")
	_phase = _safe_text(phase, MAX_PHASE_LEN) if typeof(phase) == TYPE_STRING else ""
	var remaining = dict.get("match_remaining_ms", 0)
	if typeof(remaining) == TYPE_INT or typeof(remaining) == TYPE_FLOAT:
		_remaining_ms = maxi(0, int(remaining))
	else:
		_remaining_ms = 0
	_had_snapshot = true
	_retry_delay = RECONNECT_MIN_S
	if _state != "connected":
		_state = "connected"
	_emit_line()

func _safe_text(value: String, max_len: int) -> String:
	var out := ""
	for ch in value:
		var c := ch.unicode_at(0)
		if c >= 32 and c != 127:
			out += ch
		if out.length() >= max_len:
			break
	return out

func _emit_line() -> void:
	var key := "%s|%s|%s" % [_state, _build_id, _phase]
	if key != _last_key:
		_last_key = key
		var build := _build_id if not _build_id.is_empty() else "-"
		var phase := _phase if not _phase.is_empty() else "-"
		var line := "minimal-game-client: state=%s build_id=%s phase=%s remaining_ms=%d" % [
			_state, build, phase, _remaining_ms]
		if line != _last_line:
			_last_line = line
			print(line)
	_update_label()

func _update_label() -> void:
	if _status_label == null:
		return
	var build := _build_id if not _build_id.is_empty() else "-"
	var phase := _phase if not _phase.is_empty() else "-"
	var remaining_s := maxf(0.0, float(_remaining_ms) / 1000.0)
	_status_label.text = "Connection: %s\nPhase: %s\nTime left: %.1f s\nBuild: %s" % [
		_state, phase, remaining_s, build]
