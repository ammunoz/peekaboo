package ops

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"time"
)

// Client is the ops-side client for the peekaboo-ctl Unix socket.
type Client struct {
	socketPath string
}

// NewClient returns a client for the helper socket at path. An empty path
// means no helper is configured.
func NewClient(socketPath string) *Client {
	return &Client{socketPath: socketPath}
}

// SocketPath returns the configured helper socket path.
func (c *Client) SocketPath() string {
	if c == nil {
		return ""
	}
	return c.socketPath
}

// Available reports whether the helper socket accepts connections. It never
// executes an action.
func (c *Client) Available(ctx context.Context) bool {
	if c == nil || c.socketPath == "" {
		return false
	}
	dctx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	var d net.Dialer
	conn, err := d.DialContext(dctx, "unix", c.socketPath)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

// SendRequest sends one helper request and waits for its response, bounded by
// ctx. Transport failures are returned as *OpError with helper_unavailable or
// helper_timeout codes.
func (c *Client) SendRequest(ctx context.Context, req Request) (*Response, error) {
	if c == nil || c.socketPath == "" {
		return nil, &OpError{Code: "helper_unavailable", Message: "no helper socket configured", Status: 503}
	}
	d := net.Dialer{Timeout: 2 * time.Second}
	conn, err := d.DialContext(ctx, "unix", c.socketPath)
	if err != nil {
		if isTimeoutErr(err) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, &OpError{Code: "helper_timeout", Message: "connecting to helper: " + err.Error()}
		}
		return nil, &OpError{Code: "helper_unavailable", Message: "connect to helper: " + err.Error(), Status: 503}
	}
	defer conn.Close()
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	} else {
		_ = conn.SetDeadline(time.Now().Add(60 * time.Second))
	}
	raw, err := json.Marshal(req)
	if err != nil {
		return nil, &OpError{Code: "internal_error", Message: err.Error(), Status: 500}
	}
	raw = append(raw, '\n')
	if _, err := conn.Write(raw); err != nil {
		if isTimeoutErr(err) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, &OpError{Code: "helper_timeout", Message: "write request: " + err.Error()}
		}
		return nil, &OpError{Code: "helper_unavailable", Message: "write request: " + err.Error(), Status: 503}
	}
	if cw, ok := conn.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
	}
	data, err := io.ReadAll(io.LimitReader(conn, 4<<20))
	if err != nil {
		if isTimeoutErr(err) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, &OpError{Code: "helper_timeout", Message: "read response: " + err.Error()}
		}
		return nil, &OpError{Code: "helper_unavailable", Message: "read response: " + err.Error(), Status: 503}
	}
	if len(data) == 0 {
		return nil, &OpError{Code: "helper_unavailable", Message: "helper closed connection with no response", Status: 503}
	}
	var resp Response
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil, &OpError{Code: "helper_unavailable", Message: "invalid helper response: " + err.Error(), Status: 503}
	}
	return &resp, nil
}

// Status requests the read-only helper status for one adapter. Older helpers
// answer unknown_action; callers fall back to a local hold check then.
func (c *Client) Status(ctx context.Context, gameID, serverID, actor string) (*Response, error) {
	if actor == "" {
		actor = "peekaboo"
	}
	return c.SendRequest(ctx, Request{
		ID:       "status-" + randomHex(8),
		GameID:   gameID,
		ServerID: serverID,
		Action:   ActionStatus,
		Actor:    actor,
	})
}

func isTimeoutErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, os.ErrDeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}
