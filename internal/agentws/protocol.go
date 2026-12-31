// Package agentws implements the peekaboo.v1 game-server WebSocket protocol:
// mutual HMAC authentication, capability negotiation, declarations, heartbeats,
// and idempotent batches validated against the session manifest.
package agentws

import (
	"encoding/json"
	"fmt"
	"regexp"

	"github.com/ammunoz/peekaboo/internal/hub"
	"github.com/ammunoz/peekaboo/internal/manifest"
)

// ProtocolName is the WebSocket subprotocol.
const ProtocolName = "peekaboo.v1"

// WebSocket close codes.
const (
	CloseBadHandshake  = 4400
	CloseAuthFailed    = 4401
	CloseAuthTimeout   = 4408
	CloseSuperseded    = 4001
	CloseProtocolError = 1002
	CloseTooBig        = 1009
)

// Frame and queue limits.
const (
	FrameMaxBytes    = 64 * 1024
	BatchTarget      = 16 * 1024
	BatchMaxBytes    = 32 * 1024
	MaxEvents        = 128
	MaxErrors        = 32
	MaxRooms         = 32
	MaxGauges        = 64
	MaxRejects       = 5
	MaxEventAgeMS    = 7 * 24 * 60 * 60 * 1000
	MaxEventFutureMS = 5 * 60 * 1000
	HeartbeatMS      = hub.HeartbeatIntervalMS
	DefaultInFlight  = 4
	AckTimeoutMS     = 3000
)

var (
	opaqueIDRe    = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	gameIDRe      = regexp.MustCompile(`^[a-z][a-z0-9-]{1,31}$`)
	addonCommitRe = regexp.MustCompile(`^[0-9a-fA-F]{1,64}$`)
)

func validAddonCommit(commit string) bool {
	return commit == "" || commit == "dev" || addonCommitRe.MatchString(commit)
}

func validateIDs(gameID, serverID string) error {
	if !gameIDRe.MatchString(gameID) {
		return fmt.Errorf("invalid game_id %q (must match ^[a-z][a-z0-9-]{1,31}$)", gameID)
	}
	if !opaqueIDRe.MatchString(serverID) {
		return fmt.Errorf("invalid server_id %q (must match [A-Za-z0-9_-]{1,64})", serverID)
	}
	return nil
}

// Envelope is the wire envelope on every message in both directions.
type Envelope struct {
	V        int             `json:"v"`
	Type     string          `json:"type"`
	GameID   string          `json:"game_id"`
	ServerID string          `json:"server_id"`
	ID       string          `json:"id"`
	TS       int64           `json:"ts"`
	Body     json.RawMessage `json:"body"`
}

// ErrorBody is the body of an error message.
type ErrorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Fatal   bool   `json:"fatal"`
	Ref     string `json:"ref,omitempty"`
}

// ProtocolRange is the protocol version range carried in auth messages.
type ProtocolRange struct {
	Min int `json:"min"`
	Max int `json:"max"`
}

// AuthInitBody is the auth_init body.
type AuthInitBody struct {
	KeyID       string        `json:"key_id"`
	ClientNonce string        `json:"client_nonce"`
	Protocol    ProtocolRange `json:"protocol"`
}

// ChallengeBody is the challenge body.
type ChallengeBody struct {
	ServerNonce string        `json:"server_nonce"`
	KeyID       string        `json:"key_id"`
	Protocol    ProtocolRange `json:"protocol"`
}

// AuthBody is the auth body.
type AuthBody struct {
	Proof string `json:"proof"`
}

// WelcomeLimits advertises server limits in welcome.
type WelcomeLimits struct {
	FrameMax    int `json:"frame_max"`
	BatchTarget int `json:"batch_target"`
	BatchMax    int `json:"batch_max"`
	MaxEvents   int `json:"max_events"`
	MaxErrors   int `json:"max_errors"`
	MaxRooms    int `json:"max_rooms"`
	MaxGauges   int `json:"max_gauges"`
	InFlight    int `json:"in_flight"`
	AckTimeout  int `json:"ack_timeout_ms"`
}

// WelcomeBody is the welcome body.
type WelcomeBody struct {
	Protocol     ProtocolRange `json:"protocol"`
	ServerProof  string        `json:"server_proof"`
	HeartbeatMS  int           `json:"heartbeat_ms"`
	ServerTimeMS int64         `json:"server_time_ms"`
	Limits       WelcomeLimits `json:"limits"`
}

// BuildBody is the build identity in hello.
type BuildBody struct {
	AppVersion string `json:"app_version"`
	BuildID    string `json:"build_id"`
	Engine     string `json:"engine"`
}

// AddonBody is the addon identity in hello. Commit is additive and optional:
// older addons omit it and older services ignore it.
type AddonBody struct {
	Version string `json:"version"`
	Commit  string `json:"commit,omitempty"`
}

// InstanceBody is the process identity in hello.
type InstanceBody struct {
	ID          string `json:"id"`
	PID         int    `json:"pid"`
	StartedAtMS int64  `json:"started_at_ms"`
}

// HelloBody is the hello body. Handlers is an additive extension: older
// addons omit it and report no registered handlers.
type HelloBody struct {
	Build        BuildBody      `json:"build"`
	Addon        AddonBody      `json:"addon"`
	Instance     InstanceBody   `json:"instance"`
	Capabilities map[string]int `json:"capabilities"`
	Handlers     []string       `json:"handlers,omitempty"`
}

// HandlersBody is the body of the handlers message (registered command names).
type HandlersBody struct {
	Names []string `json:"names"`
}

// CommandBody is a service-to-game command envelope body.
type CommandBody struct {
	CommandID  string         `json:"command_id"`
	Name       string         `json:"name"`
	Target     map[string]any `json:"target"`
	Args       map[string]any `json:"args"`
	IssuedAtMS int64          `json:"issued_at_ms"`
	DeadlineMS int64          `json:"deadline_ms"`
	TimeoutMS  int            `json:"timeout_ms"`
	Attempt    int            `json:"attempt"`
}

// HelloOKBody is the hello_ok body.
type HelloOKBody struct {
	Capabilities         map[string]int `json:"capabilities"`
	DeclarationsRequired bool           `json:"declarations_required"`
}

// DeclarationsOKBody is the declarations_ok body.
type DeclarationsOKBody struct {
	SchemaHash string   `json:"schema_hash"`
	Warnings   []string `json:"warnings"`
}

// HeartbeatBody is the heartbeat body.
type HeartbeatBody struct {
	Seq     int64           `json:"seq"`
	MonoMS  int64           `json:"mono_ms"`
	Queued  json.RawMessage `json:"queued,omitempty"`
	Dropped json.RawMessage `json:"dropped,omitempty"`
}

// HeartbeatOKBody is the heartbeat_ok body.
type HeartbeatOKBody struct {
	EchoSeq      int64 `json:"echo_seq"`
	ServerTimeMS int64 `json:"server_time_ms"`
}

// EventEntry is one event in a batch.
type EventEntry struct {
	Name      string         `json:"name"`
	AtMS      int64          `json:"at_ms"`
	RoomID    string         `json:"room_id,omitempty"`
	MatchID   string         `json:"match_id,omitempty"`
	Round     *int           `json:"round,omitempty"`
	PlayerRef string         `json:"player_ref,omitempty"`
	Props     map[string]any `json:"props,omitempty"`
}

// RoomUpdate is one room snapshot in a batch. State nil removes the room.
type RoomUpdate struct {
	RoomID string         `json:"room_id"`
	State  map[string]any `json:"state"`
}

// ErrorEntry is one captured error in a batch.
type ErrorEntry struct {
	Kind        string   `json:"kind"`
	Type        string   `json:"type,omitempty"`
	Message     string   `json:"message"`
	Function    string   `json:"function,omitempty"`
	File        string   `json:"file,omitempty"`
	Line        int      `json:"line,omitempty"`
	Fingerprint string   `json:"fingerprint,omitempty"`
	Occurrences int      `json:"occurrences,omitempty"`
	Stack       []string `json:"stack,omitempty"`
	Frames      []string `json:"frames,omitempty"`
}

// ErrorType returns the best available error type name.
func (e ErrorEntry) ErrorType() string {
	if e.Kind != "" {
		return e.Kind
	}
	return e.Type
}

// AllFrames returns the stack frames, falling back to Function/File.
func (e ErrorEntry) AllFrames() []string {
	out := make([]string, 0, len(e.Stack)+len(e.Frames)+1)
	out = append(out, e.Stack...)
	out = append(out, e.Frames...)
	if len(out) == 0 && (e.Function != "" || e.File != "") {
		out = append(out, e.Function+" "+e.File)
	}
	return out
}

// BatchBody is the batch body.
type BatchBody struct {
	BatchID string             `json:"batch_id"`
	Seq     int64              `json:"seq"`
	Events  []EventEntry       `json:"events"`
	Gauges  map[string]float64 `json:"gauges"`
	Rooms   []RoomUpdate       `json:"rooms"`
	Errors  []ErrorEntry       `json:"errors"`
	Dropped map[string]any     `json:"dropped,omitempty"`
	Queued  map[string]any     `json:"queued,omitempty"`
}

// Reject is one rejected item in a batch_ack.
type Reject struct {
	Path string `json:"path"`
	Code string `json:"code"`
}

// BatchAckBody is the batch_ack body.
type BatchAckBody struct {
	BatchID  string         `json:"batch_id"`
	Seq      int64          `json:"seq"`
	Accepted bool           `json:"accepted"`
	Counts   map[string]int `json:"counts"`
	Rejects  []Reject       `json:"rejects"`
}

// GoodbyeBody is the goodbye body.
type GoodbyeBody struct {
	Reason string `json:"reason"`
}

// CommandResultBody is the game's response to a command.
type CommandResultBody struct {
	CommandID    string          `json:"command_id"`
	Status       string          `json:"status"`
	Code         string          `json:"code"`
	Message      string          `json:"message"`
	Data         json.RawMessage `json:"data,omitempty"`
	FinishedAtMS int64           `json:"finished_at_ms"`
}

// supportedCapabilities are the versions the service implements.
var supportedCapabilities = map[string]int{
	"core":          1,
	"gauges":        1,
	"events":        1,
	"commands":      1,
	"error_capture": 1,
	"rooms":         1,
	"players":       1,
	"matches":       1,
	"scores":        1,
	"participation": 1,
	"feedback":      1,
}

// negotiate computes the capability intersection with the lower version.
// core is mandatory and always present.
func negotiate(client map[string]int) map[string]int {
	out := map[string]int{"core": 1}
	for name, sv := range supportedCapabilities {
		if name == "core" {
			continue
		}
		cv, ok := client[name]
		if !ok || cv <= 0 {
			continue
		}
		v := sv
		if cv < v {
			v = cv
		}
		out[name] = v
	}
	return out
}

// coreEventCaps maps core event names to the manifest capability they need.
var coreEventCaps = map[string]string{
	"player.joined":   "players",
	"player.departed": "players",
	"match.started":   "matches",
	"match.ended":     "matches",
	"round.started":   "matches",
	"round.finished":  "matches",
	"scores.recorded": "scores",
	"player.round":    "participation",
}

// manifestCommands returns the declared command names (custom + standard).
func manifestCommands(m *manifest.Manifest) []string {
	if m == nil {
		return nil
	}
	out := make([]string, 0, len(m.Commands)+len(m.StandardCommands))
	for _, c := range m.Commands {
		out = append(out, c.Name)
	}
	out = append(out, m.StandardCommands...)
	return out
}
