extends RefCounted

# Literal redaction helper shared by the server and client nodes.
# Remembers up to `cap` values (oldest dropped first) and replaces longer
# values before shorter ones when scrubbing text, arrays and dictionaries.
# Use via preload.

const MARKER := "[redacted]"

var _cap := 64
var _values: Array = []  # [{"value": String, "escaped": String}], insertion order
var _sorted: Array = []  # same entries, longest value first for scrubbing

func _init(cap: int = 64) -> void:
	_cap = maxi(0, cap)

static func _json_escaped(value: String) -> String:
	var quoted := JSON.stringify(value)
	if quoted.length() >= 2:
		return quoted.substr(1, quoted.length() - 2)
	return value

func add(value: String) -> void:
	if value.is_empty() or _cap <= 0:
		return
	for item in _values:
		if str(item["value"]) == value:
			return
	var escaped := _json_escaped(value)
	var entry := {"value": value, "escaped": escaped}
	_values.append(entry)
	var pos := 0
	while pos < _sorted.size() and str(_sorted[pos]["value"]).length() >= value.length():
		pos += 1
	_sorted.insert(pos, entry)
	while _values.size() > _cap:
		var dropped = _values.pop_front()
		var idx := _sorted.find(dropped)
		if idx >= 0:
			_sorted.remove_at(idx)

func scrub_text(text: String) -> String:
	if text.is_empty() or _sorted.is_empty():
		return text
	var out := text
	for item in _sorted:
		var raw := str(item["value"])
		var escaped := str(item["escaped"])
		if not raw.is_empty():
			out = out.replace(raw, MARKER)
		if not escaped.is_empty() and escaped != raw:
			out = out.replace(escaped, MARKER)
	return out

func scrub_value(value):
	match typeof(value):
		TYPE_STRING:
			return scrub_text(String(value))
		TYPE_ARRAY:
			var out: Array = []
			for item in value:
				out.append(scrub_value(item))
			return out
		TYPE_DICTIONARY:
			var d: Dictionary = {}
			for k in value.keys():
				d[k] = scrub_value(value[k])
			return d
		_:
			return value
