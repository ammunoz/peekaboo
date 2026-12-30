extends RefCounted

# Bounded telemetry queues.
# Lanes: core events 256, custom events 512, errors 128, rooms 512, gauges 128.
# Rooms and gauges coalesce to the latest value per key. Overflow drops the
# oldest entry and counts drops by lane and reason. No disk spool; calls only
# copy/validate data. Use via preload.

const DEFAULT_CAPACITY := {
	"core_events": 256,
	"custom_events": 512,
	"errors": 128,
	"rooms": 512,
	"gauges": 128,
}

const CORE_EVENTS := [
	"player.joined", "player.departed", "match.started", "match.ended",
	"round.started", "round.finished", "scores.recorded", "player.round",
]

var capacity: Dictionary = DEFAULT_CAPACITY.duplicate()
var core_events: Array = []
var custom_events: Array = []
var errors: Array = []
var _rooms: Dictionary = {}
var _rooms_order: Array = []
var _gauges: Dictionary = {}
var _gauges_order: Array = []
# lane -> reason -> count
var dropped: Dictionary = {}

func record_drop(lane: String, reason: String, n: int = 1) -> void:
	if not dropped.has(lane):
		dropped[lane] = {}
	if not dropped[lane].has(reason):
		dropped[lane][reason] = 0
	dropped[lane][reason] = int(dropped[lane][reason]) + n

func total_dropped() -> int:
	var total := 0
	for lane in dropped.keys():
		for reason in dropped[lane].keys():
			total += int(dropped[lane][reason])
	return total

func drop_count(lane: String, reason: String = "overflow") -> int:
	if dropped.has(lane) and dropped[lane].has(reason):
		return int(dropped[lane][reason])
	return 0

func is_core_event(name: String) -> bool:
	return CORE_EVENTS.has(name)

static func lane_for(name: String) -> String:
	return "custom_events" if name.begins_with("game.") or name.begins_with("feedback.") else "core_events"

# Push a core or custom event entry, dropping the oldest on overflow.
func push_event(entry: Dictionary) -> void:
	var name := str(entry.get("name", ""))
	if lane_for(name) == "custom_events":
		_push_list("custom_events", custom_events, entry)
	else:
		_push_list("core_events", core_events, entry)

func push_error_entry(entry: Dictionary) -> void:
	_push_list("errors", errors, entry)

func _push_list(lane: String, arr: Array, entry: Dictionary) -> void:
	var cap := int(capacity[lane])
	if cap <= 0:
		record_drop(lane, "overflow")
		return
	while arr.size() >= cap:
		arr.pop_front()
		record_drop(lane, "overflow")
	arr.append(entry)

# Coalesce latest state per room. State may be null (clear).
func set_room_state(room_id: String, state) -> void:
	if not _rooms.has(room_id):
		_rooms_order.append(room_id)
	_rooms[room_id] = state
	var cap := int(capacity["rooms"])
	while _rooms_order.size() > cap:
		var old = _rooms_order.pop_front()
		_rooms.erase(old)
		record_drop("rooms", "overflow")

func set_gauge(name: String, value: float) -> void:
	if not _gauges.has(name):
		_gauges_order.append(name)
	_gauges[name] = value
	var cap := int(capacity["gauges"])
	while _gauges_order.size() > cap:
		var old = _gauges_order.pop_front()
		_gauges.erase(old)
		record_drop("gauges", "overflow")

func counts() -> Dictionary:
	return {
		"core_events": core_events.size(),
		"custom_events": custom_events.size(),
		"errors": errors.size(),
		"rooms": _rooms_order.size(),
		"gauges": _gauges_order.size(),
	}

func queued_total() -> int:
	return core_events.size() + custom_events.size() + errors.size() + _rooms_order.size() + _gauges_order.size()

func dropped_snapshot() -> Dictionary:
	return dropped.duplicate(true)

# Remove up to limits from every lane and return batch body pieces.
# limits keys: events, errors, rooms, gauges.
func take_batch(limits: Dictionary = {}) -> Dictionary:
	var max_events := int(limits.get("events", 128))
	var max_errors := int(limits.get("errors", 32))
	var max_rooms := int(limits.get("rooms", 32))
	var max_gauges := int(limits.get("gauges", 64))

	var ev: Array = []
	var n_core := mini(core_events.size(), max_events)
	for i in range(n_core):
		ev.append(core_events.pop_front())
	var remaining := max_events - ev.size()
	if remaining > 0:
		var n_custom := mini(custom_events.size(), remaining)
		for i in range(n_custom):
			ev.append(custom_events.pop_front())

	var errs: Array = []
	for i in range(mini(errors.size(), max_errors)):
		errs.append(errors.pop_front())

	var rooms_out: Array = []
	for i in range(mini(_rooms_order.size(), max_rooms)):
		var rid = _rooms_order.pop_front()
		rooms_out.append({"room_id": rid, "state": _rooms[rid]})
		_rooms.erase(rid)

	var gauges_out: Dictionary = {}
	for i in range(mini(_gauges_order.size(), max_gauges)):
		var gname = _gauges_order.pop_front()
		gauges_out[gname] = _gauges[gname]
		_gauges.erase(gname)

	var out := {
		"events": ev,
		"gauges": gauges_out,
		"rooms": rooms_out,
		"errors": errs,
		"queued": counts(),
		"dropped": dropped_snapshot(),
	}
	return out

# Put trimmed entries back at the front of their lanes without counting drops.
func prepend_events(entries: Array) -> void:
	var core_front: Array = []
	var custom_front: Array = []
	for e in entries:
		if typeof(e) == TYPE_DICTIONARY and lane_for(str(e.get("name", ""))) == "custom_events":
			custom_front.append(e)
		else:
			core_front.append(e)
	if not core_front.is_empty():
		core_events = core_front + core_events
	if not custom_front.is_empty():
		custom_events = custom_front + custom_events

func prepend_errors(entries: Array) -> void:
	if not entries.is_empty():
		errors = entries + errors

func restore_rooms(entries: Array) -> void:
	# entries are {"room_id","state"} in original order
	for i in range(entries.size() - 1, -1, -1):
		var e: Dictionary = entries[i]
		var rid := str(e["room_id"])
		if _rooms.has(rid):
			_rooms[rid] = e["state"]
		else:
			_rooms_order.push_front(rid)
			_rooms[rid] = e["state"]

func restore_gauges(entries: Dictionary) -> void:
	var keys: Array = entries.keys()
	for i in range(keys.size() - 1, -1, -1):
		var k = keys[i]
		if not _gauges.has(k):
			_gauges_order.push_front(k)
		_gauges[k] = entries[k]

func clear() -> void:
	core_events.clear()
	custom_events.clear()
	errors.clear()
	_rooms.clear()
	_rooms_order.clear()
	_gauges.clear()
	_gauges_order.clear()
