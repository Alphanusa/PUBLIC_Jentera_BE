package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/alphanusa/public_jentera_be/core/server"
)

// TestMain lets this program be the agent that TestOnPC starts. It writes down what it got.
func TestMain(m *testing.M) {
	if file := os.Getenv("JENTERA_TEST_ARGS"); file != "" {
		raw, _ := json.Marshal(os.Args[1:])
		if os.WriteFile(file, raw, 0o600) != nil {
			os.Exit(1)
		}
		os.Exit(3)
	}
	os.Exit(m.Run())
}

// herePC runs the scripts of this computer as the agent of a Windows computer does.
type herePC struct{ dir string }

func (h herePC) Exec(ctx context.Context, in server.ExecInput, stdout, stderr io.Writer) (int, error) {
	file := filepath.Join(h.dir, "script.ps1")
	if err := os.WriteFile(file, []byte("\ufeff"+in.Script), 0o600); err != nil {
		return 0, err
	}
	cmd := exec.CommandContext(ctx, powershell[0], append(powershell[1:len(powershell):len(powershell)], file)...)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	err := cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		err = nil
	}
	return cmd.ProcessState.ExitCode(), err
}

// TestOnPC starts a program on Windows and runs the hooks as Codex and Claude Code do.
func TestOnPC(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("needs Windows, see ci.yml")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(t.TempDir(), "Nama O'Saya é") // what breaks scripts
	dir := home + `\.jentera\runs\` + uuid.NewString()
	p := program{provider: Claude, path: self, platform: server.PlatformWindows}
	args := []string{"--x", `satu "dua" 100% & tiga`, "baris\ndua é \\", ""}
	command, env, err := p.onPC(t.Context(), herePC{t.TempDir()}, dir, args)
	if err != nil {
		t.Fatal(err)
	}
	got := filepath.Join(t.TempDir(), "args")
	environment := append(os.Environ(), "JENTERA_TEST_ARGS="+got)
	for name, value := range env {
		environment = append(environment, name+"="+value)
	}
	start := exec.Command(command[0], command[1:]...)
	start.Env = environment
	if out, err := start.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	raw, _ := os.ReadFile(got)
	var passed []string
	if err := json.Unmarshal(raw, &passed); err != nil || !slices.Equal(passed, slices.Concat([]string{"--settings", dir + `\settings.json`}, args)) {
		t.Errorf("the program got %q", passed)
	}

	var settings struct {
		Hooks map[string][]struct {
			Hooks []struct {
				Command string
				Args    []string
			}
		}
		StatusLine struct{ Command string }
	}
	raw, _ = os.ReadFile(dir + `\settings.json`)
	if err := json.Unmarshal(raw, &settings); err != nil {
		t.Fatal(err)
	}
	stop := settings.Hooks["Stop"][0].Hooks[0]
	want := []string{`{"jentera_exit":3}`}
	var wait sync.WaitGroup
	for i, hook := range [][]string{
		append([]string{stop.Command}, stop.Args...),
		{powershell[0], "-NoProfile", "-Command", codexHookPC + "\nif ($?) { exit 0 }\nexit 1"}, // as Codex does
		{powershell[0], "-NoProfile", "-Command", settings.StatusLine.Command},
	} {
		for n := range 3 { // several at once, as when tools run side by side
			line := fmt.Sprintf(`{"hook_event_name":"Stop","last_assistant_message":"%d %d é ✓ \n"}`, i, n)
			want = append(want, line)
			wait.Go(func() {
				cmd := exec.Command(hook[0], hook[1:]...)
				cmd.Env, cmd.Stdin = environment, strings.NewReader(line+"\n")
				if out, err := cmd.CombinedOutput(); err != nil || len(out) > 0 {
					t.Errorf("%q: %v: %s", hook, err, out)
				}
			})
		}
	}
	wait.Wait()
	raw, _ = os.ReadFile(dir + `\events`)
	stored := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	slices.Sort(stored)
	slices.Sort(want)
	if !slices.Equal(stored, want) {
		t.Errorf("stored %q\nwant %q", stored, want)
	}
}
