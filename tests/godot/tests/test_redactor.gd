extends RefCounted

const Redactor = preload("res://addons/peekaboo/core/redactor.gd")

func test_overlapping_values_longer_first() -> Array:
	var r = Redactor.new(64)
	r.add("abc")
	r.add("abcdef")
	if r.scrub_text("abcdef") != "[redacted]":
		return [false, "longer value was not replaced first: " + r.scrub_text("abcdef")]
	if r.scrub_text("abc") != "[redacted]":
		return [false, "shorter value not replaced"]
	if r.scrub_text("xxabcdefyy") != "xx[redacted]yy":
		return [false, "embedded value not scrubbed"]
	return [true, "ok"]

func test_cap_drops_oldest() -> Array:
	var r = Redactor.new(2)
	r.add("one")
	r.add("two")
	r.add("three")
	if r.scrub_text("one") != "one":
		return [false, "oldest value was not dropped"]
	if r.scrub_text("two") != "[redacted]" or r.scrub_text("three") != "[redacted]":
		return [false, "newest values not kept"]
	r.add("")
	r.add("two")
	if r.scrub_text("three") != "[redacted]":
		return [false, "duplicate add changed capacity"]
	return [true, "ok"]

func test_scrub_value_nested_and_escaped() -> Array:
	var r = Redactor.new(64)
	r.add("pa\"ss\nword")
	var literal = r.scrub_value({"a": ["pa\"ss\nword", 7], "b": "pa\"ss\nword"})
	if literal["a"][0] != "[redacted]" or literal["a"][1] != 7 or literal["b"] != "[redacted]":
		return [false, "nested scrub wrong: " + str(literal)]
	var json_text := JSON.stringify({"x": "pa\"ss\nword"})
	var scrubbed := r.scrub_text(json_text)
	if scrubbed.contains("pass") or scrubbed.contains("pa\\\""):
		return [false, "escaped value leaked: " + scrubbed]
	var parsed = JSON.parse_string(scrubbed)
	if typeof(parsed) != TYPE_DICTIONARY or str(parsed.get("x", "")) != "[redacted]":
		return [false, "escaped scrub broke JSON: " + scrubbed]
	return [true, "ok"]
