extends Node

# Client telemetry node attached at /root/LiveOps by LiveOps.install_client().
# Non-blocking: HTTPRequest sends in the background; all public calls only
# validate/copy data into the bounded persistent queue.

signal state_changed(state: String)

const Wire = preload("res://addons/peekaboo/core/wire.gd")
const BuildInfo = preload("res://addons/peekaboo/core/build_info.gd")
const Schema = preload("res://addons/peekaboo/core/schema.gd")
const LogSink = preload("res://addons/peekaboo/core/log_sink.gd")
const Redactor = preload("res://addons/peekaboo/core/redactor.gd")
const Consent = preload("res://addons/peekaboo/client/consent.gd")
const Queue = preload("res://addons/peekaboo/client/queue.gd")
const Transport = preload("res://addons/peekaboo/client/transport.gd")

const MAX_BATCH_RECORDS := 40
const MAX_BATCH_BYTES := 32768
const BACKOFF_BASE_S := 2.0
const BACKOFF_CAP_S := 900.0
const MAX_BREADCRUMBS := 20
const FRAME_WINDOW_MS := 30000
const MAX_PUMPS := 16

const DIAGNOSTIC_TYPES := [
	"run_start", "run_end", "error", "unclean_exit", "frame_rate", "load_time",
	"connection_failed", "disconnect", "device_info", "device_snapshot",
]

const SNAPSHOT_STRING_KEYS := [
	"os_version", "device_model", "cpu_name", "gpu_name", "gpu_vendor",
	"graphics_api_version",
]
const SNAPSHOT_RAM_BUCKETS := ["<4GB", "4-8GB", "8-16GB", "16-32GB", "32GB+"]
const SNAPSHOT_GPU_TYPES := ["integrated", "discrete", "virtual", "cpu", "other"]
const SNAPSHOT_GRAPHICS_APIS := ["vulkan", "d3d12", "metal", "opengl3", "other"]
const SNAPSHOT_RENDERERS := ["forward_plus", "mobile", "gl_compatibility"]
const SNAPSHOT_VSYNC_MODES := ["disabled", "enabled", "adaptive", "mailbox"]

var role := "client"
var config: Dictionary = {}
var configured := false
var state := "unconfigured"
var manifest: Dictionary = {}
var game_id := ""
var endpoint := ""
var game_version := ""
var platform := ""
var storage_dir := ""
var install_id := ""
var app_run_id := ""
var server_id := "client"
var client_server_id := "client"
var client_enabled: Dictionary = {"diagnostics": false, "analytics": false}
var client_counts: Dictionary = {}
var client_context: Dictionary = {"room_id": "", "match_id": "", "round": -1}

var consent = null
var queue = null
var transport = null
var clock: Callable = Callable()
var device_snapshot_hook: Callable = Callable()

var _last_error := ""
var _redactor = Redactor.new(64)
var _breadcrumbs: Array = []
var _last_screen := ""
var _session_path := ""
var _install_path := ""
var _consent_path := ""
var _queue_path := ""
var _delete_path := ""
var _new_install := false

var _delete_pending: Array = []
var _delete_next_ms := 0
var _delete_attempt := 0

var _sending := false
var _inflight_kind := ""
var _inflight_entries: Array = []
var _inflight_split := false
var _inflight_delete_id := ""
var _split_batches: Array = []
var _next_send_ms := 0
var _backoff_attempt := 0
var _run_ended := false
var _run_started := false
var _log_owned := false
var _snapshot_sent := false

var _frame_times: Array = []
var _frame_window_start_ms := 0
var _last_frame_tick_usec := 0
var _last_process_ms := 0

func setup(p_role: String, p_config: Dictionary) -> void:
	role = p_role
	config = p_config.duplicate(true)
	process_mode = Node.PROCESS_MODE_ALWAYS
	set_process(true)
	manifest = config.get("manifest", {}) if typeof(config.get("manifest", {})) == TYPE_DICTIONARY else {}
	game_id = str(config.get("game_id", manifest.get("game_id", "")))
	endpoint = str(config.get("endpoint", "")).strip_edges()
	while endpoint.ends_with("/"):
		endpoint = endpoint.substr(0, endpoint.length() - 1)
	game_version = str(config.get("game_version", ""))
	platform = str(config.get("platform", _default_platform()))
	var hook = config.get("transport_hook", null)
	if typeof(config.get("clock", null)) == TYPE_CALLABLE:
		clock = config.get("clock")
	if typeof(config.get("device_snapshot_hook", null)) == TYPE_CALLABLE:
		device_snapshot_hook = config.get("device_snapshot_hook")
	configured = bool(config.get("configured", false)) and not endpoint.is_empty() and not game_id.is_empty()
	if not configured:
		state = "unconfigured"
		return

	storage_dir = str(config.get("storage_dir", ""))
	if storage_dir.is_empty():
		storage_dir = "user://peekaboo/" + game_id
	DirAccess.make_dir_recursive_absolute(storage_dir)
	_install_path = storage_dir.path_join("install.json")
	_consent_path = storage_dir.path_join("consent.json")
	_queue_path = storage_dir.path_join("queue.json")
	_session_path = storage_dir.path_join("session.json")
	_delete_path = storage_dir.path_join("delete.pending")

	consent = Consent.new()
	consent.setup(manifest, _consent_path)
	_load_or_create_identity()

	queue = Queue.new()
	queue.set_clock(clock)
	queue.load(_queue_path)

	_load_delete_pending()
	app_run_id = Wire.random_hex(16)
	_handle_previous_session()

	if hook != null:
		transport = hook
	else:
		var t = Transport.new()
		t.setup(self)
		transport = t

	_update_enabled()
	if consent.effective("diagnostics"):
		if LogSink.install():
			_log_owned = true
		if not _run_started:
			_run_started = true
			_queue_record("run_start", {}, "diagnostics")
		_maybe_device_info()
		_maybe_device_snapshot()
	_save_queue()
	_save_session(false)
	state = "ready"
	state_changed.emit(state)

func _default_platform() -> String:
	return OS.get_name().to_lower()

func _now_ms() -> int:
	if clock.is_valid():
		return int(clock.call())
	return Wire.now_ms()

func _client_section() -> Dictionary:
	var c = manifest.get("client", null)
	if typeof(c) == TYPE_DICTIONARY:
		return c
	return {}

func _update_enabled() -> void:
	if consent == null:
		client_enabled = {"diagnostics": false, "analytics": false}
		return
	client_enabled = {
		"diagnostics": consent.effective("diagnostics"),
		"analytics": consent.effective("analytics"),
	}

# ---------------------------------------------------------------------------
# Identity and session persistence

func _load_or_create_identity() -> void:
	_new_install = false
	if FileAccess.file_exists(_install_path):
		var f := FileAccess.open(_install_path, FileAccess.READ)
		if f != null:
			var parsed = JSON.parse_string(f.get_as_text())
			f.close()
			if typeof(parsed) == TYPE_DICTIONARY and typeof(parsed.get("install_id", null)) == TYPE_STRING and str(parsed["install_id"]).length() == 32:
				install_id = str(parsed["install_id"])
	if install_id.is_empty():
		install_id = Wire.random_hex(16)
		_new_install = true
		_write_install(false)

func _write_install(device_reported: bool) -> void:
	if _install_path.is_empty():
		return
	DirAccess.make_dir_recursive_absolute(storage_dir)
	var f := FileAccess.open(_install_path, FileAccess.WRITE)
	if f == null:
		return
	f.store_string(JSON.stringify({"install_id": install_id, "device_reported": device_reported}))
	f.close()

func _device_reported() -> bool:
	if not FileAccess.file_exists(_install_path):
		return false
	var f := FileAccess.open(_install_path, FileAccess.READ)
	if f == null:
		return false
	var parsed = JSON.parse_string(f.get_as_text())
	f.close()
	return typeof(parsed) == TYPE_DICTIONARY and bool(parsed.get("device_reported", false))

func _maybe_device_info() -> void:
	if not configured or consent == null or not consent.effective("diagnostics"):
		return
	if _device_reported():
		return
	var device_type := "desktop"
	if OS.has_feature("web"):
		device_type = "web"
	elif OS.has_feature("mobile"):
		device_type = "mobile"
	var data := {"device_type": device_type, "os_family": platform}
	if _queue_record("device_info", data, "diagnostics"):
		_write_install(true)

func _maybe_device_snapshot() -> void:
	if not configured or consent == null or not consent.effective("diagnostics"):
		return
	if _snapshot_sent:
		return
	if _queue_record("device_snapshot", _device_snapshot_data(), "diagnostics"):
		_snapshot_sent = true

func _device_snapshot_data() -> Dictionary:
	var raw = {}
	if device_snapshot_hook.is_valid():
		var injected = device_snapshot_hook.call()
		if typeof(injected) == TYPE_DICTIONARY:
			raw = injected
	else:
		raw = _collect_device_snapshot()
	return _clean_device_snapshot(raw)

func _collect_device_snapshot() -> Dictionary:
	var out: Dictionary = {}
	out["os_version"] = _safe_call(OS, "get_version", "")
	out["device_model"] = _safe_call(OS, "get_model_name", "")
	out["cpu_name"] = _safe_call(OS, "get_processor_name", "")
	out["cpu_cores"] = _safe_call(OS, "get_processor_count", 0)
	var mem = _safe_call(OS, "get_memory_info", {})
	if typeof(mem) == TYPE_DICTIONARY:
		out["ram_bucket"] = _ram_bucket(int(mem.get("physical", 0)))
	out["gpu_name"] = _safe_call(RenderingServer, "get_video_adapter_name", "")
	out["gpu_vendor"] = _safe_call(RenderingServer, "get_video_adapter_vendor", "")
	out["gpu_type"] = _gpu_type(_safe_call(RenderingServer, "get_video_adapter_type", 0))
	out["graphics_api_version"] = _safe_call(RenderingServer, "get_video_adapter_api_version", "")
	out["graphics_api"] = _graphics_api()
	out["renderer"] = _renderer()
	var screen_size = _safe_call(DisplayServer, "screen_get_size", Vector2i.ZERO)
	if screen_size is Vector2i:
		out["screen_w"] = (screen_size as Vector2i).x
		out["screen_h"] = (screen_size as Vector2i).y
	out["screen_scale"] = _safe_call(DisplayServer, "screen_get_scale", 0.0)
	out["screen_dpi"] = _safe_call(DisplayServer, "screen_get_dpi", 0)
	var refresh = _safe_call(DisplayServer, "screen_get_refresh_rate", -1.0)
	if (typeof(refresh) == TYPE_FLOAT or typeof(refresh) == TYPE_INT) and float(refresh) > 0.0:
		out["refresh_hz"] = int(round(float(refresh)))
	var window_size = _safe_call(DisplayServer, "window_get_size", Vector2i.ZERO)
	if window_size is Vector2i:
		out["window_w"] = (window_size as Vector2i).x
		out["window_h"] = (window_size as Vector2i).y
	out["vsync"] = _vsync_mode(_safe_call(DisplayServer, "window_get_vsync_mode", -1))
	return out

func _safe_call(obj, method: String, fallback):
	if obj != null and obj.has_method(method):
		return obj.call(method)
	return fallback

func _ram_bucket(physical_bytes: int) -> String:
	if physical_bytes <= 0:
		return ""
	var gib := float(physical_bytes) / 1073741824.0
	if gib < 3.5:
		return "<4GB"
	if gib < 7.5:
		return "4-8GB"
	if gib < 15.5:
		return "8-16GB"
	if gib < 31.5:
		return "16-32GB"
	return "32GB+"

func _gpu_type(raw) -> String:
	match int(raw):
		1:
			return "integrated"
		2:
			return "discrete"
		3:
			return "virtual"
		4:
			return "cpu"
	return ""

func _graphics_api() -> String:
	var driver := ""
	if RenderingServer.has_method("get_current_rendering_driver_name"):
		driver = str(RenderingServer.call("get_current_rendering_driver_name")).to_lower()
	if driver.is_empty():
		return ""
	match driver:
		"vulkan":
			return "vulkan"
		"d3d12":
			return "d3d12"
		"metal":
			return "metal"
		"opengl3", "opengl3_es", "opengl3_angle":
			return "opengl3"
	if driver.begins_with("opengl3"):
		return "opengl3"
	return "other"

func _renderer() -> String:
	var method := ""
	if RenderingServer.has_method("get_current_rendering_method"):
		method = str(RenderingServer.call("get_current_rendering_method")).to_lower()
	if method.is_empty():
		method = str(ProjectSettings.get_setting("rendering/renderer/rendering_method", "")).to_lower()
	if SNAPSHOT_RENDERERS.has(method):
		return method
	return ""

func _vsync_mode(raw) -> String:
	match int(raw):
		0:
			return "disabled"
		1:
			return "enabled"
		2:
			return "adaptive"
		3:
			return "mailbox"
	return ""

func _clean_device_snapshot(raw: Dictionary) -> Dictionary:
	var out: Dictionary = {}
	for key in SNAPSHOT_STRING_KEYS:
		if raw.has(key) and typeof(raw[key]) == TYPE_STRING:
			var text := str(raw[key]).strip_edges()
			if not text.is_empty() and text != "GenericDevice":
				out[key] = Queue.truncate_bytes(text, Queue.MAX_STRING_BYTES)
	_enums(out, raw, "ram_bucket", SNAPSHOT_RAM_BUCKETS)
	_enums(out, raw, "gpu_type", SNAPSHOT_GPU_TYPES)
	_enums(out, raw, "graphics_api", SNAPSHOT_GRAPHICS_APIS)
	_enums(out, raw, "renderer", SNAPSHOT_RENDERERS)
	_enums(out, raw, "vsync", SNAPSHOT_VSYNC_MODES)
	_int_field(out, raw, "cpu_cores", 1, 1024)
	_int_field(out, raw, "screen_w", 1, 65536)
	_int_field(out, raw, "screen_h", 1, 65536)
	_int_field(out, raw, "window_w", 1, 65536)
	_int_field(out, raw, "window_h", 1, 65536)
	_int_field(out, raw, "screen_dpi", 1, 10000)
	_int_field(out, raw, "refresh_hz", 1, 10000)
	if raw.has("screen_scale") and (typeof(raw["screen_scale"]) == TYPE_INT or typeof(raw["screen_scale"]) == TYPE_FLOAT):
		var scale := float(raw["screen_scale"])
		if is_finite(scale) and scale > 0.0 and scale <= 10.0:
			out["screen_scale"] = scale
	return out

func _enums(out: Dictionary, raw: Dictionary, key: String, allowed: Array) -> void:
	if not raw.has(key) or typeof(raw[key]) != TYPE_STRING:
		return
	var value := str(raw[key]).strip_edges()
	if allowed.has(value):
		out[key] = value

func _int_field(out: Dictionary, raw: Dictionary, key: String, min_value: int, max_value: int) -> void:
	if not raw.has(key):
		return
	var kind := typeof(raw[key])
	if kind != TYPE_INT and kind != TYPE_FLOAT:
		return
	var value := float(raw[key])
	if not is_finite(value) or value < float(min_value):
		return
	out[key] = min(int(round(value)), max_value)

func _save_session(clean: bool) -> void:
	if _session_path.is_empty():
		return
	DirAccess.make_dir_recursive_absolute(storage_dir)
	var f := FileAccess.open(_session_path, FileAccess.WRITE)
	if f == null:
		return
	f.store_string(JSON.stringify({
		"app_run_id": app_run_id,
		"clean": clean,
		"last_screen": _last_screen,
		"breadcrumbs": _breadcrumbs,
	}))
	f.close()

func _handle_previous_session() -> void:
	_breadcrumbs = []
	_last_screen = ""
	if FileAccess.file_exists(_session_path):
		var f := FileAccess.open(_session_path, FileAccess.READ)
		if f != null:
			var prev = JSON.parse_string(f.get_as_text())
			f.close()
			if typeof(prev) == TYPE_DICTIONARY and not bool(prev.get("clean", false)):
				if consent.effective("diagnostics"):
					var prev_run := str(prev.get("app_run_id", ""))
					if prev_run.length() == 32:
						var bcs = prev.get("breadcrumbs", [])
						if typeof(bcs) != TYPE_ARRAY:
							bcs = []
						_queue_record("unclean_exit", {
							"previous_app_run_id": prev_run,
							"last_screen": str(prev.get("last_screen", "")),
							"breadcrumbs": bcs,
						}, "diagnostics")
	_save_session(false)

func _load_delete_pending() -> void:
	_delete_pending = []
	if FileAccess.file_exists(_delete_path):
		var f := FileAccess.open(_delete_path, FileAccess.READ)
		if f != null:
			var parsed = JSON.parse_string(f.get_as_text())
			f.close()
			if typeof(parsed) == TYPE_DICTIONARY and typeof(parsed.get("install_ids", null)) == TYPE_ARRAY:
				for id in parsed["install_ids"]:
					if typeof(id) == TYPE_STRING and not str(id).is_empty() and not _delete_pending.has(str(id)):
						_delete_pending.append(str(id))

func _save_delete_pending() -> void:
	if _delete_path.is_empty():
		return
	DirAccess.make_dir_recursive_absolute(storage_dir)
	var f := FileAccess.open(_delete_path, FileAccess.WRITE)
	if f == null:
		return
	f.store_string(JSON.stringify({"install_ids": _delete_pending}))
	f.close()

func _save_queue() -> void:
	if queue != null and not _queue_path.is_empty():
		queue.save(_queue_path)

# ---------------------------------------------------------------------------
# Consent API

func first_run_needed() -> bool:
	if not configured or consent == null:
		return false
	return consent.first_run_needed()

func submit_first_run_consent(diagnostics: bool, analytics: bool) -> void:
	if not configured or consent == null:
		return
	consent.submit_first_run(diagnostics, analytics)
	_apply_consent()
	save_queue_state()

func set_diagnostics(enabled: bool) -> void:
	if not configured or consent == null:
		return
	consent.set_choice("diagnostics", enabled)
	_apply_consent()
	save_queue_state()

func set_analytics(enabled: bool) -> void:
	if not configured or consent == null:
		return
	consent.set_choice("analytics", enabled)
	_apply_consent()
	save_queue_state()

func _apply_consent() -> void:
	_update_enabled()
	if consent.effective("diagnostics"):
		if not _log_owned and LogSink.install():
			_log_owned = true
		if not _run_started and not _run_ended:
			_run_started = true
			_queue_record("run_start", {}, "diagnostics")
		_maybe_device_info()
		_maybe_device_snapshot()
	else:
		_snapshot_sent = false
		if queue != null:
			queue.purge_class("diagnostics")
		if _log_owned:
			LogSink.uninstall()
			_log_owned = false
	if not consent.effective("analytics"):
		if queue != null:
			queue.purge_class("analytics")
	_save_queue()

func save_queue_state() -> void:
	_save_queue()

# ---------------------------------------------------------------------------
# Public telemetry API

func _class_available(typ: String, cls: String) -> bool:
	if not configured or consent == null:
		return false
	if cls == "feedback":
		return true
	if cls == "diagnostics":
		return DIAGNOSTIC_TYPES.has(typ) and consent.effective("diagnostics")
	if cls == "analytics":
		if not consent.available("analytics") or not consent.effective("analytics"):
			return false
		return _validate_analytics(typ)
	return false

func _validate_analytics(typ: String) -> bool:
	if typ == "screen_view":
		return true
	if typ == "funnel_step":
		return true
	if typ == "feedback.shown":
		return true
	return typ.begins_with("game.") and _find_event_decl(typ) != null

func _find_event_decl(name: String):
	var client := _client_section()
	var events = client.get("events", [])
	if typeof(events) == TYPE_ARRAY:
		for e in events:
			if typeof(e) == TYPE_DICTIONARY and str(e.get("name", "")) == name:
				return e
	var top = manifest.get("events", [])
	if typeof(top) == TYPE_ARRAY:
		for e in top:
			if typeof(e) == TYPE_DICTIONARY and str(e.get("name", "")) == name:
				return e
	return null

func _validate_prop(field: Dictionary, value) -> bool:
	var ftype := str(field.get("type", ""))
	match ftype:
		"bool":
			return typeof(value) == TYPE_BOOL
		"int":
			return typeof(value) == TYPE_INT
		"float":
			return typeof(value) == TYPE_INT or typeof(value) == TYPE_FLOAT
		"string":
			if typeof(value) != TYPE_STRING:
				return false
			var max_len := int(field.get("max_len", 256))
			return str(value).length() <= max_len and Queue.static_bytes(str(value)) <= Queue.MAX_STRING_BYTES
		"enum":
			if typeof(value) != TYPE_STRING:
				return false
			return field.get("values", []).has(value)
	return false

func _record_context() -> Dictionary:
	var room := str(client_context.get("room_id", ""))
	var match_id := str(client_context.get("match_id", ""))
	var round_num := int(client_context.get("round", -1))
	return {
		"game_version": game_version,
		"platform": platform,
		"app_run_id": app_run_id,
		"install_id": install_id,
		"room_id": null if room.is_empty() else room,
		"match_id": null if match_id.is_empty() else match_id,
		"round": null if round_num < 0 else round_num,
	}

func _scrub_text(text: String) -> String:
	return _redactor.scrub_text(text)

func _scrub_value(value, key: String = ""):
	match typeof(value):
		TYPE_STRING:
			var s := _scrub_text(str(value))
			var limit := Queue.MAX_MESSAGE_BYTES if key == "message" else Queue.MAX_STRING_BYTES
			return Queue.truncate_bytes(s, limit)
		TYPE_ARRAY:
			var out: Array = []
			for item in value:
				out.append(_scrub_value(item, ""))
			return out
		TYPE_DICTIONARY:
			var d: Dictionary = {}
			for k in value.keys():
				d[str(k)] = _scrub_value(value[k], str(k))
			return d
		_:
			return value

func _queue_record(typ: String, data: Dictionary, cls: String, anonymous := false, max_lens := {}) -> bool:
	if not configured or queue == null:
		return false
	if not _class_available(typ, cls):
		return false
	var scrubbed
	if typ == "feedback.submitted" and typeof(data.get("answers", null)) == TYPE_DICTIONARY:
		var raw_answers: Dictionary = data["answers"]
		var rest: Dictionary = data.duplicate(true)
		rest.erase("answers")
		var scrubbed_rest = _scrub_value(rest)
		scrubbed = scrubbed_rest if typeof(scrubbed_rest) == TYPE_DICTIONARY else {}
		var answers_out: Dictionary = {}
		for k in raw_answers.keys():
			var key := str(k)
			var val = raw_answers[k]
			if typeof(val) == TYPE_STRING:
				var text := _scrub_text(String(val))
				if max_lens.has(key):
					var limit := int(max_lens[key])
					if text.length() > limit:
						text = text.substr(0, limit)
				answers_out[key] = text
			else:
				answers_out[key] = val
		scrubbed["answers"] = answers_out
	else:
		scrubbed = _scrub_value(data)
	var ctx := _record_context()
	if anonymous:
		ctx["install_id"] = Wire.random_hex(16)
		ctx["app_run_id"] = Wire.random_hex(16)
		ctx["room_id"] = null
		ctx["match_id"] = null
		ctx["round"] = null
	var record := {
		"record_id": Wire.random_hex(16),
		"type": typ,
		"time": _now_ms(),
		"game_id": game_id,
		"server_id": server_id,
		"context": ctx,
		"data": scrubbed,
	}
	var fitted: Dictionary = Queue.fit_record(record)
	if fitted.is_empty():
		queue.record_drop("oversize", 1)
		_save_queue()
		return false
	queue.push(fitted, cls)
	client_counts[typ] = int(client_counts.get(typ, 0)) + 1
	_save_queue()
	return true

func screen(name: String, extra: Dictionary = {}) -> bool:
	if not configured or consent == null or not consent.effective("analytics"):
		return false
	var client := _client_section()
	var screens = client.get("screens", [])
	if typeof(screens) != TYPE_ARRAY or not screens.has(name):
		return false
	var data := {"screen": name}
	for k in extra.keys():
		if str(k) == "previous":
			var prev = extra[k]
			if typeof(prev) != TYPE_STRING or not screens.has(prev):
				return false
			data["previous"] = prev
		else:
			return false
	_last_screen = name
	_save_session(false)
	return _queue_record("screen_view", data, "analytics")

func funnel(step: String, extra: Dictionary = {}) -> bool:
	if not configured or consent == null or not consent.effective("analytics"):
		return false
	var client := _client_section()
	var steps = client.get("funnel", [])
	if typeof(steps) != TYPE_ARRAY or not steps.has(step):
		return false
	if not extra.is_empty():
		return false
	return _queue_record("funnel_step", {"step": step}, "analytics")

func client_event(name: String, props: Dictionary = {}) -> bool:
	if not configured or consent == null or not consent.effective("analytics"):
		return false
	if not name.begins_with("game."):
		return false
	var decl = _find_event_decl(name)
	if decl == null:
		return false
	var declared = decl.get("props", {})
	if typeof(declared) != TYPE_DICTIONARY:
		declared = {}
	for k in props.keys():
		if not declared.has(str(k)):
			return false
		if not _validate_prop(declared[str(k)], props[k]):
			return false
	return _queue_record(name, props, "analytics")

func _is_hex32(value) -> bool:
	if typeof(value) != TYPE_STRING:
		return false
	var s: String = value
	if s.length() != 32:
		return false
	for i in range(32):
		var c := s.unicode_at(i)
		if not ((c >= 48 and c <= 57) or (c >= 97 and c <= 102)):
			return false
	return true

func _activity_ok(activity) -> bool:
	if typeof(activity) != TYPE_STRING or String(activity).is_empty():
		return false
	var acts = manifest.get("activities", [])
	if typeof(acts) != TYPE_ARRAY or acts.is_empty():
		return false
	for a in acts:
		if typeof(a) == TYPE_DICTIONARY and str(a.get("id", "")) == String(activity):
			return true
	return false

func feedback(form_id: String, answers: Dictionary, context: Dictionary = {}) -> bool:
	if not configured or manifest.is_empty():
		return false
	if typeof(context) != TYPE_DICTIONARY:
		return false
	var form := Schema.find_feedback_form(manifest, form_id)
	if form.is_empty():
		return false
	var checked := Schema.validate_feedback_answers(form, answers)
	if not bool(checked.get("ok", false)):
		return false
	var data: Dictionary = {
		"form": form_id,
		"version": int(form.get("version", 0)),
		"answers": checked["answers"],
	}
	var activity = context.get("activity", null)
	if activity != null:
		if not _activity_ok(activity):
			return false
		data["activity"] = String(activity)
	var prompt_id = context.get("prompt_id", null)
	if prompt_id != null:
		if not _is_hex32(prompt_id):
			return false
		data["prompt_id"] = String(prompt_id)
	var max_lens: Dictionary = {}
	for q in form.get("questions", []):
		if typeof(q) == TYPE_DICTIONARY and str(q.get("type", "")) == "string":
			max_lens[str(q.get("key", ""))] = int(q.get("max_len", 0))
	var anonymous := bool(form.get("anonymous", false))
	return _queue_record("feedback.submitted", data, "feedback", anonymous, max_lens)

func feedback_shown(form_id: String, context: Dictionary = {}) -> String:
	if not configured or manifest.is_empty():
		return ""
	if typeof(context) != TYPE_DICTIONARY:
		return ""
	var form := Schema.find_feedback_form(manifest, form_id)
	if form.is_empty():
		return ""
	var prompt_id = context.get("prompt_id", null)
	if prompt_id == null:
		prompt_id = Wire.random_hex(16)
	elif not _is_hex32(prompt_id):
		return ""
	var data: Dictionary = {
		"form": form_id,
		"version": int(form.get("version", 0)),
		"prompt_id": String(prompt_id),
	}
	var activity = context.get("activity", null)
	if activity != null:
		if not _activity_ok(activity):
			return ""
		data["activity"] = String(activity)
	var anonymous := bool(form.get("anonymous", false))
	if not _queue_record("feedback.shown", data, "analytics", anonymous):
		return ""
	return String(prompt_id)

func connection_failed(stage: String, reason: String, elapsed_ms: int) -> bool:
	return _queue_record("connection_failed", {
		"stage": stage, "reason": reason, "elapsed_ms": elapsed_ms, "attempt": 1,
	}, "diagnostics")

func disconnected(reason: String, initiated_by: String) -> bool:
	return _queue_record("disconnect", {"reason": reason, "initiated_by": initiated_by}, "diagnostics")

func load_time(stage: String, ms: int) -> bool:
	return _queue_record("load_time", {"stage": stage, "ms": ms}, "diagnostics")

func breadcrumb(kind: String, name: String, data: Dictionary = {}) -> void:
	if not configured:
		return
	_breadcrumbs.append({"kind": kind, "name": name, "data": _scrub_value(data)})
	while _breadcrumbs.size() > MAX_BREADCRUMBS:
		_breadcrumbs.pop_front()
	_save_session(not _run_ended)

func set_match_context(room_id: String, match_id: String, round_num: int) -> void:
	if not configured:
		return
	client_context = {"room_id": room_id, "match_id": match_id, "round": round_num}

func set_server_id(new_server_id: String) -> void:
	if not configured:
		return
	if new_server_id.is_empty():
		return
	server_id = new_server_id
	client_server_id = new_server_id

func redact(value: String) -> void:
	if not configured or value.is_empty():
		return
	_redactor.add(value)

func flush() -> void:
	if not configured:
		return
	_pump()

func client_flush() -> void:
	flush()

func forget_this_device() -> void:
	if not configured:
		return
	var old_id := install_id
	if not old_id.is_empty() and not _delete_pending.has(old_id):
		_delete_pending.append(old_id)
		_save_delete_pending()
	if queue != null:
		queue.clear()
		_save_queue()
	_breadcrumbs.clear()
	_snapshot_sent = false
	install_id = Wire.random_hex(16)
	_new_install = true
	_write_install(false)
	_save_session(false)
	_delete_attempt = 0
	_delete_next_ms = 0
	flatten_and_pump()

func flatten_and_pump() -> void:
	if not configured:
		return
	_pump()

# ---------------------------------------------------------------------------
# Lifecycle notifications

func _notification(what: int) -> void:
	if what == NOTIFICATION_WM_CLOSE_REQUEST:
		_mark_clean_exit("quit")
	elif what == NOTIFICATION_APPLICATION_PAUSED:
		_mark_clean_exit("background")
	elif what == NOTIFICATION_EXIT_TREE:
		if configured and not _run_ended:
			_mark_clean_exit("quit")

func _mark_clean_exit(reason: String) -> void:
	if not configured or _run_ended:
		return
	_run_ended = true
	if consent != null and consent.effective("diagnostics"):
		_queue_record("run_end", {"reason": reason}, "diagnostics")
	_save_queue()
	_save_session(true)
	# Best-effort non-blocking flush before the process exits.
	_pump()

func shutdown_gracefully() -> void:
	if configured:
		_mark_clean_exit("shutdown")
	configured = false
	state = "closed"
	if _log_owned:
		LogSink.uninstall()
		_log_owned = false
	state_changed.emit(state)

func status() -> Dictionary:
	var queued := {"diagnostics": 0, "analytics": 0, "feedback": 0, "total": 0}
	var dropped := {}
	var total_dropped := 0
	if queue != null:
		var cc: Dictionary = queue.class_counts()
		queued = {"diagnostics": int(cc.get("diagnostics", 0)), "analytics": int(cc.get("analytics", 0)), "feedback": int(cc.get("feedback", 0)), "total": queue.count()}
		dropped = queue.dropped.duplicate(true)
		total_dropped = queue.total_dropped
	var eff := {"diagnostics": false, "analytics": false}
	if consent != null:
		eff = {"diagnostics": consent.effective("diagnostics"), "analytics": consent.effective("analytics")}
	return {
		"role": "client",
		"configured": configured,
		"state": state,
		"url": "",
		"endpoint": endpoint,
		"game_id": game_id,
		"server_id": server_id,
		"addon_version": Wire.ADDON_VERSION,
		"addon_commit": BuildInfo.commit(),
		"schema_hash": "",
		"capabilities": {},
		"queued": queued,
		"dropped": dropped,
		"total_dropped": total_dropped,
		"in_flight": 1 if _sending else 0,
		"last_error": _last_error,
		"noops": {},
		"install_id": install_id,
		"app_run_id": app_run_id,
		"consent": eff,
		"next_send_ms": _next_send_ms,
	}

# ---------------------------------------------------------------------------
# Main loop: log sink polling, frame rate windows, transport pump

func _process(delta: float) -> void:
	if not configured:
		return
	var now := _now_ms()
	if _log_owned:
		_poll_log_sink(now)
	_capture_frame(delta, now)
	_pump()

func _poll_log_sink(now_ms: int) -> void:
	if not LogSink.is_active() or consent == null or not consent.effective("diagnostics"):
		return
	var errs: Array = LogSink.poll_errors(32)
	for e in errs:
		if typeof(e) != TYPE_DICTIONARY:
			continue
		var stack: Array = []
		var raw_stack = e.get("stack", [])
		if typeof(raw_stack) == TYPE_ARRAY:
			for frame in raw_stack:
				if stack.size() >= 24:
					break
				stack.append(Queue.truncate_bytes(str(frame), Queue.MAX_STRING_BYTES))
		var message := str(e.get("message", ""))
		if message.is_empty():
			message = str(e.get("code", "error"))
		var kind := "script_error" if not stack.is_empty() else "engine_error"
		var fp := _fingerprint(kind, stack, message)
		var bcs: Array = []
		for b in _breadcrumbs:
			bcs.append(b)
		_queue_record("error", {
			"kind": kind,
			"message": message,
			"function": str(e.get("function", "")),
			"file": str(e.get("file", "")),
			"line": int(e.get("line", 0)),
			"fingerprint": fp,
			"occurrences": 1,
			"stack": stack,
			"breadcrumbs": bcs,
		}, "diagnostics")
	_save_queue()

func _fingerprint(kind: String, stack: Array, message: String) -> String:
	var parts: Array = [kind.to_lower()]
	var kept := 0
	for frame in stack:
		if kept >= 5:
			break
		var norm := str(frame).strip_edges().to_lower()
		if not norm.is_empty():
			parts.append(norm)
			kept += 1
	var templated := message.strip_edges().to_lower()
	while templated.length() > 120:
		templated = templated.substr(0, templated.length() - 1)
	parts.append(templated)
	var ctx := HashingContext.new()
	ctx.start(HashingContext.HASH_SHA256)
	ctx.update("\n".join(parts).to_utf8_buffer())
	return ctx.finish().hex_encode().substr(0, 16)

func _capture_frame(delta: float, now_ms: int) -> void:
	if consent == null or not consent.effective("diagnostics"):
		return
	if _frame_window_start_ms == 0:
		_frame_window_start_ms = now_ms
		_frame_times.clear()
	var dt_ms := delta * 1000.0
	if dt_ms > 0.0:
		_frame_times.append(dt_ms)
		if _frame_times.size() > 2048:
			_frame_times.pop_front()
	if now_ms - _frame_window_start_ms >= FRAME_WINDOW_MS and not _frame_times.is_empty():
		var sorted: Array = _frame_times.duplicate()
		sorted.sort()
		var n := sorted.size()
		var p50 := float(sorted[int(min(n - 1, floor(n * 0.5)))])
		var p95 := float(sorted[int(min(n - 1, floor(n * 0.95)))])
		var worst := 0.0
		for v in sorted:
			if float(v) > worst:
				worst = float(v)
		var window_s := float(now_ms - _frame_window_start_ms) / 1000.0
		var scene := "unknown"
		var loop := Engine.get_main_loop()
		if loop is SceneTree and (loop as SceneTree).current_scene != null:
			scene = str((loop as SceneTree).current_scene.name)
		_queue_record("frame_rate", {
			"scene": scene,
			"window_s": window_s,
			"frames": n,
			"fps_p50": 1000.0 / p50 if p50 > 0.0 else 0.0,
			"fps_p95": 1000.0 / p95 if p95 > 0.0 else 0.0,
			"worst_frame_ms": worst,
		}, "diagnostics")
		_save_queue()
		_frame_times.clear()
		_frame_window_start_ms = now_ms

# ---------------------------------------------------------------------------
# Transport pump and responses

func _backoff_delay_s(attempt: int) -> float:
	var exp := max(attempt - 1, 0)
	var base := min(BACKOFF_CAP_S, BACKOFF_BASE_S * pow(2.0, exp))
	var jitter := 0.8 + randf() * 0.4
	return min(BACKOFF_CAP_S, base * jitter)

func _pump() -> void:
	if not configured:
		return
	var guard := 0
	while guard < MAX_PUMPS:
		guard += 1
		if _sending:
			return
		var now := _now_ms()
		# Deletion requests retry independently of telemetry backoff.
		if not _delete_pending.is_empty() and now >= _delete_next_ms:
			_start_delete(now)
			if _sending:
				return
			continue
		if now < _next_send_ms:
			return
		var entries: Array = []
		var split := false
		if not _split_batches.is_empty():
			var next = _split_batches.pop_front()
			entries = next.get("entries", [])
			split = bool(next.get("split", true))
		else:
			if queue == null or queue.count() == 0:
				return
			entries = queue.take_batch(MAX_BATCH_RECORDS, MAX_BATCH_BYTES)
			split = false
		if entries.is_empty():
			continue
		_start_telemetry(entries, split)

func _start_delete(now_ms: int) -> void:
	var target := str(_delete_pending[0])
	var body := JSON.stringify({
		"schema": 1,
		"op": "delete_install",
		"game_id": game_id,
		"install_id": target,
	})
	_sending = true
	_inflight_kind = "delete"
	_inflight_delete_id = target
	_inflight_entries = []
	transport.deliver(endpoint + "/telemetry", body, Callable(self, "_on_response").bind("delete"))

func _start_telemetry(entries: Array, split: bool) -> void:
	_save_queue()
	var recs: Array = []
	for e in entries:
		recs.append(e.get("record", {}))
	var body := JSON.stringify({
		"schema": 1,
		"game_id": game_id,
		"sent_at": _now_ms(),
		"records": recs,
	})
	body = _scrub_text(body)
	_sending = true
	_inflight_kind = "telemetry"
	_inflight_entries = entries
	_inflight_split = split
	_inflight_delete_id = ""
	transport.deliver(endpoint + "/telemetry", body, Callable(self, "_on_response").bind("telemetry"))

func _on_response(code: int, retry_after: int, text: String, kind: String) -> void:
	_sending = false
	var now := _now_ms()
	if kind == "delete":
		_handle_delete_response(code, retry_after, now)
		return
	var entries := _inflight_entries
	var split := _inflight_split
	_inflight_entries = []
	_inflight_split = false
	if entries.is_empty():
		return
	if code == 202 or code == 200:
		if code == 200 and queue != null and not text.is_empty():
			var parser := JSON.new()
			if parser.parse(text) == OK and typeof(parser.data) == TYPE_DICTIONARY:
				var rejected = parser.data.get("rejected", null)
				if typeof(rejected) == TYPE_ARRAY and not rejected.is_empty():
					queue.record_drop("rejected", rejected.size())
		_backoff_attempt = 0
		_next_send_ms = 0
		_last_error = ""
		_save_queue()
	elif code == 429:
		var wait_s := retry_after if retry_after > 0 else 1
		_next_send_ms = now + wait_s * 1000
		_last_error = "rate_limited"
		_requeue_entries(entries, split)
		_save_queue()
	elif code == 413:
		_handle_413(entries, split)
		_save_queue()
	elif code == 400 or code == 405 or code == 415:
		if queue != null:
			queue.record_drop("rejected_%d" % code, entries.size())
		_last_error = "rejected_%d" % code
		_next_send_ms = 0
		_save_queue()
	else:
		_requeue_entries(entries, split)
		_backoff_attempt += 1
		_next_send_ms = now + int(_backoff_delay_s(_backoff_attempt) * 1000.0)
		_last_error = "http_%d" % code if code > 0 else "offline"
		_save_queue()

func _requeue_entries(entries: Array, split: bool) -> void:
	if split:
		_split_batches.push_front({"entries": entries, "split": true})
	elif queue != null:
		queue.prepend(entries)

func _handle_413(entries: Array, split: bool) -> void:
	if entries.size() <= 1:
		if queue != null:
			queue.record_drop("too_large", entries.size())
		_next_send_ms = 0
		return
	if split:
		# Already split once: drop the largest record and keep the rest.
		var largest := 0
		var largest_size := -1
		for i in range(entries.size()):
			var size: int = Queue.record_bytes(entries[i].get("record", {}))
			if size > largest_size:
				largest_size = size
				largest = i
		entries.remove_at(largest)
		if queue != null:
			queue.record_drop("too_large", 1)
		if not entries.is_empty():
			_split_batches.push_front({"entries": entries, "split": true})
		_next_send_ms = 0
		return
	var half: int = int(entries.size() / 2)
	var first: Array = entries.slice(0, half)
	var second: Array = entries.slice(half)
	_split_batches.push_front({"entries": second, "split": true})
	_split_batches.push_front({"entries": first, "split": true})
	_next_send_ms = 0

func _handle_delete_response(code: int, retry_after: int, now_ms: int) -> void:
	var target := _inflight_delete_id
	_inflight_delete_id = ""
	if code == 202 or code == 200:
		_delete_pending.erase(target)
		_delete_attempt = 0
		_delete_next_ms = 0
		_save_delete_pending()
	elif code == 429:
		_delete_next_ms = now_ms + (retry_after if retry_after > 0 else 1) * 1000
	elif code == 400 or code == 405 or code == 415:
		# Permanent rejection: do not retry forever.
		_delete_pending.erase(target)
		_save_delete_pending()
	else:
		_delete_attempt += 1
		_delete_next_ms = now_ms + int(_backoff_delay_s(_delete_attempt) * 1000.0)
