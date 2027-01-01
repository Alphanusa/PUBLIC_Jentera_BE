// Package role tells the AIs that use Jentera who does what: the chat that leads plans and
// checks, and the agents that it starts do the work.
package role

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
)

// Lead is the start of Leader that an app shows its model in every chat. It is short, and
// says when it does not hold: an app that is connected to Jentera does other work too.
const Lead = `In work that you do through Jentera you are the leader: you plan, divide, and check, and the Codex and Claude Code agents that you start write the code. Do not write or fix code yourself, however small, unless the user asks you to or this connection may not start agents. register_controller returns the whole guide of your role.`

// Leader is for a chat that may start agents. It gets this once, and again when it changed
// or the chat asks for it.
//
//go:embed leader.md
var Leader string

// Version tells one text of Leader from another.
func Version() string {
	sum := sha256.Sum256([]byte(Leader))
	return hex.EncodeToString(sum[:8])
}

// Worker is for an agent that an AI started. An agent that a person started works for that
// person, and gets nothing.
//
//go:embed worker.md
var Worker string
