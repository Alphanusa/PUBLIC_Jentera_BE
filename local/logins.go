package local

import (
	"context"
	"io"
	"runtime"

	"github.com/alphanusa/public_jentera_be/core/ai"
	"github.com/alphanusa/public_jentera_be/core/server"
)

// Command is a program or a script that the app runs on this computer. The script is for
// PowerShell on Windows, and for sh elsewhere.
type Command struct {
	Argv   []string
	Script string
	Dir    string
	Env    map[string]string
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
}

// Place is where Codex or Claude Code keeps a login.
type Place = ai.Place

// Login is what a program says about its login in a place.
type Login = ai.LoginState

// Logins looks after the logins of Codex and Claude Code on this computer, for profiles
// that belong to the computer and to no workspace. run returns the exit code of a command,
// and stops it when its context ends.
func Logins(run func(context.Context, Command) int) ai.Here {
	return ai.Here{Run: here(run), Platform: runtime.GOOS}
}

type here func(context.Context, Command) int

func (run here) Exec(ctx context.Context, in server.ExecInput, stdout, stderr io.Writer) (int, error) {
	code := run(ctx, Command{Argv: in.Argv, Script: in.Script, Dir: in.Cwd, Env: in.Env, Stdin: in.Stdin, Stdout: stdout, Stderr: stderr})
	return code, ctx.Err()
}
