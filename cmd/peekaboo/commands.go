package main

import (
	"github.com/ammunoz/peekaboo/internal/agentws"
	"github.com/ammunoz/peekaboo/internal/commands"
)

// commandTransport adapts the agent WebSocket server to commands.Transport.
type commandTransport struct {
	srv *agentws.Server
}

func (t commandTransport) SendCommand(gameID, serverID string, msg commands.CommandMessage) error {
	return t.srv.SendCommand(gameID, serverID, agentws.CommandBody{
		CommandID:  msg.CommandID,
		Name:       msg.Name,
		Target:     msg.Target,
		Args:       msg.Args,
		IssuedAtMS: msg.IssuedAtMS,
		DeadlineMS: msg.DeadlineMS,
		TimeoutMS:  msg.TimeoutMS,
		Attempt:    msg.Attempt,
	})
}
