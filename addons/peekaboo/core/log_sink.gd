extends RefCounted

# Error capture facade. Uses OS.add_logger + Logger on Godot 4.5+; on older
# engines every call is a graceful no-op (log_sink_impl.gd is never loaded).
# Use via preload.

const IMPL_PATH := "res://addons/peekaboo/core/log_sink_impl.gd"

static var _impl = null
static var _installed := false

static func supported() -> bool:
	var info := Engine.get_version_info()
	if info.has("major") and info.has("minor"):
		if int(info["major"]) > 4:
			return true
		if int(info["major"]) == 4 and int(info["minor"]) >= 5:
			return true
	return false

static func install() -> bool:
	if _installed:
		return true
	if not supported():
		return false
	if not ClassDB.class_exists("Logger"):
		return false
	if not ResourceLoader.exists(IMPL_PATH):
		return false
	var script = load(IMPL_PATH)
	if script == null:
		return false
	_impl = script.new()
	if _impl == null or not (_impl is Logger):
		_impl = null
		return false
	OS.add_logger(_impl)
	_installed = true
	return true

static func uninstall() -> void:
	if _installed and _impl != null:
		OS.remove_logger(_impl)
	_impl = null
	_installed = false

static func is_active() -> bool:
	return _installed and _impl != null

static func poll_errors(max_n: int = 128) -> Array:
	if not is_active():
		return []
	return _impl.poll_errors(max_n)

static func clear() -> void:
	if is_active():
		_impl.clear()

static func set_muted_thread(thread_id: int) -> void:
	if is_active():
		_impl.set_muted_thread(thread_id)

static func clear_muted_thread() -> void:
	if is_active():
		_impl.clear_muted_thread()

static func muted_errors() -> int:
	if not is_active():
		return 0
	return _impl.muted_errors()
