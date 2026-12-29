extends RefCounted

# Command registry, dispatch and result cache.
# Handlers receive the command dictionary (command_id, name, target, args,
# issued_at_ms, deadline_ms, timeout_ms, attempt) and return a Dictionary:
#   {"status":"ok|error|rejected", "code":"", "message":"", "data": {...}}
# or {"pending": true} to defer until complete_command(command_id, result).
# The last 128 results are cached by command_id so retries run a handler once.

const MAX_RESULTS := 128

var _handlers: Dictionary = {}
var _pending: Dictionary = {}   # command_id -> {"deadline_ms": int, "name": String}
var _results: Dictionary = {}   # command_id -> result body
var _result_order: Array = []

func register(name: String, handler: Callable) -> Error:
	if name.is_empty() or not handler.is_valid():
		return ERR_INVALID_PARAMETER
	if _handlers.has(name):
		if _handlers[name] == handler:
			return OK
		return ERR_ALREADY_EXISTS
	_handlers[name] = handler
	return OK

func unregister(name: String) -> void:
	_handlers.erase(name)

func has_handler(name: String) -> bool:
	return _handlers.has(name)

func handler_names() -> Array:
	return _handlers.keys()

func clear() -> void:
	_handlers.clear()
	_pending.clear()
	_results.clear()
	_result_order.clear()

static func _deadline_for(command: Dictionary, now_ms: int) -> int:
	var deadline := int(command.get("deadline_ms", 0))
	if deadline > 0:
		return deadline
	var issued := int(command.get("issued_at_ms", now_ms))
	var timeout := int(command.get("timeout_ms", 5000))
	if timeout <= 0:
		timeout = 5000
	return issued + timeout

func _cache_result(body: Dictionary) -> void:
	var id := str(body.get("command_id", ""))
	if id.is_empty():
		return
	if not _results.has(id):
		_result_order.append(id)
	_results[id] = body
	while _result_order.size() > MAX_RESULTS:
		var old = _result_order.pop_front()
		_results.erase(old)

func _build_result(command_id: String, raw, now_ms: int) -> Dictionary:
	var status := "ok"
	var code := ""
	var message := ""
	var has_data := false
	var data = null
	if typeof(raw) == TYPE_DICTIONARY:
		var d: Dictionary = raw
		var s := str(d.get("status", "ok"))
		if ["ok", "error", "rejected"].has(s):
			status = s
		else:
			status = "error"
			code = str(d.get("code", "invalid_status"))
			message = str(d.get("message", "handler returned invalid status"))
		if d.has("code"):
			code = str(d["code"])
		if d.has("message"):
			message = str(d["message"])
		if d.has("data"):
			has_data = true
			data = d["data"].duplicate(true) if (typeof(d["data"]) == TYPE_DICTIONARY or typeof(d["data"]) == TYPE_ARRAY) else d["data"]
	else:
		status = "error"
		code = "invalid_return"
		message = "command handler returned a non-dictionary result"
	var body := {
		"command_id": command_id,
		"status": status,
		"code": code,
		"message": message,
		"finished_at_ms": now_ms,
	}
	if has_data:
		body["data"] = data
	return body

# Dispatch one command. Returns the command_result body to send now, or {}
# when the command is pending/deferred (or a duplicate of a pending command).
func dispatch(command: Dictionary, now_ms: int) -> Dictionary:
	var command_id := str(command.get("command_id", ""))
	if command_id.is_empty():
		return {}
	# Already completed: return the cached result (retries never re-run a handler).
	if _results.has(command_id):
		return _results[command_id].duplicate(true)
	# Already pending: wait for complete_command.
	if _pending.has(command_id):
		return {}
	var deadline_ms := _deadline_for(command, now_ms)
	if deadline_ms > 0 and now_ms > deadline_ms:
		var expired := {
			"command_id": command_id,
			"status": "rejected",
			"code": "expired",
			"message": "command deadline exceeded",
			"finished_at_ms": now_ms,
		}
		_cache_result(expired)
		return expired.duplicate(true)
	var name := str(command.get("name", ""))
	if not _handlers.has(name):
		var rejected := {
			"command_id": command_id,
			"status": "rejected",
			"code": "no_handler",
			"message": "no handler registered for command \"%s\"" % name,
			"finished_at_ms": now_ms,
		}
		_cache_result(rejected)
		return rejected.duplicate(true)
	var handler: Callable = _handlers[name]
	var ret = handler.call(command)
	if typeof(ret) == TYPE_DICTIONARY and bool(ret.get("pending", false)):
		_pending[command_id] = {"deadline_ms": deadline_ms, "name": name}
		return {}
	var body := _build_result(command_id, ret, now_ms)
	_cache_result(body)
	return body.duplicate(true)

# Finish a deferred command. Returns the result body, or {} if unknown.
func complete(command_id: String, result: Dictionary, now_ms: int) -> Dictionary:
	if command_id.is_empty() or not _pending.has(command_id):
		return {}
	if _results.has(command_id):
		_pending.erase(command_id)
		return _results[command_id].duplicate(true)
	_pending.erase(command_id)
	var body := _build_result(command_id, result, now_ms)
	_cache_result(body)
	return body.duplicate(true)

# Expire pending commands whose deadline passed. Returns result bodies to send.
func tick(now_ms: int) -> Array:
	var out: Array = []
	var expired: Array = []
	for id in _pending.keys():
		if int(_pending[id]["deadline_ms"]) <= now_ms:
			expired.append(id)
	for id in expired:
		_pending.erase(id)
		var body := {
			"command_id": id,
			"status": "rejected",
			"code": "expired",
			"message": "command deadline exceeded",
			"finished_at_ms": now_ms,
		}
		_cache_result(body)
		out.append(body.duplicate(true))
	return out

func get_cached(command_id: String) -> Dictionary:
	if _results.has(command_id):
		return _results[command_id].duplicate(true)
	return {}

func is_pending(command_id: String) -> bool:
	return _pending.has(command_id)

func pending_count() -> int:
	return _pending.size()

func result_count() -> int:
	return _results.size()
