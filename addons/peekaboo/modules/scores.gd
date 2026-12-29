extends RefCounted

# Scores module helpers (capability "scores"; does not require matches).
const Wire = preload("res://addons/peekaboo/core/wire.gd")
const Schema = preload("res://addons/peekaboo/core/schema.gd")
const Events = preload("res://addons/peekaboo/modules/events.gd")

const MAX_RESULTS := 64

static func _deny(core, cap: String, reason: String) -> bool:
	if core.has_method("mark_noop"):
		core.mark_noop(cap + "." + reason)
	return false

static func record_scores(core, context: Dictionary, result: Dictionary) -> bool:
	if not core.has_capability("scores"):
		core.mark_noop("scores")
		return false
	if typeof(context) != TYPE_DICTIONARY or typeof(result) != TYPE_DICTIONARY:
		return _deny(core, "scores", "invalid_args")
	if not Schema.find_reserved_key(result).is_empty():
		return _deny(core, "scores", "reserved_key")
	var activity = result.get("activity", null)
	if typeof(activity) != TYPE_STRING or String(activity).is_empty():
		return _deny(core, "scores", "invalid_activity")
	var rules_version = result.get("rules_version", null)
	if typeof(rules_version) != TYPE_STRING or String(rules_version).is_empty():
		return _deny(core, "scores", "invalid_rules_version")
	var manifest: Dictionary = core.get_manifest()
	var act_decl: Dictionary = {}
	for a in manifest.get("activities", []):
		if typeof(a) == TYPE_DICTIONARY and str(a.get("id", "")) == String(activity):
			act_decl = a
			break
	var has_activity_decl: bool = not act_decl.is_empty()
	if not has_activity_decl and not manifest.get("activities", []).is_empty():
		return _deny(core, "scores", "undeclared_activity")
	if has_activity_decl and str(act_decl.get("rules_version", "")) != String(rules_version):
		return _deny(core, "scores", "rules_version_mismatch")
	var stat_decls: Dictionary = {}
	if has_activity_decl and typeof(act_decl.get("stats", [])) == TYPE_ARRAY:
		for s in act_decl["stats"]:
			if typeof(s) == TYPE_DICTIONARY:
				stat_decls[str(s.get("key", ""))] = s
	var results_in = result.get("results", null)
	if typeof(results_in) != TYPE_ARRAY or results_in.is_empty() or results_in.size() > MAX_RESULTS:
		return _deny(core, "scores", "invalid_results")
	var cleaned: Array = []
	for item in results_in:
		if typeof(item) != TYPE_DICTIONARY:
			return _deny(core, "scores", "invalid_result_item")
		if not Schema.find_reserved_key(item).is_empty():
			return _deny(core, "scores", "reserved_key")
		var pref = item.get("player_ref", null)
		if not Wire.is_opaque_id(pref):
			return _deny(core, "scores", "invalid_player_ref")
		for k in item.keys():
			if not ["player_ref", "score", "placement", "stats"].has(str(k)):
				return _deny(core, "scores", "undeclared_result_field")
		var out: Dictionary = {"player_ref": String(pref)}
		if item.has("score"):
			if not Wire.is_finite_number(item["score"]):
				return _deny(core, "scores", "invalid_score")
			out["score"] = item["score"]
		if item.has("placement"):
			if typeof(item["placement"]) != TYPE_INT or int(item["placement"]) < 1:
				return _deny(core, "scores", "invalid_placement")
			out["placement"] = item["placement"]
		if item.has("stats"):
			if typeof(item["stats"]) != TYPE_DICTIONARY:
				return _deny(core, "scores", "invalid_stats")
			var stats_in: Dictionary = item["stats"]
			var stats_out: Dictionary = {}
			for sk in stats_in.keys():
				var sks := str(sk)
				if Schema.is_reserved_key(sks):
					return _deny(core, "scores", "reserved_key")
				if not stat_decls.has(sks):
					return _deny(core, "scores", "undeclared_stat")
				if not Schema.validate_field_value(stat_decls[sks], stats_in[sk]):
					return _deny(core, "scores", "invalid_stat")
				stats_out[sks] = stats_in[sk]
			out["stats"] = stats_out
		cleaned.append(out)
	var props: Dictionary = {
		"activity": String(activity),
		"rules_version": String(rules_version),
		"results": cleaned,
	}
	var entry := Events.make_entry(core, "scores.recorded", context, {})
	if not entry["ok"]:
		return _deny(core, "scores", "invalid_context")
	var body: Dictionary = entry["entry"]
	body["props"] = props
	core.queue_event(body)
	return true
