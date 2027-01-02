package ai

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/alphanusa/public_jentera_be/core/server"
)

// The oldest versions that were tested with Jentera.
var minVersion = map[string]string{Codex: "0.180.0", Claude: "2.1.358"}

// Names of the programs for people.
var productName = map[string]string{Codex: "Codex", Claude: "Claude Code"}

// The official installers, for the platform and provider. They also update.
var installers = map[string]map[string]string{
	server.PlatformLinux: {
		Codex:  "curl -fsSL https://chatgpt.com/codex/install.sh | sh",
		Claude: "curl -fsSL https://claude.ai/install.sh | bash",
	},
	server.PlatformWindows: {
		Codex:  "irm https://chatgpt.com/codex/install.ps1 | iex",
		Claude: "irm https://claude.ai/install.ps1 | iex",
	},
}

var versionPattern = regexp.MustCompile(`\d+\.\d+\.\d+`)

// older compares versions of three numbers.
func older(version, than string) bool {
	a, b := strings.Split(version, "."), strings.Split(than, ".")
	for i := range min(len(a), len(b)) {
		x, _ := strconv.Atoi(a[i])
		y, _ := strconv.Atoi(b[i])
		if x != y {
			return x < y
		}
	}
	return false
}

// Runner runs commands where the programs are, as *server.Conn does.
type Runner interface {
	Exec(ctx context.Context, in server.ExecInput, stdout, stderr io.Writer) (int, error)
}

// survey is what a look at a server found.
type survey struct {
	home     string
	programs map[string]program
	// own tells for which programs a person has settings of their own.
	own map[string]bool
	// folders are those of the accounts, by id.
	folders map[string]folder
}

type folder struct {
	key     bool
	tokenAt *time.Time
}

// look finds the programs, also where only the user's shell knows them (nvm, brew), and
// the folders of the accounts. It opens no file of a login.
const look = `
printf 'home\t%s\n' "$HOME"
for name in codex claude; do
	file=$(command -v "$name")
	case $file in /*) ;; *) file=$(timeout 10 "${SHELL:-/bin/sh}" -ilc "command -v $name" </dev/null 2>/dev/null | tail -n 1) ;; esac
	case $file in /*) ;; *) continue ;; esac
	printf 'program\t%s\t%s\t%s\n' "$name" "$file" "$(PATH="${file%/*}:$PATH" timeout 20 "$file" --version </dev/null 2>/dev/null | head -n 1)"
done
[ -d "$HOME/.codex" ] && printf 'own\tcodex\n'
{ [ -d "$HOME/.claude" ] || [ -f "$HOME/.claude.json" ]; } && printf 'own\tclaude\n'
for dir in "$HOME"/.jentera/ai/*/; do
	[ -d "$dir" ] || continue
	id=$(basename "$dir")
	printf 'folder\t%s\n' "$id"
	[ -f "$dir/key" ] && printf 'key\t%s\n' "$id"
	[ -f "$dir/token" ] && printf 'token\t%s\t%s\n' "$id" "$(stat -c %Y "$dir/token")"
done
exit 0`

// Without "exit 0", a computer where no account has a folder yet would count as a failure.
const lookWindows = `
"home` + "`t" + `$HOME"
$env:PATH = "$HOME\.local\bin;$env:PATH"
foreach ($name in 'codex', 'claude') {
	$found = Get-Command $name -CommandType Application -ErrorAction SilentlyContinue | Select-Object -First 1
	if ($found) { "program` + "`t$name`t$($found.Source)`t" + `$(& $found.Source --version 2>$null | Select-Object -First 1)" }
}
if (Test-Path "$HOME\.codex") { "own` + "`t" + `codex" }
if ((Test-Path "$HOME\.claude") -or (Test-Path "$HOME\.claude.json")) { "own` + "`t" + `claude" }
Get-ChildItem "$HOME\.jentera\ai" -Directory -ErrorAction SilentlyContinue | ForEach-Object { "folder` + "`t" + `$($_.Name)" }
exit 0`

func lookAt(ctx context.Context, conn Runner, platform string) (*survey, error) {
	script := look
	if platform == server.PlatformWindows {
		script = lookWindows
	}
	out, err := output(ctx, conn, server.ExecInput{Script: script})
	if err != nil {
		return nil, err
	}
	s := &survey{programs: map[string]program{}, own: map[string]bool{}, folders: map[string]folder{}}
	for line := range strings.Lines(out) {
		field := append(strings.Split(strings.TrimRight(line, "\r\n"), "\t"), "", "", "")
		switch name := field[1]; field[0] {
		case "home":
			s.home = name
		case "program":
			s.programs[name] = program{provider: name, path: field[2], version: versionPattern.FindString(field[3]), platform: platform}
		case "own":
			s.own[name] = true
		case "folder":
			s.folders[name] = folder{}
		case "key":
			s.folders[name] = folder{key: true}
		case "token":
			at, _ := strconv.ParseInt(field[2], 10, 64)
			made := time.Unix(at, 0)
			s.folders[name] = folder{key: s.folders[name].key, tokenAt: &made}
		}
	}
	if s.home == "" {
		return nil, errors.New("no home folder in the answer")
	}
	return s, nil
}

// program is Codex or Claude Code on a server, for one account.
type program struct {
	provider string
	path     string
	version  string
	platform string
	// dir is where the program keeps the account. "" is its own place, with the login
	// that a person already had.
	dir string
}

func (p program) of(home string, a *AccountRecord) program {
	if a.Kind == KindBuiltin {
		return p
	}
	return p.at(home, a.folder())
}

// at is the program with the login in a folder, or with "" the login that it has by itself.
func (p program) at(home, folder string) program {
	switch {
	case folder == "":
		p.dir = ""
	case p.platform == server.PlatformWindows:
		p.dir = home + `\.jentera\ai\` + folder
	default:
		p.dir = home + "/.jentera/ai/" + folder
	}
	return p
}

// folder is the name of the folder that the login of the account is in.
func (a *AccountRecord) folder() string {
	if a.ProfileID != nil { // the same for every Jentera that the computer lets use it
		return a.ProfileID.String()
	}
	return a.ID.String()
}

func (p program) env() map[string]string {
	if p.dir == "" {
		return map[string]string{}
	}
	return map[string]string{map[string]string{Codex: "CODEX_HOME", Claude: "CLAUDE_CONFIG_DIR"}[p.provider]: p.dir}
}

// shell is the start of a shell script that runs the program: npm installs one that needs
// node from the same folder, and a token of a Claude subscription goes in by a variable.
func (p program) shell() string {
	script := "PATH=" + server.Quote(path.Dir(p.path)) + `:"$PATH"; export PATH` + "\n"
	for name, value := range p.env() {
		script += "export " + name + "=" + server.Quote(value) + "\n"
	}
	if p.provider == Claude && p.dir != "" {
		token := server.Quote(p.dir + "/token")
		script += "if [ -f " + token + " ]; then CLAUDE_CODE_OAUTH_TOKEN=$(cat " + token + "); export CLAUDE_CODE_OAUTH_TOKEN; fi\n"
	}
	return script
}

// run is a command that runs the program with args.
func (p program) run(args ...string) server.ExecInput {
	if p.platform == server.PlatformWindows {
		return server.ExecInput{Argv: append([]string{p.path}, args...), Env: p.env()}
	}
	script := p.shell() + "exec " + server.Quote(p.path)
	for _, arg := range args {
		script += " " + server.Quote(arg)
	}
	return server.ExecInput{Script: script}
}

// prepare makes the folder of the account, and tells Claude Code that its first questions,
// on colors and such, were answered.
func (p program) prepare(ctx context.Context, conn Runner) error {
	if p.dir == "" {
		return nil
	}
	dir, script := server.Quote(p.dir), ""
	if p.platform == server.PlatformWindows {
		dir = "'" + strings.ReplaceAll(p.dir, "'", "''") + "'"
		script = "$null = New-Item -ItemType Directory -Force " + dir
		if p.provider == Claude {
			script += "; if (-not (Test-Path (" + dir + ` + '\.claude.json'))) { '{"hasCompletedOnboarding":true}' | Set-Content -Encoding ascii (` + dir + ` + '\.claude.json') }`
		}
	} else {
		script = "umask 077; mkdir -p " + dir
		if p.provider == Claude {
			script += "; [ -f " + dir + `/.claude.json ] || printf '{"hasCompletedOnboarding":true}' > ` + dir + "/.claude.json"
		}
	}
	_, err := output(ctx, conn, server.ExecInput{Script: script})
	return err
}

// tail keeps the end of what is written to it, for errors.
type tail struct{ bytes.Buffer }

func (t *tail) Write(p []byte) (int, error) {
	t.Buffer.Write(p)
	if t.Len() > 4000 {
		t.Next(t.Len() - 2000)
	}
	return len(p), nil
}

// exitError tells how a command failed.
func exitError(code int, stderr *tail) error {
	why := strings.TrimSpace(stderr.String())
	if why == "" {
		why = "no error message"
	}
	if code > math.MaxInt32 { // Windows has no negative codes: -1 comes as 4294967295
		code -= 1 << 32
	}
	return fmt.Errorf("exit code %d: %s", code, why)
}

// output runs a command to its end and returns what it wrote.
func output(ctx context.Context, conn Runner, in server.ExecInput) (string, error) {
	var stdout bytes.Buffer
	var stderr tail
	code, err := conn.Exec(ctx, in, &stdout, &stderr)
	if err != nil {
		return "", err // a command that ctx cut off may still be writing to stdout
	}
	if code != 0 {
		err = exitError(code, &stderr)
	}
	return stdout.String(), err
}

// talk runs a program that is spoken to: it writes what say returns for every line that
// the program prints, starting with an empty one, until say is done or the program ends.
func talk(ctx context.Context, conn Runner, in server.ExecInput, input <-chan string, say func(line []byte) (answer string, done bool)) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stdin, toProgram := io.Pipe()
	fromProgram, stdout := io.Pipe()
	defer func() { _ = toProgram.Close(); _ = fromProgram.Close() }()
	in.Stdin = stdin
	words := make(chan string, 64)
	go func() {
		for {
			var text string
			select {
			case <-ctx.Done():
				_ = toProgram.Close()
				return
			case text = <-words:
			case text = <-input:
			}
			if _, err := io.WriteString(toProgram, text); err != nil {
				return
			}
		}
	}()
	ended := make(chan error, 1)
	go func() {
		var stderr tail
		code, err := conn.Exec(ctx, in, stdout, &stderr)
		if err == nil && code != 0 {
			err = exitError(code, &stderr)
		}
		_ = stdout.Close()
		_ = stdin.Close()
		ended <- err
	}()
	lines := bufio.NewReader(fromProgram)
	for line, err := []byte(nil), error(nil); ; line, err = lines.ReadBytes('\n') {
		answer, done := say(line)
		if answer != "" {
			words <- answer
		}
		if done {
			return nil
		}
		if err != nil {
			return <-ended
		}
	}
}

// request is a call of the JSON-RPC interface of "codex app-server", which is how the
// official apps use Codex.
type request struct {
	Method string `json:"method"`
	Params any    `json:"params,omitempty"`
}

type rpcMessage struct {
	ID     *int            `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Message string `json:"message"`
	} `json:"error"`
}

func rpcLine(id int, r request) string {
	line, _ := json.Marshal(struct {
		JSONRPC string `json:"jsonrpc"`
		ID      int    `json:"id"`
		request
	}{"2.0", id, r})
	return string(line) + "\n"
}

// hello begins a talk with the app server.
func hello() string {
	return rpcLine(0, request{"initialize", map[string]any{"clientInfo": map[string]string{"name": "jentera", "title": "Jentera", "version": "1"}}}) +
		`{"jsonrpc":"2.0","method":"initialized"}` + "\n"
}

// ask sends requests to Codex and returns the results, with nil for one that failed.
func (p program) ask(ctx context.Context, conn Runner, args []string, requests ...request) ([]json.RawMessage, error) {
	results, left := make([]json.RawMessage, len(requests)), len(requests)
	var failure error
	err := talk(ctx, conn, p.run(append([]string{"app-server"}, args...)...), nil, func(line []byte) (string, bool) {
		if len(line) == 0 {
			text := hello()
			for i, r := range requests {
				text += rpcLine(i+1, r)
			}
			return text, false
		}
		var m rpcMessage
		if json.Unmarshal(line, &m) == nil && m.ID != nil && *m.ID > 0 && *m.ID <= len(requests) {
			results[*m.ID-1] = m.Result
			if m.Error != nil {
				failure = errors.New(requests[*m.ID-1].Method + ": " + m.Error.Message)
			}
			left--
		}
		return "", left == 0
	})
	if err == nil && left > 0 {
		err = errors.New("codex app-server ended early")
	}
	if err == nil && len(requests) == 1 {
		err = failure
	}
	return results, err
}

// guide returns the options that add a text to what the program tells its model, and that let
// it write in the folder writes, if there is one, without a change to the settings of the
// person. Claude Code gets the folder in another way (command).
func (p program) guide(ctx context.Context, conn Runner, folder, text, writes string) []string {
	if p.provider == Claude {
		if p.platform == server.PlatformWindows { // npm installs a batch file, which takes one line
			text = strings.Join(strings.Fields(text), " ")
		}
		return []string{"--append-system-prompt", text}
	}
	// The options replace what the person set, so they have to hold that too.
	results, err := p.ask(ctx, conn, nil, request{"config/read", map[string]any{"includeLayers": false, "cwd": folder}})
	var answer struct {
		Config struct {
			Instructions string `json:"developer_instructions"`
			Sandbox      struct {
				Roots []string `json:"writable_roots"`
			} `json:"sandbox_workspace_write"`
		} `json:"config"`
	}
	if err != nil || json.Unmarshal(results[0], &answer) != nil {
		slog.Warn("Codex did not tell its instructions, so it starts without the guide of Jentera", "error", err)
		return nil
	}
	quoted, _ := json.Marshal(strings.TrimSpace(answer.Config.Instructions + "\n\n" + text)) // also a string of TOML
	options := []string{"-c", "developer_instructions=" + string(quoted)}
	if writes != "" {
		roots, _ := json.Marshal(append(answer.Config.Sandbox.Roots, writes))
		options = append(options, "-c", "sandbox_workspace_write.writable_roots="+string(roots))
	}
	return options
}

// state is what the official program says about its login.
type state struct {
	loggedIn  bool
	email     *string
	plan      *string
	method    string
	expiresAt *time.Time
	limits    *Limits
}

// text returns nil for an empty string.
func text(s string) *string {
	if s = strings.TrimSpace(s); s == "" {
		return nil
	}
	return &s
}

// status asks the program who is logged in.
func (p program) status(ctx context.Context, conn Runner, f folder) (*state, error) {
	if p.provider == Codex {
		return p.codexStatus(ctx, conn)
	}
	if f.key {
		return &state{loggedIn: true, method: MethodAPIKey}, nil
	}
	// It ends with 1 when nobody is logged in.
	out, err := output(ctx, conn, p.run("auth", "status", "--json"))
	var answer struct {
		LoggedIn         *bool  `json:"loggedIn"`
		AuthMethod       string `json:"authMethod"`
		Email            string `json:"email"`
		SubscriptionType string `json:"subscriptionType"`
		LoginExpiresAt   any    `json:"loginExpiresAt"`
	}
	if json.Unmarshal([]byte(out), &answer) != nil || answer.LoggedIn == nil {
		return nil, fmt.Errorf("claude auth status: %w", errors.Join(err, errors.New("no answer")))
	}
	st := &state{loggedIn: *answer.LoggedIn, email: text(answer.Email), plan: text(answer.SubscriptionType), method: MethodBrowser, expiresAt: moment(answer.LoginExpiresAt)}
	switch {
	case f.tokenAt != nil:
		// "claude setup-token" makes tokens for a year.
		until := f.tokenAt.AddDate(1, 0, 0)
		st.method, st.expiresAt = MethodToken, &until
	case strings.Contains(strings.ToLower(answer.AuthMethod), "key"):
		st.method = MethodAPIKey
	}
	return st, nil
}

// moment reads a time that a program wrote as text, seconds, or milliseconds.
func moment(v any) *time.Time {
	var t time.Time
	switch v := v.(type) {
	case string:
		parsed, err := time.Parse(time.RFC3339, v)
		if err != nil {
			return nil
		}
		t = parsed
	case float64:
		if v <= 0 {
			return nil
		}
		if v > 1e11 {
			v /= 1000
		}
		t = time.Unix(int64(v), 0)
	default:
		return nil
	}
	return &t
}

func (p program) codexStatus(ctx context.Context, conn Runner) (*state, error) {
	results, err := p.ask(ctx, conn, nil, request{"account/read", map[string]any{"refreshToken": false}}, request{Method: "account/rateLimits/read"})
	if err != nil {
		return nil, err
	}
	var account struct {
		Account *struct {
			Type     string `json:"type"`
			Email    string `json:"email"`
			PlanType string `json:"planType"`
		} `json:"account"`
	}
	if results[0] == nil || json.Unmarshal(results[0], &account) != nil {
		return nil, errors.New("codex did not say who is logged in")
	}
	if account.Account == nil {
		return &state{}, nil
	}
	st := &state{loggedIn: true, email: text(account.Account.Email), plan: text(account.Account.PlanType), method: MethodBrowser}
	if account.Account.Type == "apiKey" {
		st.method = MethodAPIKey
	}
	st.limits = codexLimits(results[1])
	return st, nil
}

// codexLimits reads the answer of account/rateLimits/read. The windows are told apart by
// their length.
func codexLimits(raw json.RawMessage) *Limits {
	type window struct {
		UsedPercent        float64 `json:"usedPercent"`
		WindowDurationMins int64   `json:"windowDurationMins"`
		ResetsAt           any     `json:"resetsAt"`
	}
	type bucket struct {
		Name               string `json:"limitName"`
		Primary, Secondary *window
	}
	var answer struct {
		RateLimits *bucket            `json:"rateLimits"`
		ByID       map[string]*bucket `json:"rateLimitsByLimitId"`
	}
	if raw == nil || json.Unmarshal(raw, &answer) != nil || answer.RateLimits == nil {
		return nil
	}
	read := func(b *bucket) (five, seven *Limit) {
		for _, w := range []*window{b.Primary, b.Secondary} {
			if w == nil {
				continue
			}
			limit := &Limit{UsedPercent: w.UsedPercent, ResetsAt: moment(w.ResetsAt)}
			switch w.WindowDurationMins {
			case 300:
				five = limit
			case 10080:
				seven = limit
			}
		}
		return five, seven
	}
	limits := &Limits{MeasuredAt: time.Now()}
	limits.FiveHour, limits.SevenDay = read(answer.RateLimits)
	for _, id := range slices.Sorted(maps.Keys(answer.ByID)) {
		b := answer.ByID[id]
		if id == "codex" || b == nil || b.Name == "" { // "codex" is the one for all models
			continue
		}
		if five, seven := read(b); five != nil || seven != nil {
			limits.Models = append(limits.Models, ModelLimits{b.Name, five, seven})
		}
	}
	if limits.FiveHour == nil && limits.SevenDay == nil && limits.Models == nil {
		return nil
	}
	return limits
}

// control sends one request of the interface that the official Agent SDK uses to Claude
// Code. Nothing is asked of a model here, so it uses nothing of the limits.
func (p program) control(ctx context.Context, conn Runner, body string, answer any) error {
	failure := errors.New("claude gave no answer")
	request := `{"type":"control_request","request_id":"1","request":` + body + "}\n"
	err := talk(ctx, conn, p.run("-p", "--strict-mcp-config", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose"), nil, func(line []byte) (string, bool) {
		if len(line) == 0 {
			return request, false
		}
		var m struct {
			Type     string `json:"type"`
			Response struct {
				Error    string          `json:"error"`
				Response json.RawMessage `json:"response"`
			} `json:"response"`
		}
		if json.Unmarshal(line, &m) != nil || m.Type != "control_response" {
			return "", false
		}
		if failure = json.Unmarshal(m.Response.Response, answer); m.Response.Error != "" {
			failure = errors.New("claude: " + m.Response.Error)
		}
		return "", true
	})
	if err != nil {
		return err
	}
	return failure
}

// claudeLimits asks for what /usage of Claude Code shows. The Agent SDK calls this request
// experimental. Without it, the limits come only from the status line of a run.
func (p program) claudeLimits(ctx context.Context, conn Runner) (*Limits, error) {
	type window struct {
		Name        string   `json:"display_name"`
		Utilization *float64 `json:"utilization"`
		ResetsAt    any      `json:"resets_at"`
	}
	var answer struct {
		RateLimits *struct {
			FiveHour *window  `json:"five_hour"`
			SevenDay *window  `json:"seven_day"`
			Models   []window `json:"model_scoped"`
		} `json:"rate_limits"`
	}
	if err := p.control(ctx, conn, `{"subtype":"get_usage","skip_behaviors":true}`, &answer); err != nil || answer.RateLimits == nil {
		return nil, err
	}
	read := func(w *window) *Limit {
		if w == nil || w.Utilization == nil {
			return nil
		}
		return &Limit{UsedPercent: *w.Utilization, ResetsAt: moment(w.ResetsAt)}
	}
	limits := &Limits{FiveHour: read(answer.RateLimits.FiveHour), SevenDay: read(answer.RateLimits.SevenDay), MeasuredAt: time.Now()}
	for i := range answer.RateLimits.Models {
		if w := &answer.RateLimits.Models[i]; read(w) != nil {
			limits.Models = append(limits.Models, ModelLimits{Name: w.Name, SevenDay: read(w)})
		}
	}
	if limits.FiveHour == nil && limits.SevenDay == nil && limits.Models == nil {
		return nil, nil
	}
	return limits, nil
}

// models asks the program which models it offers. Both answer without a login.
func (p program) models(ctx context.Context, conn Runner) ([]CLIModel, error) {
	models := []CLIModel{}
	if p.provider == Codex {
		results, err := p.ask(ctx, conn, nil, request{"model/list", map[string]any{}})
		if err != nil {
			return nil, err
		}
		var answer struct {
			Data []struct {
				Model       string `json:"model"`
				DisplayName string `json:"displayName"`
				Description string `json:"description"`
				Hidden      bool   `json:"hidden"`
				Efforts     []struct {
					Effort string `json:"reasoningEffort"`
				} `json:"supportedReasoningEfforts"`
			} `json:"data"`
		}
		if err := json.Unmarshal(results[0], &answer); err != nil {
			return nil, err
		}
		for _, m := range answer.Data {
			if m.Hidden {
				continue
			}
			model := CLIModel{ID: m.Model, Name: m.DisplayName, Description: m.Description, Efforts: []string{}}
			for _, e := range m.Efforts {
				model.Efforts = append(model.Efforts, e.Effort)
			}
			models = append(models, model)
		}
		return models, nil
	}
	var answer struct {
		Models []struct {
			Value       string   `json:"value"`
			DisplayName string   `json:"displayName"`
			Description string   `json:"description"`
			Efforts     []string `json:"supportedEffortLevels"`
		} `json:"models"`
	}
	err := p.control(ctx, conn, `{"subtype":"initialize"}`, &answer)
	for _, m := range answer.Models {
		if m.Value != "default" { // the choice of no model
			models = append(models, CLIModel{ID: m.Value, Name: m.DisplayName, Description: m.Description, Efforts: append([]string{}, m.Efforts...)})
		}
	}
	if err == nil && len(models) == 0 {
		err = errors.New("claude listed no models")
	}
	return models, err
}
