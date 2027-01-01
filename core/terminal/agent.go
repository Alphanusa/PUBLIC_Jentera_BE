package terminal

import (
	"context"
	"encoding/json"
	"errors"
	"maps"

	"github.com/google/uuid"
	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"

	"github.com/alphanusa/public_jentera_be/core/server"
)

// Exit codes of docs/agent-windows.md.
const (
	agentNoTerminal = 69
	agentStopped    = 70 // by a person at the PC
)

// agentMachine lets the agent of the PC keep the terminals.
type agentMachine struct{}

func (agentMachine) survey(_ context.Context, conn *server.Conn, dir string) (place, error) {
	p := place{persistent: true, directory: true}
	if dir == "" {
		return p, nil
	}
	files, err := sftp.NewClient(conn.Client)
	if err != nil {
		return p, err
	}
	defer func() { _ = files.Close() }()
	info, err := files.Stat(dir)
	p.directory = err == nil && info.IsDir()
	return p, nil
}

func (agentMachine) start(jenteraID string, row *Record) (string, error) {
	id := row.ID.String()
	env := map[string]string{"JENTERA_ID": jenteraID, "JENTERA_SESSION": id}
	git, value := server.GitEnv()
	env[git] = value
	maps.Copy(env, row.Env)
	return server.AgentCommand("jentera-terminal-open", map[string]any{"id": id, "cwd": row.WorkingDirectory, "name": row.Name, "purpose": row.Purpose,
		"holder": holder(row), "env": env, "command": row.Command})
}

func holder(row *Record) string {
	if row.ControlName == nil {
		return ""
	}
	return *row.ControlName
}

type agentTerminal struct {
	ID         uuid.UUID
	Start      uint64
	Local      bool
	Cols, Rows int
}

func (agentMachine) attach(ctx context.Context, conn *server.Conn, t *Terminal) (string, bool, error) {
	out, err := server.Agent(ctx, conn, "jentera-terminal-list", nil)
	if err != nil {
		return "", false, err
	}
	var list []agentTerminal
	if err := json.Unmarshal([]byte(out), &list); err != nil {
		return "", false, err
	}
	for _, found := range list {
		if found.ID == t.row.ID {
			t.mu.Lock()
			// The agent dropped what came before.
			// shortcut: output that it drops between this answer and the attach shifts
			// the count, let the agent say where it starts when that shows.
			t.received = max(t.received, found.Start)
			t.mu.Unlock()
			t.local(ctx, server.LocalControl{ID: found.ID, Local: found.Local, Cols: found.Cols, Rows: found.Rows})
		}
	}
	// One that is not in the list may have ended while nobody was attached: the agent
	// still has the rest of its output, or says that it knows no such terminal.
	t.mu.Lock()
	after := t.received
	t.mu.Unlock()
	command, err := server.AgentCommand("jentera-terminal-attach", map[string]any{"id": t.row.ID, "after": after})
	return command, true, err
}

func (agentMachine) over(_ context.Context, _ *server.Conn, _ string, code int) (bool, string) {
	switch code {
	case 0:
		return true, "exited"
	case agentNoTerminal:
		return true, "not_found"
	case agentStopped:
		return true, "terminated"
	}
	return false, ""
}

func (agentMachine) kill(ctx context.Context, conn *server.Conn, id string) error {
	_, err := server.Agent(ctx, conn, "jentera-terminal-kill", map[string]string{"id": id})
	var exit *ssh.ExitError
	if errors.As(err, &exit) && exit.ExitStatus() == agentNoTerminal {
		return nil
	}
	return err
}

// controlled tells the agent that a person in Jentera took or released control. That also
// takes it back from a person at the PC, so never call it for an AI.
func controlled(ctx context.Context, conn *server.Conn, row *Record) error {
	_, err := server.Agent(ctx, conn, "jentera-terminal-control", map[string]string{"id": row.ID.String(), "holder": holder(row)})
	return err
}
