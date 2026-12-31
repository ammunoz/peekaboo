extends Node

# Minimal WebSocket listener used by --serve.
# Accepts client connections and pushes the current status snapshot as JSON
# text. Client packets are discarded; this example is view only and defines no
# gameplay input protocol.

const MAX_PEERS := 32
const HANDSHAKE_TIMEOUT_MS := 5000

var _tcp: TCPServer = null
var _peers: Array = []
var _latest := ""

func start(port: int) -> Error:
	_tcp = TCPServer.new()
	var err := _tcp.listen(port, "*")
	if err != OK:
		_tcp = null
	return err

func broadcast(text: String) -> void:
	_latest = text
	for entry in _peers:
		var peer: WebSocketPeer = entry["peer"]
		if peer.get_ready_state() == WebSocketPeer.STATE_OPEN:
			peer.send_text(text)

func stop() -> void:
	for entry in _peers:
		var peer: WebSocketPeer = entry["peer"]
		if peer.get_ready_state() == WebSocketPeer.STATE_OPEN:
			peer.close(1001, "shutdown")
	_peers.clear()
	if _tcp != null:
		_tcp.stop()
		_tcp = null

func _process(_delta: float) -> void:
	if _tcp == null:
		return
	while _tcp.is_listening() and _tcp.is_connection_available():
		var stream := _tcp.take_connection()
		if stream == null:
			break
		if _peers.size() >= MAX_PEERS:
			stream.disconnect_from_host()
			continue
		var peer := WebSocketPeer.new()
		if peer.accept_stream(stream) != OK:
			continue
		_peers.append({"peer": peer, "greeted": false, "connected_ms": Time.get_ticks_msec()})
	var now_ms := Time.get_ticks_msec()
	var i := _peers.size() - 1
	while i >= 0:
		var entry: Dictionary = _peers[i]
		var peer: WebSocketPeer = entry["peer"]
		peer.poll()
		var state := peer.get_ready_state()
		if state == WebSocketPeer.STATE_OPEN:
			if not bool(entry["greeted"]):
				entry["greeted"] = true
				if not _latest.is_empty():
					peer.send_text(_latest)
			while peer.get_available_packet_count() > 0:
				# View-only: discard anything a client sends.
				peer.get_packet()
		elif state == WebSocketPeer.STATE_CLOSED:
			_peers.remove_at(i)
		elif now_ms - int(entry["connected_ms"]) >= HANDSHAKE_TIMEOUT_MS:
			peer.close(1008, "handshake timeout")
			_peers.remove_at(i)
		i -= 1
