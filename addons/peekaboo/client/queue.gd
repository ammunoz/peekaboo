extends RefCounted

const Schema = preload("res://addons/peekaboo/core/schema.gd")

# Client telemetry queue.
# Bounded: <=200 records and <=256 KiB, TTL 7 days. Over capacity drops the
# oldest record by class priority: performance, then screen/funnel/custom,
# then connection, then other diagnostics, keeping errors newest.
# Persisted as a single JSON file under user://peekaboo/<game_id>/.

const CAP_RECORDS := 200
const CAP_BYTES := 256 * 1024
const TTL_MS := 7 * 24 * 60 * 60 * 1000
const MAX_RECORD_BYTES := 16 * 1024
const MAX_MESSAGE_BYTES := 1024
const MAX_STRING_BYTES := 256

var entries: Array = []
var total_dropped := 0
var dropped: Dictionary = {}
var clock: Callable = Callable()

func set_clock(fn: Callable) -> void:
	clock = fn

func _now_ms() -> int:
	if clock.is_valid():
		return int(clock.call())
	return int(Time.get_unix_time_from_system() * 1000.0)

static func static_bytes(s: String) -> int:
	return s.to_utf8_buffer().size()

static func record_bytes(record: Dictionary) -> int:
	return static_bytes(JSON.stringify(record))

static func truncate_bytes(s: String, max_bytes: int) -> String:
	if static_bytes(s) <= max_bytes:
		return s
	# A character is at least one byte, so this first cut keeps the loop short.
	var out := s.substr(0, max_bytes)
	while not out.is_empty() and static_bytes(out) > max_bytes:
		out = out.substr(0, out.length() - 1)
	return out

func record_drop(reason: String, n: int = 1) -> void:
	total_dropped += n
	dropped[reason] = int(dropped.get(reason, 0)) + n

func count() -> int:
	return entries.size()

func count_class(cls: String) -> int:
	var n := 0
	for e in entries:
		if str(e.get("cls", "")) == cls:
			n += 1
	return n

func total_bytes() -> int:
	var total := 0
	for e in entries:
		total += record_bytes(e.get("record", {}))
	return total

# Drop priority: lower number is dropped first.
static func type_rank(record: Dictionary) -> int:
	var t := str(record.get("type", ""))
	if t == "frame_rate" or t == "load_time":
		return 0
	if t == "screen_view" or t == "funnel_step" or t == "feedback.shown" or t.begins_with("game."):
		return 1
	if t == "connection_failed" or t == "disconnect":
		return 2
	if t == "error" or t == "unclean_exit":
		return 4
	if t == "feedback.submitted":
		return 5
	return 3

func push(record: Dictionary, cls: String) -> void:
	var now := _now_ms()
	prune_expired(now)
	entries.append({"cls": cls, "at_ms": now, "record": record})
	_enforce_caps()

func prepend(item_list: Array) -> void:
	if item_list.is_empty():
		return
	entries = item_list.duplicate(true) + entries
	_enforce_caps()

func prune_expired(now_ms: int) -> int:
	var kept: Array = []
	var removed := 0
	for e in entries:
		var age := now_ms - int(e.get("at_ms", now_ms))
		if age > TTL_MS:
			removed += 1
		else:
			kept.append(e)
	if removed > 0:
		entries = kept
		record_drop("ttl", removed)
	return removed

func _enforce_caps() -> void:
	while entries.size() > CAP_RECORDS or total_bytes() > CAP_BYTES:
		if entries.is_empty():
			return
		var victim := -1
		var best_rank := 999
		for i in range(entries.size()):
			var rank := type_rank(entries[i].get("record", {}))
			if rank < best_rank:
				best_rank = rank
				victim = i
		if victim < 0:
			victim = 0
		entries.remove_at(victim)
		record_drop("overflow", 1)

func purge_class(cls: String) -> int:
	var kept: Array = []
	var removed := 0
	for e in entries:
		if str(e.get("cls", "")) == cls:
			removed += 1
		else:
			kept.append(e)
	if removed > 0:
		entries = kept
		record_drop("purge", removed)
	return removed

func remove_record_ids(ids: Array) -> int:
	if ids.is_empty():
		return 0
	var wanted: Dictionary = {}
	for id in ids:
		wanted[str(id)] = true
	var kept: Array = []
	var removed := 0
	for e in entries:
		var rid := str(e.get("record", {}).get("record_id", ""))
		if wanted.has(rid):
			removed += 1
		else:
			kept.append(e)
	entries = kept
	return removed

func clear() -> void:
	entries.clear()

# Take up to max_records records and max_bytes of serialised records from the
# front (oldest first). Removed from the queue; the caller requeues on failure.
func take_batch(max_records: int = 40, max_bytes: int = 32768) -> Array:
	var selected: Array = []
	var used := 0
	var budget := max_bytes - 256
	if budget < 1024:
		budget = max_bytes
	var take := 0
	for e in entries:
		if selected.size() >= max_records:
			break
		var size := record_bytes(e.get("record", {}))
		if not selected.is_empty() and used + size > budget:
			break
		selected.append(e)
		used += size
		take += 1
	if take > 0:
		entries = entries.slice(take)
	return selected

func class_counts() -> Dictionary:
	var out := {"diagnostics": 0, "analytics": 0}
	for e in entries:
		var cls := str(e.get("cls", ""))
		out[cls] = int(out.get(cls, 0)) + 1
	return out

func save(path: String) -> bool:
	var base_dir := path.get_base_dir()
	if not base_dir.is_empty():
		DirAccess.make_dir_recursive_absolute(base_dir)
	var f := FileAccess.open(path, FileAccess.WRITE)
	if f == null:
		return false
	f.store_string(JSON.stringify({"schema": 1, "records": entries}))
	f.close()
	return true

func load(path: String) -> bool:
	entries.clear()
	if not FileAccess.file_exists(path):
		return false
	var f := FileAccess.open(path, FileAccess.READ)
	if f == null:
		return false
	var text := f.get_as_text()
	f.close()
	var parsed = JSON.parse_string(text)
	if typeof(parsed) != TYPE_DICTIONARY or typeof(parsed.get("records", null)) != TYPE_ARRAY:
		return false
	var loaded: Array = []
	for item in parsed["records"]:
		if typeof(item) != TYPE_DICTIONARY:
			continue
		if typeof(item.get("record", null)) != TYPE_DICTIONARY:
			continue
		loaded.append({
			"cls": str(item.get("cls", "diagnostics")),
			"at_ms": int(item.get("at_ms", _now_ms())),
			"record": Schema.normalize_numbers(item["record"]),
		})
	entries = loaded
	prune_expired(_now_ms())
	_enforce_caps()
	return true

# ---------------------------------------------------------------------------
# Record size/sanitisation helpers shared with the client node.

static func _sanitize_value(value, key: String):
	match typeof(value):
		TYPE_STRING:
			var limit := MAX_MESSAGE_BYTES if key == "message" else MAX_STRING_BYTES
			return truncate_bytes(value, limit)
		TYPE_ARRAY:
			var out: Array = []
			var arr: Array = value
			if key == "stack" and arr.size() > 24:
				arr = arr.slice(0, 24)
			elif key == "breadcrumbs" and arr.size() > 20:
				arr = arr.slice(arr.size() - 20)
			for item in arr:
				out.append(_sanitize_value(item, ""))
			return out
		TYPE_DICTIONARY:
			var d: Dictionary = {}
			for k in value.keys():
				d[str(k)] = _sanitize_value(value[k], str(k))
			return d
		_:
			return value

static func sanitize_record(record: Dictionary) -> Dictionary:
	if str(record.get("type", "")) == "feedback.submitted":
		var data = record.get("data", null)
		if typeof(data) == TYPE_DICTIONARY and typeof(data.get("answers", null)) == TYPE_DICTIONARY:
			var answers: Dictionary = data["answers"]
			var trimmed: Dictionary = record.duplicate(true)
			trimmed["data"].erase("answers")
			var cleaned = _sanitize_value(trimmed, "")
			if typeof(cleaned) == TYPE_DICTIONARY:
				var cleaned_data = cleaned.get("data", null)
				if typeof(cleaned_data) == TYPE_DICTIONARY:
					cleaned_data["answers"] = answers.duplicate(true)
				return cleaned
	var out := {"record": _sanitize_value(record, "")}
	return out["record"]

# Enforce the 16 KiB per-record limit: drop oldest breadcrumbs, then deepest
# stack frames (keep the top), then give up and return {} (drop the record).
static func fit_record(record: Dictionary) -> Dictionary:
	var rec: Dictionary = sanitize_record(record)
	if record_bytes(rec) <= MAX_RECORD_BYTES:
		return rec
	var data = rec.get("data", null)
	if typeof(data) == TYPE_DICTIONARY:
		if data.has("breadcrumbs") and typeof(data["breadcrumbs"]) == TYPE_ARRAY:
			var bcs: Array = data["breadcrumbs"]
			while not bcs.is_empty() and record_bytes(rec) > MAX_RECORD_BYTES:
				bcs.pop_front()
		if data.has("stack") and typeof(data["stack"]) == TYPE_ARRAY:
			var stack: Array = data["stack"]
			while stack.size() > 1 and record_bytes(rec) > MAX_RECORD_BYTES:
				stack.pop_back()
	if record_bytes(rec) <= MAX_RECORD_BYTES:
		return rec
	return {}
