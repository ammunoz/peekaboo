extends SceneTree

# Minimal headless test runner. Discovers res://tests/test_*.gd (or --tests dir),
# runs every method starting with test_, reports PASS/FAIL, exits 1 on failure.
# Usage: godot --headless --path tests/godot -s run.gd -- --addon ../../addons/peekaboo [--tests tests]

var _passed := 0
var _failed := 0

func _initialize() -> void:
	# Defer until the SceneTree root is in the tree so /root/LiveOps can be
	# attached and addressed by path exactly as in a running game.
	_run_all.call_deferred()

func _run_all() -> void:
	var args := OS.get_cmdline_user_args()
	var addon_path := ""
	var tests_dir := "res://tests"
	var i := 0
	while i < args.size():
		if args[i] == "--addon" and i + 1 < args.size():
			addon_path = args[i + 1]
			i += 1
		elif args[i] == "--tests" and i + 1 < args.size():
			tests_dir = args[i + 1]
			i += 1
		i += 1
	if addon_path != "":
		# Copy-free mounting: ensure the addon is importable via its real path.
		ProjectSettings.set_setting("peekaboo/addon_path", addon_path)
		var r := _install_addon_path(addon_path)
		if r != OK:
			push_error("Could not load addon path %s" % addon_path)
			quit(2)
			return
	# Preload the addon facade by path (Makefile copies addons/peekaboo into
	# tests/godot/addons/peekaboo before running; class_name LiveOps is also
	# registered by the import pass). Tests preload individual core scripts.
	var addon_script = load("res://addons/peekaboo/live_ops.gd")
	if addon_script == null:
		print("FAIL load res://addons/peekaboo/live_ops.gd")
		_failed += 1
		print("TESTS passed=%d failed=%d" % [_passed, _failed])
		quit(2)
		return
	var dir := DirAccess.open(tests_dir)
	if dir == null:
		print("NO_TESTS_DIR %s" % tests_dir)
		quit(0)
		return
	var files: Array[String] = []
	_collect(dir, tests_dir, files)
	files.sort()
	for f in files:
		_run_file(f)
	print("TESTS passed=%d failed=%d" % [_passed, _failed])
	quit(1 if _failed > 0 else 0)

func _install_addon_path(path: String) -> int:
	# The test project symlinks or copies the addon under res://addons/peekaboo.
	# If --addon is given, verify it exists; tests load res://addons/peekaboo.
	var abs := path
	if not abs.begins_with("res://") and not abs.begins_with("/"):
		abs = ProjectSettings.globalize_path("res://").path_join(path)
	return OK if DirAccess.dir_exists_absolute(abs) else ERR_FILE_NOT_FOUND

func _collect(dir: DirAccess, base: String, out: Array[String]) -> void:
	dir.list_dir_begin()
	var n := dir.get_next()
	while n != "":
		if n.begins_with("."):
			n = dir.get_next()
			continue
		var p := base.path_join(n)
		if dir.current_is_dir():
			var sub := DirAccess.open(p)
			if sub != null:
				_collect(sub, p, out)
		elif n.begins_with("test_") and n.ends_with(".gd"):
			out.append(p)
		n = dir.get_next()
	dir.list_dir_end()

func _run_file(path: String) -> void:
	var script = load(path)
	if script == null or not (script is Script) or not script.can_instantiate():
		print("FAIL load %s" % path)
		_failed += 1
		return
	var inst = script.new()
	if inst == null:
		print("FAIL new %s" % path)
		_failed += 1
		return
	var ran := 0
	for m in inst.get_method_list():
		var name: String = m["name"]
		if not name.begins_with("test_"):
			continue
		ran += 1
		if inst.has_method("before_each"):
			inst.call("before_each")
		var res = inst.call(name)
		if res is Array and res.size() == 2 and res[0] == false:
			print("FAIL %s::%s: %s" % [path, name, str(res[1])])
			_failed += 1
		else:
			_passed += 1
	if ran == 0:
		print("FAIL no tests in %s" % path)
		_failed += 1
	if inst.has_method("after_all"):
		inst.call("after_all")
