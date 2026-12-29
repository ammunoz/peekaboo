extends RefCounted

# Non-blocking HTTP transport for client telemetry batches. The client node
# calls deliver(url, body, callback); callback receives
# (code, retry_after_seconds, response_text) where code 0 means offline/timeout.
# Tests inject a fake object with the same deliver method instead.

var parent: Node = null

func setup(owner_node: Node) -> void:
	parent = owner_node

func deliver(url: String, body: String, callback: Callable) -> void:
	if parent == null or not is_instance_valid(parent):
		callback.call(0, 0, "")
		return
	var req := HTTPRequest.new()
	req.timeout = 10.0
	req.use_threads = false
	parent.add_child(req)
	var headers := PackedStringArray(["Content-Type: application/json"])
	req.request_completed.connect(_on_completed.bind(req, callback))
	var err := req.request(url, headers, HTTPClient.METHOD_POST, body)
	if err != OK:
		req.queue_free()
		callback.call(0, 0, "")

func _on_completed(result: int, response_code: int, headers: PackedStringArray, body: PackedByteArray, req: HTTPRequest, callback: Callable) -> void:
	if req != null and is_instance_valid(req):
		req.queue_free()
	var text := ""
	if body != null:
		text = body.get_string_from_utf8()
	var retry_after := 0
	for h in headers:
		var line := str(h)
		var idx := line.find(":")
		if idx > 0:
			var name := line.substr(0, idx).strip_edges().to_lower()
			if name == "retry-after":
				retry_after = int(line.substr(idx + 1).strip_edges())
	if result != HTTPRequest.RESULT_SUCCESS:
		callback.call(0, retry_after, text)
		return
	callback.call(response_code, retry_after, text)
