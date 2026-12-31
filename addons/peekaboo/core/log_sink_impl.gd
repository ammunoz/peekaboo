extends Logger

# Logger implementation loaded only on Godot 4.5+ (OS.add_logger exists there).
# Logger callbacks may run on any thread: use a mutex ring and never print.

const RING_CAP := 128

var _mutex := Mutex.new()
var _ring: Array = []
var _total := 0
var _muted_thread_id := -1
var _muted_errors := 0

func _now_ms() -> int:
	return int(Time.get_unix_time_from_system() * 1000.0)

func _push_error(function, file, line, code, rationale, editor_notify, error_type, script_backtraces) -> void:
	_mutex.lock()
	if _muted_thread_id >= 0 and OS.get_thread_caller_id() == _muted_thread_id:
		_muted_errors += 1
		_mutex.unlock()
		return
	_mutex.unlock()
	var stack: Array = []
	if typeof(script_backtraces) == TYPE_ARRAY:
		for bt in script_backtraces:
			if stack.size() >= 24:
				break
			var text := ""
			if typeof(bt) == TYPE_STRING or typeof(bt) == TYPE_STRING_NAME:
				text = str(bt)
			elif bt != null and bt.has_method("format"):
				text = str(bt.call("format"))
			else:
				text = str(bt)
			if not text.is_empty():
				stack.append(text)
	var entry := {
		"at_ms": _now_ms(),
		"kind": "error",
		"message": str(rationale if rationale != null and str(rationale) != "" else code),
		"function": str(function),
		"file": str(file),
		"line": int(line),
		"code": str(code),
		"error_type": int(error_type),
		"stack": stack,
	}
	_mutex.lock()
	_ring.append(entry)
	while _ring.size() > RING_CAP:
		_ring.pop_front()
	_total += 1
	_mutex.unlock()

func _log_error(function = "", file = "", line = 0, code = "", rationale = "", editor_notify = false, error_type = 0, script_backtraces = []) -> void:
	_push_error(function, file, line, code, rationale, editor_notify, error_type, script_backtraces)

func _log_message(message = "", error = false) -> void:
	# Never print. Only error-level entries are kept (below).
	if error:
		_push_error("", "", 0, "", message, false, 0, [])

func poll_errors(max_n: int = 128) -> Array:
	var out: Array = []
	_mutex.lock()
	while out.size() < max_n and not _ring.is_empty():
		out.append(_ring.pop_front())
	_mutex.unlock()
	return out

func clear() -> void:
	_mutex.lock()
	_ring.clear()
	_mutex.unlock()

func total_seen() -> int:
	_mutex.lock()
	var n := _total
	_mutex.unlock()
	return n

func set_muted_thread(thread_id: int) -> void:
	_mutex.lock()
	_muted_thread_id = thread_id
	_mutex.unlock()

func clear_muted_thread() -> void:
	_mutex.lock()
	_muted_thread_id = -1
	_mutex.unlock()

func muted_errors() -> int:
	_mutex.lock()
	var n := _muted_errors
	_mutex.unlock()
	return n
