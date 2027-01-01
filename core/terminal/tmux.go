package terminal

import (
	"context"
	"errors"
	"strings"

	"github.com/alphanusa/public_jentera_be/core/server"

	"golang.org/x/crypto/ssh"
)

// Every session has a tmux server of its own (-L), because everything in one tmux
// server inherits the SSH login that started it, and that login tells sudo requests
// apart. -f /dev/null keeps the user's own settings out.
func tmux(id string) string { return "tmux -u -L jentera-" + id + " -f /dev/null " }

// tmuxOptions make tmux invisible: no status bar, no prefix key, scrolling in the
// browser's own scrollback, and Esc without delay.
const tmuxOptions = `set -g status off \; set -g prefix None \; set -g prefix2 None \; unbind -a \; ` +
	`set -g history-limit 50000 \; set -g escape-time 10 \; set -g default-terminal screen-256color \; ` +
	`set -g terminal-overrides ',*:smcup@:rmcup@' \; set -g set-clipboard off \; set -g window-size latest \; `

// tmuxMachine keeps terminals in tmux.
type tmuxMachine struct{}

// start opens the terminal of row in its folder ("": home). jentera-sudo and git read the
// first variables: which Jentera to ask, and which session asks.
func (tmuxMachine) start(jenteraID string, row *Record) (string, error) {
	id := row.ID.String()
	name, value := server.GitEnv()
	command := "export JENTERA_ID=" + jenteraID + " JENTERA_SESSION=" + id + " " + name + "=" + server.Quote(value)
	for name, value := range row.Env {
		command += " " + name + "=" + server.Quote(value)
	}
	command += "; "
	if row.WorkingDirectory != "" {
		command += "cd -- " + server.Quote(row.WorkingDirectory) + " || exit 1; "
	}
	words := ""
	for _, word := range row.Command {
		words += " " + server.Quote(word)
	}
	if row.Persistent && len(row.Command) == 1 { // tmux gives a single word to a shell
		words = " " + server.Quote("exec"+words)
	}
	if row.Persistent {
		return command + "exec " + tmux(id) + "start-server \\; " + tmuxOptions + "new-session -s main" + words, nil
	}
	if words != "" {
		return command + "exec" + words, nil
	}
	return command + `exec "${SHELL:-/bin/sh}" -l`, nil
}

func (tmuxMachine) attach(ctx context.Context, conn *server.Conn, t *Terminal) (string, bool, error) {
	id := t.row.ID.String()
	exists, err := alive(ctx, conn, id)
	if err != nil || !exists {
		return "", exists, err
	}
	if t.empty() {
		if text, err := scrollback(ctx, conn, id); err == nil {
			_, _ = writer{t}.Write([]byte(text))
		}
	}
	return "exec " + tmux(id) + "attach-session -d -t =main", true, nil
}

func (tmuxMachine) over(ctx context.Context, conn *server.Conn, id string, _ int) (bool, string) {
	// An error leaves it open whether the terminal still runs.
	exists, err := alive(ctx, conn, id)
	return err == nil && !exists, "exited"
}

// alive reports whether the tmux session still exists.
func alive(ctx context.Context, conn *server.Conn, id string) (bool, error) {
	_, err := server.Run(ctx, conn, tmux(id)+"has-session -t =main 2>/dev/null")
	var exit *ssh.ExitError
	if errors.As(err, &exit) {
		return false, nil
	}
	return err == nil, err
}

// scrollback returns the lines above the visible screen, for a browser buffer that is
// empty because Jentera restarted. Attaching draws the screen itself.
func scrollback(ctx context.Context, conn *server.Conn, id string) (string, error) {
	t := tmux(id)
	out, err := server.Run(ctx, conn, `[ "$(`+t+`display-message -p -t =main: '#{history_size}')" -gt 0 ] || exit 0; `+
		t+`capture-pane -p -e -S - -E -1 -t =main: | tail -c 200000`)
	return strings.ReplaceAll(out, "\n", "\r\n"), err
}

// kill ends the tmux session and every process of its terminal, also those that
// ignore the hangup. It reports an error unless the session is gone.
func (tmuxMachine) kill(ctx context.Context, conn *server.Conn, id string) error {
	t := tmux(id)
	_, err := server.Run(ctx, conn, `pids=$(`+t+`list-panes -a -F '#{pane_pid}' 2>/dev/null)
`+t+`kill-server 2>/dev/null
for p in $pids; do pkill -TERM -s "$p"; done
sleep 0.3
for p in $pids; do pkill -KILL -s "$p"; done
! `+t+`has-session 2>/dev/null`)
	return err
}

// survey runs on the connection that will start the terminal, so its login number is
// the one that the terminal's processes get.
func (tmuxMachine) survey(ctx context.Context, conn *server.Conn, dir string) (place, error) {
	out, err := server.Run(ctx, conn, `
command -v tmux >/dev/null && echo tmux
if [ -z "$1" ] || { [ -d "$1" ] && [ -x "$1" ]; }; then echo directory; fi
echo "login $(cat /proc/self/sessionid 2>/dev/null)"
echo "boot $(cat /proc/sys/kernel/random/boot_id 2>/dev/null)"`, dir)
	var p place
	for line := range strings.Lines(out) {
		name, value, _ := strings.Cut(strings.TrimSpace(line), " ")
		switch name {
		case "tmux":
			p.persistent = true
		case "directory":
			p.directory = true
		case "login":
			// The kernel's word for "none", as in most containers.
			if value != "" && value != "4294967295" {
				p.login = &value
			}
		case "boot":
			if value != "" {
				p.boot = &value
			}
		}
	}
	return p, err
}
