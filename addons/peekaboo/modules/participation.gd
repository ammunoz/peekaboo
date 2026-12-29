extends RefCounted

# Participation module helpers (capability "participation"; requires matches
# and players) plus the generic participation classifier.
const Wire = preload("res://addons/peekaboo/core/wire.gd")
const Schema = preload("res://addons/peekaboo/core/schema.gd")
const Events = preload("res://addons/peekaboo/modules/events.gd")

const STATUSES := ["active", "partly_active", "idle", "no_chance", "disconnected"]

static func _deny(core, cap: String, reason: String) -> bool:
	if core.has_method("mark_noop"):
		core.mark_noop(cap + "." + reason)
	return false

# Classify one player's round.
# info keys: opportunity_windows [[start_ms,end_ms],...], actions [at_ms,...]
# or an integer action count, offline_intervals [[start_ms,end_ms],...] (or
# possible_ms / offline_ms / action_count shorthand), allow_partly_active
# (default true).
# Order: offline > half -> disconnected; no opportunity -> no_chance;
# no actions -> idle; longest actionless stretch > half opportunity ->
# partly_active; else active.
static func classify(info: Dictionary, allow_partly_active: bool = true) -> String:
	var windows: Array = []
	var raw_windows = info.get("opportunity_windows", null)
	if typeof(raw_windows) == TYPE_ARRAY:
		for w in raw_windows:
			if typeof(w) == TYPE_ARRAY and w.size() == 2:
				var a := float(w[0])
				var b := float(w[1])
				if b > a:
					windows.append([a, b])
	elif info.has("possible_ms"):
		var p := float(info.get("possible_ms", 0))
		if p > 0.0:
			windows.append([0.0, p])
	var total_opp := 0.0
	for w in windows:
		total_opp += float(w[1]) - float(w[0])
	if total_opp <= 0.0:
		return "no_chance"

	var offline: Array = []
	var raw_off = info.get("offline_intervals", null)
	if typeof(raw_off) == TYPE_ARRAY:
		for iv in raw_off:
			if typeof(iv) == TYPE_ARRAY and iv.size() == 2:
				var a := float(iv[0])
				var b := float(iv[1])
				if b > a:
					offline.append([a, b])
	elif info.has("offline_ms"):
		var om := float(info.get("offline_ms", 0))
		if om > 0.0:
			# Treat as starting at the first opportunity window.
			var first_start := float(windows[0][0])
			offline.append([first_start, first_start + om])
	offline = _merge_intervals(offline)

	# Offline time intersected with opportunity windows.
	var offline_opp := _overlap_total(offline, windows)
	if offline_opp > total_opp / 2.0:
		return "disconnected"

	# Actions inside opportunity windows and outside offline intervals.
	var action_times: Array = []
	var raw_actions = info.get("actions", null)
	if typeof(raw_actions) == TYPE_ARRAY:
		for t in raw_actions:
			if Wire.is_finite_number(t):
				var ft := float(t)
				if _in_windows(windows, ft) and not _in_intervals(offline, ft):
					action_times.append(ft)
	else:
		var count := 0
		if typeof(raw_actions) == TYPE_INT:
			count = int(raw_actions)
		elif info.has("action_count"):
			count = int(info.get("action_count", 0))
		if count > 0:
			# A count cannot place gaps; treat it as one action at the start.
			action_times.append(float(windows[0][0]))
	action_times.sort()
	if action_times.is_empty():
		return "idle"
	if not allow_partly_active:
		return "active"

	# Longest actionless stretch within opportunity (excluding offline time).
	var effective_total := total_opp - offline_opp
	var longest := 0.0
	var prev_end := -1.0
	# Build playable gaps for each window; actions are already filtered in-window.
	for w in windows:
		var ws := float(w[0])
		var we := float(w[1])
		var playable := _subtract_intervals([[ws, we]], offline)
		var marks: Array = [ws]
		for t in action_times:
			if t > ws and t < we:
				marks.append(t)
		marks.append(we)
		# For each gap between marks, measure playable time excluding offline.
		for i in range(marks.size() - 1):
			var ga := float(marks[i])
			var gb := float(marks[i + 1])
			if gb <= ga:
				continue
			var gap_playable := _overlap_total(playable, [[ga, gb]])
			if gap_playable > longest:
				longest = gap_playable
	if longest > effective_total / 2.0:
		return "partly_active"
	return "active"

static func _merge_intervals(items: Array) -> Array:
	if items.is_empty():
		return []
	var sorted: Array = items.duplicate()
	sorted.sort_custom(func(a, b): return float(a[0]) < float(b[0]))
	var out: Array = [[float(sorted[0][0]), float(sorted[0][1])]]
	for i in range(1, sorted.size()):
		var a := float(sorted[i][0])
		var b := float(sorted[i][1])
		var last: Array = out[out.size() - 1]
		if a <= float(last[1]):
			if b > float(last[1]):
				last[1] = b
		else:
			out.append([a, b])
	return out

static func _overlap_total(a_intervals: Array, b_intervals: Array) -> float:
	var total := 0.0
	for a in a_intervals:
		for b in b_intervals:
			var lo: float = maxf(float(a[0]), float(b[0]))
			var hi: float = minf(float(a[1]), float(b[1]))
			if hi > lo:
				total += hi - lo
	return total

static func _subtract_intervals(windows: Array, cuts: Array) -> Array:
	var out: Array = []
	for w in windows:
		var segs: Array = [[float(w[0]), float(w[1])]]
		for c in cuts:
			var ca := float(c[0])
			var cb := float(c[1])
			var next: Array = []
			for s in segs:
				var sa := float(s[0])
				var sb := float(s[1])
				if cb <= sa or ca >= sb:
					next.append([sa, sb])
				else:
					if ca > sa:
						next.append([sa, ca])
					if cb < sb:
						next.append([cb, sb])
			segs = next
		for s in segs:
			out.append(s)
	return out

static func _in_windows(windows: Array, t: float) -> bool:
	for w in windows:
		if t >= float(w[0]) and t <= float(w[1]):
			return true
	return false

static func _in_intervals(intervals: Array, t: float) -> bool:
	for iv in intervals:
		if t >= float(iv[0]) and t <= float(iv[1]):
			return true
	return false

static func player_round(core, context: Dictionary, player_ref: String, info: Dictionary) -> bool:
	if not core.has_capability("participation"):
		core.mark_noop("participation")
		return false
	if typeof(context) != TYPE_DICTIONARY or typeof(info) != TYPE_DICTIONARY:
		return _deny(core, "participation", "invalid_args")
	if not Wire.is_opaque_id(player_ref):
		return _deny(core, "participation", "invalid_player_ref")
	var match_id = context.get("match_id", info.get("match_id", null))
	var round_num = context.get("round", info.get("round", null))
	if not Wire.is_opaque_id(match_id):
		return _deny(core, "participation", "invalid_match_id")
	if typeof(round_num) != TYPE_INT or int(round_num) < 0:
		return _deny(core, "participation", "invalid_round")
	var activity = info.get("activity", null)
	if typeof(activity) != TYPE_STRING or String(activity).is_empty():
		return _deny(core, "participation", "invalid_activity")
	var manifest: Dictionary = core.get_manifest()
	var acts = manifest.get("activities", [])
	if typeof(acts) == TYPE_ARRAY and not acts.is_empty():
		var found := false
		for a in acts:
			if typeof(a) == TYPE_DICTIONARY and str(a.get("id", "")) == String(activity):
				found = true
				break
		if not found:
			return _deny(core, "participation", "undeclared_activity")
	var status = info.get("status", null)
	if status == null:
		status = classify(info, bool(info.get("allow_partly_active", true)))
	if typeof(status) != TYPE_STRING or not STATUSES.has(status):
		return _deny(core, "participation", "invalid_status")
	var possible_ms = info.get("possible_ms", 0)
	var active_ms = info.get("active_ms", 0)
	var actions = info.get("actions", 0)
	if typeof(possible_ms) != TYPE_INT or int(possible_ms) < 0:
		return _deny(core, "participation", "invalid_info")
	if typeof(active_ms) != TYPE_INT or int(active_ms) < 0:
		return _deny(core, "participation", "invalid_info")
	if typeof(actions) != TYPE_INT and typeof(actions) != TYPE_ARRAY:
		return _deny(core, "participation", "invalid_info")
	var action_count: int = int(actions) if typeof(actions) == TYPE_INT else int(actions.size())
	var props: Dictionary = {
		"activity": String(activity),
		"status": String(status),
		"possible_ms": int(possible_ms),
		"active_ms": int(active_ms),
		"actions": action_count,
	}
	var ctx: Dictionary = context.duplicate(true)
	ctx["match_id"] = String(match_id)
	ctx["round"] = int(round_num)
	var entry := Events.make_entry(core, "player.round", ctx, {}, player_ref)
	if not entry["ok"]:
		return _deny(core, "participation", "invalid_context")
	var body: Dictionary = entry["entry"]
	body["props"] = props
	core.queue_event(body)
	return true
