extends Node

# Minimal Game: a tiny headless dedicated-server simulation for Peekaboo.
# One room, bot players, a gem-gathering activity played over several matches
# and rounds, score/participation reporting, custom events and command handlers.
# With no service configuration (or with --demo) every LiveOps call is inert
# and the simulation simply runs and exits.

const LiveOps := preload("res://addons/peekaboo/live_ops.gd")

const ACTIVITY := "gather"
const RULES_VERSION := "gather-1"
const GEM_MIN_MS := 90
const GEM_MAX_MS := 360
# Average time between gems, including the loop's own delay. Sizes the bag so
# that about half the bots fill it, whatever the round length.
const AVERAGE_GEM_MS := 232.0

var _url := ""
var _game_id := ""
var _server_id := ""
var _key_file := ""
var _bots_count := 4
var _rounds := 2
var _rounds_per_match := 2
var _rounds_set := false
var _fast := false
var _demo := false

var _round_duration_ms := 15000
var _run_ok := true

var _room_id := ""
var _room_created := false
var _bots: Array = []
var _state_timer := 0.0

var _closed := false
var _draining := false
var _maintenance_enabled := false
var _maintenance_message := ""
var _next_activity := ACTIVITY

var _match_active := false
var _current_match_id := ""
var _rounds_started := 0
var _current_round := 0
var _round_active := false
var _end_round_requested := false

func _ready() -> void:
	randomize()
	_parse_args()
	if _demo:
		_fast = true
		if not _rounds_set:
			_rounds = 1
	if _fast:
		_round_duration_ms = 1500
	else:
		_round_duration_ms = 15000

	print("minimal-game: starting (bots=%d matches=%d rounds/match=%d round_ms=%d demo=%s)" % [
		_bots_count, _rounds, _rounds_per_match, _round_duration_ms, str(_demo)])
	_run.call_deferred()

func _parse_args() -> void:
	var args := OS.get_cmdline_user_args()
	var i := 0
	while i < args.size():
		var a: String = args[i]
		var key := a
		var value := ""
		var has_value := false
		var eq := a.find("=")
		if a.begins_with("--") and eq > 0:
			key = a.substr(0, eq)
			value = a.substr(eq + 1)
			has_value = true
		match key:
			"--fast":
				_fast = true
				i += 1
			"--demo":
				_demo = true
				i += 1
			"--liveops-url", "--liveops-game-id", "--liveops-server-id", "--liveops-key-file", "--bots", "--rounds", "--rounds-per-match":
				if not has_value:
					if i + 1 >= args.size():
						i += 1
						continue
					value = args[i + 1]
					i += 2
				else:
					i += 1
				match key:
					"--liveops-url":
						_url = value
					"--liveops-game-id":
						_game_id = value
					"--liveops-server-id":
						_server_id = value
					"--liveops-key-file":
						_key_file = value
					"--bots":
						_bots_count = clampi(int(value), 1, 64)
					"--rounds":
						_rounds = clampi(int(value), 1, 100)
						_rounds_set = true
					"--rounds-per-match":
						_rounds_per_match = clampi(int(value), 1, 50)
			_:
				i += 1

func _register_handlers() -> void:
	LiveOps.register_command("kick", Callable(self, "_cmd_kick"))
	LiveOps.register_command("message", Callable(self, "_cmd_message"))
	LiveOps.register_command("close_room", Callable(self, "_cmd_close_room"))
	LiveOps.register_command("end_round", Callable(self, "_cmd_end_round"))
	LiveOps.register_command("drain", Callable(self, "_cmd_drain"))
	LiveOps.register_command("maintenance", Callable(self, "_cmd_maintenance"))
	LiveOps.register_command("set_next", Callable(self, "_cmd_set_next"))

func _run() -> void:
	# Let the scene tree finish setting up before attaching /root/LiveOps.
	await get_tree().process_frame
	var options := {"manifest_path": "res://peekaboo.json", "app_version": "1.0.0", "build_id": "minimal-conformance"}
	if not _demo:
		if not _url.is_empty():
			options["url"] = _url
		if not _game_id.is_empty():
			options["game_id"] = _game_id
		if not _server_id.is_empty():
			options["server_id"] = _server_id
		if not _key_file.is_empty():
			options["key_file"] = _key_file
	var install_err := LiveOps.install_server(options)
	if install_err != OK:
		print("minimal-game: install_server returned %d" % install_err)
		_run_ok = false
	_register_handlers()
	var st: Dictionary = LiveOps.status()
	var configured := bool(st.get("configured", false))
	if configured:
		var deadline := Time.get_ticks_msec() + 10000
		while str(LiveOps.status().get("state", "")) != "ready" and Time.get_ticks_msec() < deadline:
			await get_tree().create_timer(0.05).timeout
		st = LiveOps.status()
		if str(st.get("state", "")) == "ready":
			print("minimal-game: connected to service (schema=%s)" % str(st.get("schema_hash", "")))
		else:
			print("minimal-game: service not ready (%s); continuing without telemetry" % str(st.get("state", "")))
	else:
		print("minimal-game: LiveOps is inert (no service configured)")

	_room_id = "r_demo_" + _hex(3)
	_room_created = true
	for i in range(1, _bots_count + 1):
		var bot := {
			"ref": "pr_bot%d" % i,
			"seat": "B%d" % i,
			"score": 0,
			"round_score": 0,
			"actions": [],
			"next_gem": randi_range(20, 200),
			"full_bag": false,
			"connected": true,
		}
		_bots.append(bot)
		LiveOps.player_joined({"room_id": _room_id}, str(bot["ref"]))
	_publish_state()

	for m in range(_rounds):
		if _closed or _draining:
			break
		await _play_match(m)

	if not _closed:
		for bot in _bots:
			if bool(bot["connected"]):
				LiveOps.player_departed({"room_id": _room_id}, str(bot["ref"]), "left")
				bot["connected"] = false
		LiveOps.clear_room(_room_id)
	_room_created = false

	if not _closed:
		print("minimal-game: simulation complete")
	else:
		print("minimal-game: room closed by command")
	LiveOps.flush()
	await get_tree().create_timer(0.8).timeout
	LiveOps.shutdown(500)
	await get_tree().create_timer(0.1).timeout
	get_tree().quit(0 if _run_ok else 1)


func _hex(nbytes: int) -> String:
	var c := Crypto.new()
	return c.generate_random_bytes(nbytes).hex_encode()

func _play_match(index: int) -> void:
	var match_start := Time.get_ticks_msec()
	_current_match_id = LiveOps.start_match({"room_id": _room_id}, {"planned_rounds": _rounds_per_match})
	_match_active = true
	_rounds_started = 0
	print("minimal-game: match %d started (%s)" % [index + 1, _current_match_id])
	for r in range(_rounds_per_match):
		if _closed or _draining:
			break
		await _play_round(r)
		if _closed:
			break
	_match_active = false
	var mid := _current_match_id
	_current_match_id = ""
	if _closed:
		# close_room already ended the match and cleared the room.
		return
	if mid.is_empty():
		return
	var duration_ms := maxi(0, Time.get_ticks_msec() - match_start)
	if str(LiveOps.status().get("state", "")) == "ready":
		var last_round := maxi(0, _current_round)
		var answers := {"fun": 4, "again": true, "comment": ""}
		for bot in _bots:
			if not bool(bot["connected"]):
				continue
			var ctx := {
				"room_id": _room_id,
				"match_id": mid,
				"round": last_round,
				"player_ref": str(bot["ref"]),
				"activity": ACTIVITY,
			}
			var prompt_id := LiveOps.feedback_shown("post_match", ctx)
			var feedback_ctx := ctx.duplicate()
			if not prompt_id.is_empty():
				feedback_ctx["prompt_id"] = prompt_id
			LiveOps.feedback("post_match", answers, feedback_ctx)
	LiveOps.end_match(mid, "completed", {"rounds_played": _rounds_started, "duration_ms": duration_ms})
	print("minimal-game: match %d ended (rounds=%d)" % [index + 1, _rounds_started])

func _bag_size(round_ms: int) -> int:
	return maxi(2, roundi(1.0 + (round_ms - 110) / AVERAGE_GEM_MS))

func _tied_for_lead() -> bool:
	var best := -1
	var leaders := 0
	for bot in _bots:
		if not bool(bot["connected"]):
			continue
		var gems := int(bot["round_score"])
		if gems > best:
			best = gems
			leaders = 1
		elif gems == best:
			leaders += 1
	return leaders >= 2

func _play_round(r: int) -> void:
	_current_round = r
	_round_active = true
	_end_round_requested = false
	_rounds_started += 1
	for bot in _bots:
		bot["round_score"] = 0
		bot["actions"] = []
		bot["full_bag"] = false
		bot["next_gem"] = randi_range(20, 200)

	var ctx := {"room_id": _room_id, "match_id": _current_match_id, "round": r}
	var dur := _round_duration_ms
	LiveOps.start_round(ctx, {"activity": ACTIVITY, "planned_duration_ms": dur})
	_publish_state()
	if r == 0 or randf() < 0.35:
		var kinds := ["speed", "shield"]
		LiveOps.event("game.powerup", {"kind": kinds[randi() % kinds.size()]}, ctx)

	var started := Time.get_ticks_msec()
	var elapsed := 0
	var limit := dur
	var overtime := false
	var bag_size := _bag_size(dur)
	while true:
		if _closed:
			_round_active = false
			return
		elapsed = Time.get_ticks_msec() - started
		if _end_round_requested:
			break
		if elapsed >= limit:
			if overtime or not _tied_for_lead():
				break
			overtime = true
			limit = dur + (250 if _fast else 1000)
		for bot in _bots:
			if not bool(bot["connected"]):
				continue
			if elapsed >= int(bot["next_gem"]):
				bot["round_score"] = int(bot["round_score"]) + 1
				bot["score"] = int(bot["score"]) + 1
				if int(bot["round_score"]) >= bag_size:
					bot["full_bag"] = true
				(bot["actions"] as Array).append(elapsed)
				bot["next_gem"] = elapsed + randi_range(GEM_MIN_MS, GEM_MAX_MS)
		await get_tree().create_timer(0.015).timeout

	var early := _end_round_requested
	var reported_ms: int = clampi(Time.get_ticks_msec() - started, 1, limit)
	if _closed:
		_round_active = false
		return

	var active_bots: Array = []
	for bot in _bots:
		if bool(bot["connected"]):
			active_bots.append(bot)
	active_bots.sort_custom(func(a, b): return int(a["round_score"]) > int(b["round_score"]))
	var results: Array = []
	for idx in range(active_bots.size()):
		var bot: Dictionary = active_bots[idx]
		results.append({
			"player_ref": str(bot["ref"]),
			"score": int(bot["round_score"]),
			"placement": idx + 1,
			"stats": {"full_bag": bool(bot["full_bag"])},
		})
	var end_reason := "early" if early else "completed"
	var flags: Array = []
	if overtime:
		flags.append("overtime")
	LiveOps.finish_round(ctx, {
		"activity": ACTIVITY,
		"duration_ms": reported_ms,
		"end_reason": end_reason,
		"flags": flags,
	})
	LiveOps.record_scores(ctx, {
		"activity": ACTIVITY,
		"rules_version": RULES_VERSION,
		"results": results,
	})
	for bot in active_bots:
		var actions: Array = bot["actions"]
		var active_ms := 0
		if actions.size() > 0:
			var span := int(actions[actions.size() - 1]) - int(actions[0])
			active_ms = clampi(span + 200, 0, reported_ms)
		# The addon's classifier fills in "status" from possible_ms + actions.
		LiveOps.player_round(ctx, str(bot["ref"]), {
			"activity": ACTIVITY,
			"possible_ms": reported_ms,
			"active_ms": active_ms,
			"actions": actions,
			"allow_partly_active": true,
		})
	_round_active = false
	print("minimal-game: round %d %s after %dms (%d players)" % [r, end_reason, reported_ms, active_bots.size()])
	await get_tree().create_timer(0.05).timeout

func _process(delta: float) -> void:
	if not _room_created or _closed:
		return
	_state_timer += delta
	if _state_timer >= 2.0:
		_state_timer = 0.0
		_publish_state()

func _publish_state() -> void:
	if _room_id.is_empty():
		return
	var players: Array = []
	var connected := 0
	for bot in _bots:
		if bool(bot["connected"]):
			connected += 1
			players.append({"ref": str(bot["ref"]), "seat": str(bot["seat"]), "score": int(bot["score"])})
	var phase := "playing" if _match_active else "waiting"
	var round_num := _current_round if _match_active else 0
	LiveOps.set_room(_room_id, {
		"phase": phase,
		"round": round_num,
		"connected": connected,
		"players": players,
	})

# --- Command handlers ---

func _cmd_kick(command: Dictionary) -> Dictionary:
	var target: Dictionary = command.get("target", {}) if typeof(command.get("target", {})) == TYPE_DICTIONARY else {}
	var pref := str(target.get("player_ref", ""))
	var room := str(target.get("room_id", ""))
	if pref.is_empty():
		return {"status": "error", "code": "invalid_target", "message": "player_ref is required"}
	if not room.is_empty() and room != _room_id:
		return {"status": "error", "code": "wrong_room", "message": "player is not in that room"}
	for bot in _bots:
		if str(bot["ref"]) == pref and bool(bot["connected"]):
			bot["connected"] = false
			var ctx := {"room_id": _room_id}
			if _match_active:
				ctx["match_id"] = _current_match_id
				ctx["round"] = _current_round
			var info := {"command_id": str(command.get("command_id", ""))}
			if _match_active:
				info["standing"] = {
					"round": _current_round,
					"score": int(bot["round_score"]),
					"connected": false,
				}
			LiveOps.player_departed(ctx, pref, "removed", info)
			_publish_state()
			return {"status": "ok", "code": "kicked", "message": "player removed", "data": {"player_ref": pref}}
	return {"status": "error", "code": "not_found", "message": "player is not in the room"}

func _cmd_message(command: Dictionary) -> Dictionary:
	var args: Dictionary = command.get("args", {}) if typeof(command.get("args", {})) == TYPE_DICTIONARY else {}
	var text := str(args.get("text", ""))
	print("minimal-game: NOTICE: " + text)
	return {"status": "ok", "code": "sent", "message": text}

func _cmd_close_room(command: Dictionary) -> Dictionary:
	if _match_active and not _current_match_id.is_empty():
		LiveOps.end_match(_current_match_id, "abandoned", {"rounds_played": _rounds_started})
		_current_match_id = ""
		_match_active = false
	_closed = true
	if not _room_id.is_empty():
		LiveOps.clear_room(_room_id)
	_room_created = false
	print("minimal-game: close_room command received")
	return {"status": "ok", "code": "closed", "message": "room closed"}

func _cmd_end_round(command: Dictionary) -> Dictionary:
	if _round_active:
		_end_round_requested = true
		return {"status": "ok", "code": "ended", "message": "ending current round"}
	return {"status": "ok", "code": "ended", "message": "no active round"}

func _cmd_drain(command: Dictionary) -> Dictionary:
	var args: Dictionary = command.get("args", {}) if typeof(command.get("args", {})) == TYPE_DICTIONARY else {}
	_draining = bool(args.get("enabled", false))
	var code := "draining" if _draining else "undrained"
	print("minimal-game: drain %s" % code)
	return {"status": "ok", "code": code, "message": "draining " + ("enabled" if _draining else "disabled")}

func _cmd_maintenance(command: Dictionary) -> Dictionary:
	var args: Dictionary = command.get("args", {}) if typeof(command.get("args", {})) == TYPE_DICTIONARY else {}
	_maintenance_enabled = bool(args.get("enabled", false))
	_maintenance_message = str(args.get("message", ""))
	if _maintenance_enabled:
		print("minimal-game: MAINTENANCE: " + _maintenance_message)
	else:
		print("minimal-game: maintenance off")
	return {"status": "ok", "code": "ok", "message": _maintenance_message}

func _cmd_set_next(command: Dictionary) -> Dictionary:
	var args: Dictionary = command.get("args", {}) if typeof(command.get("args", {})) == TYPE_DICTIONARY else {}
	var activity := str(args.get("activity", ""))
	# Stub: set_next is declared in the manifest and recorded here, but this
	# single-activity example always plays "gather", so it has no effect.
	_next_activity = activity
	print("minimal-game: next activity set to " + activity)
	return {"status": "ok", "code": "set", "message": "next activity set", "data": {"activity": activity}}
