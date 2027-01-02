package ai

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/pkg/sftp"

	"github.com/alphanusa/public_jentera_be/core/server"
)

// hookPC is hook for a Windows computer, without the advice. It reads the bytes itself,
// because PowerShell would take them for text in an old code page, and waits while another
// hook writes. With an argument it adds that instead.
const hookPC = `$line = $args[0]
if (-not $line) {
	$given = New-Object IO.MemoryStream
	[Console]::OpenStandardInput().CopyTo($given)
	$line = [Text.Encoding]::UTF8.GetString($given.ToArray()) -replace '[\r\n]', ''
}
$bytes = (New-Object Text.UTF8Encoding $false).GetBytes($line + [char]10)
for ($try = 0; $try -lt 200; $try++) {
	try { $events = [IO.File]::Open($env:JENTERA_EVENTS, 'Append', 'Write', 'Read'); break } catch { Start-Sleep -Milliseconds 10 }
}
$events.Write($bytes, 0, $bytes.Length)
$events.Close()
exit 0
`

// startPC runs the program that the variable names and notes how it ended. The arguments go
// on exactly as they came: PowerShell 5 itself loses the quotes in them.
const startPC = `$start = New-Object Diagnostics.ProcessStartInfo $env:JENTERA_PROGRAM
$start.Arguments = [Environment]::CommandLine -replace '(?s)^.*?\\start\.ps1"? ?', ''
$start.UseShellExecute = $false
$program = [Diagnostics.Process]::Start($start)
try { $program.WaitForExit() } finally {
	if ($program.HasExited) { & $env:JENTERA_HOOK "{""jentera_exit"":$($program.ExitCode)}" }
}
`

// powershell runs a script file whatever the computer says about scripts.
var powershell = []string{"powershell.exe", "-NoLogo", "-NoProfile", "-ExecutionPolicy", "Bypass", "-File"}

// codexHookPC is what Codex runs, in a PowerShell of its own that may allow no script files.
const codexHookPC = "iex (gc -Raw -LiteralPath $env:JENTERA_HOOK)"

// quotesPC are all that PowerShell takes for a single quote.
var quotesPC = regexp.MustCompile("['\u2018\u2019\u201a\u201b]")

// quotePC makes s one string for PowerShell.
func quotePC(s string) string { return "'" + quotesPC.ReplaceAllString(s, "$0$0") + "'" }

// onPC is the end of command for a Windows computer.
func (p program) onPC(ctx context.Context, conn Runner, dir string, args []string) (command []string, env map[string]string, err error) {
	files := map[string]string{"events": "", "hook.ps1": hookPC, "start.ps1": startPC}
	if p.provider == Claude {
		// The hooks need no shell. The status line gets one: Git Bash, which takes no
		// backslashes, or else PowerShell.
		settings, err := json.Marshal(claudeHooks(
			map[string]any{"type": "command", "command": powershell[0], "args": slices.Concat(powershell[1:], []string{dir + `\hook.ps1`})},
			map[string]any{"type": "command", "command": strings.Join(powershell, " ") + ` "` + strings.ReplaceAll(dir, `\`, "/") + `/hook.ps1"`}))
		if err != nil {
			return nil, nil, err
		}
		files["settings.json"] = string(settings)
		args = append([]string{"--settings", dir + `\settings.json`}, args...)
	}
	script := "$ErrorActionPreference = 'Stop'; $dir = " + quotePC(dir) + `
$null = New-Item -ItemType Directory -Force $dir
Get-ChildItem (Split-Path $dir) -Directory | Where-Object LastWriteTime -lt (Get-Date).AddDays(-30) | Remove-Item -Recurse -Force -ErrorAction SilentlyContinue
`
	for name, text := range files {
		script += `[IO.File]::WriteAllText("$dir\` + name + `", ` + quotePC(text) + ")\n"
	}
	if _, err := output(ctx, conn, server.ExecInput{Script: script}); err != nil {
		return nil, nil, err
	}
	env = p.env()
	env["JENTERA_HOOK"], env["JENTERA_EVENTS"] = dir+`\hook.ps1`, dir+`\events`
	if extension := strings.ToLower(p.path[strings.LastIndexByte(p.path, '.')+1:]); extension == "cmd" || extension == "bat" {
		// shortcut: npm installs a batch file, for which the agent of the computer has to
		// write the arguments, so nothing notes how that ended.
		return append([]string{p.path}, args...), env, nil
	}
	env["JENTERA_PROGRAM"] = p.path
	return slices.Concat(powershell, []string{dir + `\start.ps1`}, args), env, nil
}

// pcEvents reads the events of a Windows computer, where a command every few seconds would
// cost too much.
type pcEvents struct {
	files *sftp.Client
	home  string // as SFTP writes a path there
}

func openPC(ctx context.Context, conn *server.Conn) (*pcEvents, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	// PowerShell and SFTP can have different home folders.
	home, err := output(ctx, conn, server.ExecInput{Script: "$HOME"})
	if err != nil {
		return nil, err
	}
	files, err := sftp.NewClient(conn.Client)
	if err != nil {
		return nil, err
	}
	return &pcEvents{files, "/" + strings.ReplaceAll(strings.TrimSpace(home), `\`, "/")}, nil
}

// read is readEvents.
func (e *pcEvents) read(runs []RunRecord) (map[uuid.UUID][]byte, error) {
	news := map[uuid.UUID][]byte{}
	for _, r := range runs {
		f, err := e.files.Open(e.home + "/.jentera/runs/" + r.ID.String() + "/events")
		if errors.Is(err, os.ErrNotExist) { // the run started before Jentera wrote them there
			continue
		}
		if err != nil {
			return nil, err
		}
		text, err := io.ReadAll(io.NewSectionReader(f, r.ReadBytes, readMax))
		_ = f.Close()
		if err != nil {
			return nil, err
		}
		news[r.ID] = wholeLines(text)
	}
	return news, nil
}
