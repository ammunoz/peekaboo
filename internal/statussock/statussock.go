// Package statussock serves the live status of one game server over a
// Unix-domain socket next to the Peekaboo database.
//
// The socket is created at "<db path>.status.sock" with mode 0600 and is only
// readable by the service user (and root). One JSON request is exchanged per
// connection, with 2 second deadlines and a 4 KiB cap on both request and
// reply.
package statussock

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"time"

	"github.com/ammunoz/peekaboo/internal/hub"
)

// Limits and deadlines shared by server and client.
const (
	MaxMessageBytes = 4 * 1024
	Deadline        = 2 * time.Second
	MaxConcurrent   = 32
	maxSocketPath   = 107
	SchemaVersion   = 1
)

// ErrPathTooLong is returned when the socket path does not fit in sockaddr_un.
var ErrPathTooLong = errors.New("statussock: socket path exceeds 107 bytes")

// Path returns the status socket path for a database path.
func Path(dbPath string) string {
	return dbPath + ".status.sock"
}

// Request is the one JSON object sent by a client.
type Request struct {
	Schema   int    `json:"schema"`
	GameID   string `json:"game_id"`
	ServerID string `json:"server_id"`
}

// Reply is the live snapshot returned by the server. Build fields are the
// last values the hub saw, including after a disconnect, so callers must only
// treat them as live when Connected and HelloReceived are true and Health is
// starting, ok or degraded.
type Reply struct {
	Schema        int    `json:"schema"`
	Known         bool   `json:"known"`
	Connected     bool   `json:"connected"`
	HelloReceived bool   `json:"hello_received"`
	Health        string `json:"health"`
	GameVersion   string `json:"game_version"`
	BuildID       string `json:"build_id"`
	AddonVersion  string `json:"addon_version"`
	AddonCommit   string `json:"addon_commit"`
	ConnectedAt   int64  `json:"connected_at"`
	LastSeen      int64  `json:"last_seen"`
}

// Server is the status socket listener for one hub.
type Server struct {
	path string
	ln   net.Listener
	hub  *hub.Hub
	sem  chan struct{}

	wg     sync.WaitGroup
	conns  map[net.Conn]struct{}
	connMu sync.Mutex

	closeOnce sync.Once
	closeErr  error
}

// Listen creates the status socket for dbPath and starts accepting requests.
// A stale socket file is removed first; a non-socket file at the path disables
// the socket and returns (nil, nil) without error.
func Listen(dbPath string, h *hub.Hub) (*Server, error) {
	if h == nil {
		return nil, errors.New("statussock: hub is required")
	}
	path := Path(dbPath)
	if len(path) > maxSocketPath {
		return nil, fmt.Errorf("%w: %d bytes", ErrPathTooLong, len(path))
	}
	if fi, err := os.Lstat(path); err == nil {
		if fi.Mode()&os.ModeSocket == 0 {
			return nil, nil
		}
		if err := os.Remove(path); err != nil {
			return nil, fmt.Errorf("statussock: remove stale socket: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("statussock: stat socket path: %w", err)
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, fmt.Errorf("statussock: listen %s: %w", path, err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		_ = ln.Close()
		_ = os.Remove(path)
		return nil, fmt.Errorf("statussock: chmod %s: %w", path, err)
	}
	s := &Server{
		path:  path,
		ln:    ln,
		hub:   h,
		sem:   make(chan struct{}, MaxConcurrent),
		conns: make(map[net.Conn]struct{}),
	}
	s.wg.Add(1)
	go s.serve()
	return s, nil
}

// Path returns the socket path of this server.
func (s *Server) Path() string {
	if s == nil {
		return ""
	}
	return s.path
}

// Close stops accepting requests, closes active connections and removes the
// socket file. It is safe to call more than once.
func (s *Server) Close() error {
	if s == nil {
		return nil
	}
	s.closeOnce.Do(func() {
		s.closeErr = s.ln.Close()
		s.connMu.Lock()
		for c := range s.conns {
			_ = c.Close()
		}
		s.connMu.Unlock()
		s.wg.Wait()
		if err := os.Remove(s.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			if s.closeErr == nil {
				s.closeErr = err
			}
		}
	})
	return s.closeErr
}

func (s *Server) serve() {
	defer s.wg.Done()
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				continue
			}
			return
		}
		select {
		case s.sem <- struct{}{}:
		default:
			_ = conn.Close()
			continue
		}
		s.connMu.Lock()
		s.conns[conn] = struct{}{}
		s.connMu.Unlock()
		s.wg.Add(1)
		go func(c net.Conn) {
			defer s.wg.Done()
			defer func() {
				<-s.sem
				s.connMu.Lock()
				delete(s.conns, c)
				s.connMu.Unlock()
				_ = c.Close()
			}()
			s.handle(c)
		}(conn)
	}
}

func (s *Server) handle(conn net.Conn) {
	_ = conn.SetDeadline(time.Now().Add(Deadline))
	raw, err := readMessage(conn)
	if err != nil || len(raw) == 0 {
		return
	}
	var req Request
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return
	}
	if rest := bytes.TrimSpace(raw[dec.InputOffset():]); len(rest) > 0 {
		return
	}
	if req.Schema != SchemaVersion || req.GameID == "" || req.ServerID == "" {
		return
	}
	reply := s.reply(req.GameID, req.ServerID)
	out, err := json.Marshal(reply)
	if err != nil || len(out) > MaxMessageBytes {
		return
	}
	_ = conn.SetWriteDeadline(time.Now().Add(Deadline))
	_, _ = conn.Write(out)
}

func (s *Server) reply(gameID, serverID string) Reply {
	reply := Reply{Schema: SchemaVersion}
	snap, ok := s.hub.Snapshot(gameID, serverID)
	if !ok {
		return reply
	}
	reply.Known = true
	reply.Connected = snap.Connected
	// Authenticated connections call Connect before hello, which clears the
	// session state; a non-empty InstanceID means hello has been processed.
	reply.HelloReceived = snap.InstanceID != ""
	reply.Health = s.hub.HealthOf(snap)
	reply.GameVersion = snap.Build.AppVersion
	reply.BuildID = snap.Build.BuildID
	reply.AddonVersion = snap.AddonVersion
	reply.AddonCommit = snap.AddonCommit
	reply.ConnectedAt = snap.ConnectedAt
	reply.LastSeen = snap.LastSeen
	return reply
}

func readMessage(conn net.Conn) ([]byte, error) {
	data := make([]byte, 0, 256)
	buf := make([]byte, 1024)
	for {
		n, err := conn.Read(buf)
		if n > 0 {
			data = append(data, buf[:n]...)
			if len(data) > MaxMessageBytes {
				return nil, errors.New("statussock: message exceeds 4 KiB")
			}
			trimmed := bytes.TrimSpace(data)
			if len(trimmed) > 0 && (json.Valid(trimmed) || jsonObjectComplete(trimmed)) {
				return data, nil
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return data, nil
			}
			return nil, err
		}
	}
}

// jsonObjectComplete reports whether b has a closed top-level JSON object or
// array, so malformed input can be rejected without waiting for EOF.
func jsonObjectComplete(b []byte) bool {
	depth := 0
	inStr := false
	esc := false
	started := false
	for _, c := range b {
		if inStr {
			if esc {
				esc = false
				continue
			}
			switch c {
			case '\\':
				esc = true
			case '"':
				inStr = false
			}
			continue
		}
		switch c {
		case '"':
			inStr = true
		case '{', '[':
			depth++
			started = true
		case '}', ']':
			depth--
			if started && depth == 0 {
				return true
			}
		}
	}
	return false
}

// Query asks the status socket next to dbPath for one server's live state.
func Query(dbPath, gameID, serverID string) (Reply, error) {
	path := Path(dbPath)
	if len(path) > maxSocketPath {
		return Reply{}, fmt.Errorf("%w: %d bytes", ErrPathTooLong, len(path))
	}
	body, err := json.Marshal(Request{Schema: SchemaVersion, GameID: gameID, ServerID: serverID})
	if err != nil {
		return Reply{}, fmt.Errorf("statussock: encode request: %w", err)
	}
	dialer := net.Dialer{Timeout: Deadline}
	conn, err := dialer.Dial("unix", path)
	if err != nil {
		return Reply{}, err
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(Deadline)); err != nil {
		return Reply{}, err
	}
	if _, err := conn.Write(body); err != nil {
		return Reply{}, fmt.Errorf("statussock: write request: %w", err)
	}
	if cw, ok := conn.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
	}
	raw, err := io.ReadAll(io.LimitReader(conn, MaxMessageBytes+1))
	if err != nil {
		return Reply{}, fmt.Errorf("statussock: read reply: %w", err)
	}
	if len(raw) == 0 {
		return Reply{}, errors.New("statussock: empty reply")
	}
	if len(raw) > MaxMessageBytes {
		return Reply{}, errors.New("statussock: reply exceeds 4 KiB")
	}
	var reply Reply
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&reply); err != nil {
		return Reply{}, fmt.Errorf("statussock: decode reply: %w", err)
	}
	if rest := bytes.TrimSpace(raw[dec.InputOffset():]); len(rest) > 0 {
		return Reply{}, errors.New("statussock: trailing data in reply")
	}
	if reply.Schema != SchemaVersion {
		return Reply{}, fmt.Errorf("statussock: unsupported reply schema %d", reply.Schema)
	}
	return reply, nil
}
