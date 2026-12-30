extends RefCounted

# Feedback module helpers (capability "feedback").
const Wire = preload("res://addons/peekaboo/core/wire.gd")
const Schema = preload("res://addons/peekaboo/core/schema.gd")
const Events = preload("res://addons/peekaboo/modules/events.gd")

static func _deny(core, cap: String, reason: String) -> bool:
	if core.has_method("mark_noop"):
		core.mark_noop(cap + "." + reason)
	return false

static func _is_hex32(value) -> bool:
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

static func _activity_ok(manifest: Dictionary, activity) -> bool:
	if typeof(activity) != TYPE_STRING or String(activity).is_empty():
		return false
	var acts = manifest.get("activities", [])
	if typeof(acts) != TYPE_ARRAY or acts.is_empty():
		return false
	for a in acts:
		if typeof(a) == TYPE_DICTIONARY and str(a.get("id", "")) == String(activity):
			return true
	return false

static func feedback(core, form_id: String, answers: Dictionary, context: Dictionary = {}) -> bool:
	if not core.has_capability("feedback"):
		core.mark_noop("feedback")
		return false
	if typeof(form_id) != TYPE_STRING or typeof(context) != TYPE_DICTIONARY:
		return _deny(core, "feedback", "invalid_args")
	var manifest: Dictionary = core.get_manifest()
	var form := Schema.find_feedback_form(manifest, form_id)
	if form.is_empty():
		return _deny(core, "feedback", "undeclared_form")
	var checked := Schema.validate_feedback_answers(form, answers)
	if not bool(checked.get("ok", false)):
		return _deny(core, "feedback", str(checked.get("error", "invalid_answers")))
	var props: Dictionary = {
		"form": form_id,
		"version": int(form.get("version", 0)),
		"answers": checked["answers"],
		"submission_id": Wire.random_hex(16),
	}
	var activity = context.get("activity", null)
	if activity != null:
		if not _activity_ok(manifest, activity):
			return _deny(core, "feedback", "invalid_activity")
		props["activity"] = String(activity)
	var prompt_id = context.get("prompt_id", null)
	if prompt_id != null:
		if not _is_hex32(prompt_id):
			return _deny(core, "feedback", "invalid_prompt_id")
		props["prompt_id"] = String(prompt_id)
	var entry := Events.make_entry(core, "feedback.submitted", context, props)
	if not entry["ok"]:
		return _deny(core, "feedback", "invalid_context")
	core.queue_event(entry["entry"])
	return true

static func feedback_shown(core, form_id: String, context: Dictionary = {}) -> String:
	if not core.has_capability("feedback"):
		core.mark_noop("feedback")
		return ""
	if typeof(form_id) != TYPE_STRING or typeof(context) != TYPE_DICTIONARY:
		_deny(core, "feedback", "invalid_args")
		return ""
	var manifest: Dictionary = core.get_manifest()
	var form := Schema.find_feedback_form(manifest, form_id)
	if form.is_empty():
		_deny(core, "feedback", "undeclared_form")
		return ""
	var prompt_id = context.get("prompt_id", null)
	if prompt_id == null:
		prompt_id = Wire.random_hex(16)
	elif not _is_hex32(prompt_id):
		_deny(core, "feedback", "invalid_prompt_id")
		return ""
	var props: Dictionary = {
		"form": form_id,
		"version": int(form.get("version", 0)),
		"prompt_id": String(prompt_id),
		"submission_id": Wire.random_hex(16),
	}
	var activity = context.get("activity", null)
	if activity != null:
		if not _activity_ok(manifest, activity):
			_deny(core, "feedback", "invalid_activity")
			return ""
		props["activity"] = String(activity)
	var entry := Events.make_entry(core, "feedback.shown", context, props)
	if not entry["ok"]:
		_deny(core, "feedback", "invalid_context")
		return ""
	core.queue_event(entry["entry"])
	return str(prompt_id)
