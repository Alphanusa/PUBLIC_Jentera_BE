package terminal

import (
	"context"

	"github.com/alphanusa/public_jentera_be/core/server"
)

// machine is how terminals work with sshd or with an agent.
type machine interface {
	// survey finds out what must be known before a terminal starts in dir.
	survey(ctx context.Context, conn *server.Conn, dir string) (place, error)
	// start returns the command that opens the terminal of row and attaches to it.
	start(jenteraID string, row *Record) (string, error)
	// attach returns the command that continues t, or false when t is over.
	attach(ctx context.Context, conn *server.Conn, t *Terminal) (command string, exists bool, err error)
	// over says whether the terminal ended, and why, after its command did with code.
	over(ctx context.Context, conn *server.Conn, id string, code int) (ended bool, reason string)
	// kill ends the terminal and all of its processes.
	kill(ctx context.Context, conn *server.Conn, id string) error
}

func machineOf(agent bool) machine {
	if agent {
		return agentMachine{}
	}
	return tmuxMachine{}
}

// place is what must be known before a terminal starts.
type place struct {
	persistent, directory bool
	login, boot           *string
}
