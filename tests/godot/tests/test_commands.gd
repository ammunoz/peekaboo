extends RefCounted

const Commands = preload("res://addons/peekaboo/core/commands.gd")

func _cmd(id: String, name: String, extra: Dictionary = {}) -> Dictionary:
	var c := {
		"command_id": id, "name": name,
		"target": {"room_id": "r_1"},
		"args": {}, "issued_at_ms": 1000, "deadline_ms": 6000,
		"timeout_ms": 5000, "attempt": 1,
	}
	for k in extra.keys():
		c[k] = extra[k]
	return c

func test_register_errors() -> Array:
	var reg = Commands.new()
	if reg.register("", Callable()) == OK:
		return [false, "empty name accepted"]
	if reg.register("x", Callable()) == OK:
		return [false, "invalid callable accepted"]
	var h := func(_c): return {"status": "ok"}
	if reg.register("x", h) != OK:
		return [false, "valid handler rejected"]
	if not reg.has_handler("x"):
		return [false, "handler not stored"]
	if reg.register("x", func(_c): return {"status": "ok"}) != ERR_ALREADY_EXISTS:
		return [false, "duplicate handler not reported"]
	return [true, "ok"]

func test_dispatch_and_result_cache() -> Array:
	var reg = Commands.new()
	var runs := [0]
	reg.register("set_next", func(c):
		runs[0] += 1
		return {"status": "ok", "code": "done", "message": "set", "data": {"activity": c["args"].get("activity", "gather")}})
	var res: Dictionary = reg.dispatch(_cmd("c1", "set_next"), 2000)
	if int(runs[0]) != 1:
		return [false, "handler not called once"]
	if res["command_id"] != "c1" or res["status"] != "ok" or res["code"] != "done" or res["data"]["activity"] != "gather":
		return [false, "result body wrong: " + str(res)]
	if int(res["finished_at_ms"]) != 2000:
		return [false, "finished_at_ms wrong"]
	# Retry with same command_id must not run the handler again.
	var res2: Dictionary = reg.dispatch(_cmd("c1", "set_next"), 3000)
	if int(runs[0]) != 1:
		return [false, "handler ran twice for duplicate command_id"]
	if res2["status"] != "ok" or int(res2["finished_at_ms"]) != 2000:
		return [false, "cached result not returned"]
	# Unknown command / missing handler -> rejected.
	var rej: Dictionary = reg.dispatch(_cmd("c2", "missing"), 2000)
	if rej["status"] != "rejected" or rej["code"] != "no_handler":
		return [false, "missing handler not rejected"]
	# Handler may return rejected/error statuses.
	reg.register("bad", func(_c): return {"status": "error", "code": "boom", "message": "no"})
	var err: Dictionary = reg.dispatch(_cmd("c3", "bad"), 2000)
	if err["status"] != "error" or err["code"] != "boom":
		return [false, "handler error status not preserved"]
	return [true, "ok"]

func test_pending_complete_and_deadline() -> Array:
	var reg = Commands.new()
	var runs := [0]
	reg.register("slow", func(_c):
		runs[0] += 1
		return {"pending": true})
	var pending_res: Dictionary = reg.dispatch(_cmd("p1", "slow", {"deadline_ms": 4000}), 1000)
	if not pending_res.is_empty():
		return [false, "pending command returned a result immediately"]
	if not reg.is_pending("p1"):
		return [false, "command not marked pending"]
	# retry while pending does not re-run
	if not reg.dispatch(_cmd("p1", "slow"), 1500).is_empty() or int(runs[0]) != 1:
		return [false, "pending duplicate not deferred"]
	# deadline expiry -> rejected/expired
	var expired: Array = reg.tick(4001)
	if expired.size() != 1 or expired[0]["status"] != "rejected" or expired[0]["code"] != "expired":
		return [false, "expiry result wrong: " + str(expired)]
	if reg.is_pending("p1"):
		return [false, "pending not cleared on expiry"]
	# complete_command on unknown id is a no-op
	if not reg.complete("nope", {"status": "ok"}, 2000).is_empty():
		return [false, "complete for unknown id returned a result"]
	# pending -> complete before deadline
	reg.dispatch(_cmd("p2", "slow", {"deadline_ms": 10000}), 1000)
	var done: Dictionary = reg.complete("p2", {"status": "ok", "message": "later", "data": {"n": 1}}, 2500)
	if done["command_id"] != "p2" or done["status"] != "ok" or done["message"] != "later" or int(done["finished_at_ms"]) != 2500:
		return [false, "complete result wrong: " + str(done)]
	if reg.complete("p2", {"status": "ok"}, 2600).size() > 0:
		return [false, "second complete was not ignored"]
	if reg.tick(20000).size() > 0:
		return [false, "completed command expired"]
	return [true, "ok"]

func test_result_cache_last_128() -> Array:
	var reg = Commands.new()
	reg.register("ping", func(_c): return {"status": "ok"})
	for i in range(140):
		reg.dispatch(_cmd("id_%d" % i, "ping"), 1000 + i)
	if reg.result_count() != 128:
		return [false, "cache size %d != 128" % reg.result_count()]
	if not reg.get_cached("id_0").is_empty():
		return [false, "oldest result not evicted"]
	if reg.get_cached("id_12").is_empty():
		return [false, "boundary result evicted too early"]
	if reg.get_cached("id_139").is_empty():
		return [false, "newest result missing"]
	return [true, "ok"]

func test_invalid_return_reports_error() -> Array:
	var reg = Commands.new()
	var ready := {"ok": true}
	reg.register("bad", func(_c): return true)
	var res: Dictionary = reg.dispatch(_cmd("bad1", "bad"), 1000)
	if res["status"] != "error" or res["code"] != "invalid_return":
		return [false, "non-dictionary return not reported as invalid_return: " + str(res)]
	# Replaying the same command_id returns the cached error without rerunning.
	var runs := [0]
	reg.register("err", func(_c):
		runs[0] += 1
		return {"status": "weird"})
	var r2: Dictionary = reg.dispatch(_cmd("bad2", "err"), 1000)
	if r2["status"] != "error" or r2["code"] != "invalid_status":
		return [false, "invalid status not mapped to error: " + str(r2)]
	var r3: Dictionary = reg.dispatch(_cmd("bad2", "err"), 2000)
	if int(runs[0]) != 1 or r3["status"] != "error":
		return [false, "cached invalid status replay reran handler"]
	if not ready["ok"]:
		return [false, "unreachable"]
	return [true, "ok"]
