package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"

	"github.com/alphanusa/public_jentera_be/core"
)

const (
	PlatformLinux   = "linux"
	PlatformWindows = "windows"
)

// Conn is an SSH connection to a server, for terminals, files, and commands.
type Conn struct {
	*ssh.Client
	Platform string
	Agent    bool // the agent there serves it, not sshd: see docs/agent-windows.md
}

// Close ends the connection. That of an agent is shared and stays; only sessions end there.
func (c *Conn) Close() error {
	if c.Agent {
		return nil
	}
	return c.Client.Close()
}

// opener is a *ssh.Client or a *Conn.
type opener interface {
	NewSession() (*ssh.Session, error)
}

// Run executes script with sh as the user of a server that has sshd, with an environment that the user's shell
// files cannot change much, and returns its output. The user owns the account, so the
// output is information, not proof.
func Run(ctx context.Context, conn opener, script string, args ...string) (string, error) {
	command := `exec /usr/bin/env -i HOME="$HOME" USER="$USER" PATH="$HOME/.local/bin:$HOME/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin" LC_ALL=C /bin/sh -c ` + Quote(script) + " sh"
	for _, arg := range args {
		command += " " + Quote(arg)
	}
	return output(ctx, conn, command)
}

// Agent runs one of the commands of docs/agent-windows.md where an agent serves conn.
func Agent(ctx context.Context, conn opener, name string, in any) (string, error) {
	command, err := AgentCommand(name, in)
	if err != nil {
		return "", err
	}
	return output(ctx, conn, command)
}

// AgentCommand is the text of such a command. A nil in is left out.
func AgentCommand(name string, in any) (string, error) {
	if in == nil {
		return name, nil
	}
	raw, err := json.Marshal(in)
	return name + " " + string(raw), err
}

func output(ctx context.Context, conn opener, command string) (string, error) {
	session, err := conn.NewSession()
	if err != nil {
		return "", err
	}
	defer func() { _ = session.Close() }()
	var out limited
	session.Stdout = &out
	done := make(chan error, 1)
	go func() { done <- session.Run(command) }()
	select {
	case err = <-done:
		return out.String(), err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// limited keeps the first 256 KiB written to it.
type limited struct{ bytes.Buffer }

func (l *limited) Write(p []byte) (int, error) {
	if room := 256<<10 - l.Len(); room > 0 {
		l.Buffer.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

// Quote makes s one word for a POSIX shell.
func Quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// ExecInput is a command that needs no terminal: Argv, or else Script for sh, or for
// PowerShell on Windows. Cwd "" is the home folder.
type ExecInput struct {
	Argv   []string
	Script string
	Cwd    string
	Env    map[string]string
	Stdin  io.Reader
}

// ExitNoFolder is the exit code when Cwd cannot be opened.
const ExitNoFolder = 66

// killWait is how long a command may take to end by itself after its context did.
const killWait = 3 * time.Second

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Exec runs a command on a connected server and returns its exit code. When ctx ends, the
// command and what it started are stopped. stdout and stderr are written to at the same
// time, so they must not be the same buffer.
func (s *Service) Exec(ctx context.Context, id uuid.UUID, in ExecInput, stdout, stderr io.Writer) (int, error) {
	conn, err := s.Dial(ctx, id)
	if err != nil {
		return 0, err
	}
	defer func() { _ = conn.Close() }()
	return conn.Exec(ctx, in, stdout, stderr)
}

// Exec is Service.Exec on an open connection.
func (c *Conn) Exec(ctx context.Context, in ExecInput, stdout, stderr io.Writer) (int, error) {
	command, err := execCommand(c.Agent, in)
	if err != nil {
		return 0, err
	}
	session, err := c.NewSession()
	if err != nil {
		return 0, err
	}
	defer func() { _ = session.Close() }()
	session.Stdin, session.Stdout, session.Stderr = in.Stdin, stdout, stderr
	if err := session.Start(command); err != nil {
		return 0, err
	}
	done := make(chan error, 1)
	go func() { done <- session.Wait() }()
	select {
	case err = <-done:
	case <-ctx.Done():
		// sshd passes a signal on to the whole process group. An agent ends the
		// processes when the channel closes.
		if session.Signal(ssh.SIGTERM) == nil && !c.Agent {
			select {
			case <-done: //nolint:errcheck // The caller gets ctx.Err() below, however the command ended.
			case <-time.After(killWait):
				_ = session.Signal(ssh.SIGKILL)
			}
		}
		return 0, ctx.Err()
	}
	var exit *ssh.ExitError
	if errors.As(err, &exit) {
		return exit.ExitStatus(), nil
	}
	return 0, err
}

func execCommand(agent bool, in ExecInput) (string, error) {
	for name, value := range in.Env {
		if !envName.MatchString(name) || strings.ContainsRune(value, 0) {
			return "", core.NewError(http.StatusBadRequest, "validation_error", "Nama variabel environment tidak valid")
		}
	}
	if len(in.Argv) == 0 && in.Script == "" {
		return "", core.NewError(http.StatusBadRequest, "validation_error", "Command kosong")
	}
	if agent {
		run := map[string]any{"cwd": in.Cwd, "env": in.Env}
		if len(in.Argv) > 0 {
			run["argv"] = in.Argv
		} else {
			run["script"] = in.Script
		}
		return AgentCommand("jentera-run", run)
	}
	command := `export PATH="$HOME/.local/bin:$HOME/bin:$PATH"`
	for _, name := range slices.Sorted(maps.Keys(in.Env)) {
		command += " " + name + "=" + Quote(in.Env[name])
	}
	if in.Cwd != "" {
		command += "; cd -- " + Quote(in.Cwd) + " || exit " + strconv.Itoa(ExitNoFolder)
	}
	argv := in.Argv
	if len(argv) == 0 {
		argv = []string{"/bin/sh", "-c", in.Script}
	}
	command += "; exec"
	for _, arg := range argv {
		command += " " + Quote(arg)
	}
	return command, nil
}
