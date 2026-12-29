extends RefCounted

# Client consent resolution.
# Effective choice = stored player choice if set, otherwise the manifest
# default. Mode "opt_out" means enabled until the player opts out; "opt_in"
# means disabled until the player opts in. "analytics" is unavailable when the
# manifest has no client.consent.analytics.

var diagnostics_mode := "opt_out"
var analytics_mode := ""
var stored: Dictionary = {}
var path := ""

func setup(manifest: Dictionary, storage_path: String = "") -> void:
	diagnostics_mode = "opt_out"
	analytics_mode = ""
	if typeof(manifest) == TYPE_DICTIONARY:
		var client = manifest.get("client", null)
		if typeof(client) == TYPE_DICTIONARY:
			var consent = client.get("consent", null)
			if typeof(consent) == TYPE_DICTIONARY:
				if consent.has("diagnostics") and str(consent["diagnostics"]) in ["opt_in", "opt_out"]:
					diagnostics_mode = str(consent["diagnostics"])
				if consent.has("analytics") and str(consent["analytics"]) in ["opt_in", "opt_out"]:
					analytics_mode = str(consent["analytics"])
	path = storage_path
	stored = {}
	if not path.is_empty():
		load_file()

func mode_for(cls: String) -> String:
	if cls == "analytics":
		return analytics_mode
	if cls == "diagnostics":
		return diagnostics_mode
	return ""

func available(cls: String) -> bool:
	return not mode_for(cls).is_empty()

func default_enabled(cls: String) -> bool:
	var mode := mode_for(cls)
	if mode.is_empty():
		return false
	return mode == "opt_out"

func effective(cls: String) -> bool:
	if not available(cls):
		return false
	if stored.has(cls):
		return bool(stored[cls])
	return default_enabled(cls)

func set_choice(cls: String, enabled: bool) -> void:
	if cls != "diagnostics" and cls != "analytics":
		return
	stored[cls] = enabled
	save_file()

func submit_first_run(diagnostics: bool, analytics: bool) -> void:
	stored["diagnostics"] = diagnostics
	if available("analytics"):
		stored["analytics"] = analytics
	else:
		stored["analytics"] = false
	save_file()

func first_run_needed() -> bool:
	if not stored.has("diagnostics"):
		return true
	if available("analytics") and not stored.has("analytics"):
		return true
	return false

func load_file() -> bool:
	if path.is_empty() or not FileAccess.file_exists(path):
		return false
	var f := FileAccess.open(path, FileAccess.READ)
	if f == null:
		return false
	var parsed = JSON.parse_string(f.get_as_text())
	f.close()
	if typeof(parsed) != TYPE_DICTIONARY:
		return false
	var out: Dictionary = {}
	for key in ["diagnostics", "analytics"]:
		if parsed.has(key) and typeof(parsed[key]) == TYPE_BOOL:
			out[key] = parsed[key]
	stored = out
	return true

func save_file() -> bool:
	if path.is_empty():
		return false
	var dir := path.get_base_dir()
	if not dir.is_empty():
		DirAccess.make_dir_recursive_absolute(dir)
	var f := FileAccess.open(path, FileAccess.WRITE)
	if f == null:
		return false
	f.store_string(JSON.stringify(stored))
	f.close()
	return true
