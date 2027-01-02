package ai

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/alphanusa/public_jentera_be/core/connection"
	"github.com/alphanusa/public_jentera_be/core/server"
)

// TestHook runs the hook as the programs do, with what they give it on stdin.
func TestHook(t *testing.T) {
	advice := (&server.Server{Name: "web", Sudo: "active"}).RootAdvice("") + inSandbox
	quoted, _ := json.Marshal(advice)
	gitHub, _ := json.Marshal(server.GitHubAdvice)
	for _, test := range []struct {
		name, event, tool, output string
		advised                   bool
		gitHub                    bool
	}{
		{"sudo-rs", "PostToolUseFailure", "Bash", "Exit code 1\nsudo: I'm sorry jentera. I'm afraid I can't do that", true, false},
		{"sudo", "PostToolUse", "Bash", "sudo: a terminal is required to read the password; either use the -S option\nsudo: a password is required", true, false},
		{"a question for the password", "PostToolUse", "Bash", "[sudo] password for jentera: ", true, false},
		{"a sandbox", "PostToolUse", "Bash", `sudo: The "no new privileges" flag is set, which prevents sudo from running as root.`, true, false},
		{"no program", "PostToolUseFailure", "Bash", "/bin/sh: 1: jentera-sudo: not found", true, false},
		{"a warning of a sudo that works", "PostToolUse", "Bash", "sudo: unable to resolve host web: Name or service not known\n0", false, false},
		{"a refusal by a person", "PostToolUseFailure", "Bash", "Exit code 77\njentera-sudo: ditolak di Jentera", false, false},
		{"a file about sudo", "PostToolUse", "Read", "jentera is not in the sudoers file", false, false},
		{"before a command", "PermissionRequest", "Bash", "sudo: a password is required", false, false},
		{"gh without a login", "PostToolUseFailure", "Bash", "To get started with GitHub CLI, please run:  gh auth login\nAlternatively, populate the GH_TOKEN environment variable", false, true},
		{"git over ssh", "PostToolUseFailure", "Bash", "git@github.com: Permission denied (publickey).\nfatal: Could not read from remote repository.", false, true},
		{"git over ssh on a new server", "PostToolUseFailure", "Bash", "Cloning into 'web'...\nHost key verification failed.", false, true},
		{"git without a login", "PostToolUseFailure", "Bash", "fatal: could not read Username for 'https://github.com': No such device or address", false, true},
		{"git elsewhere", "PostToolUseFailure", "Bash", "fatal: could not read Username for 'https://gitlab.com': No such device or address", false, false},
	} {
		line, _ := json.Marshal(map[string]any{"session_id": "x", "hook_event_name": test.event, "tool_name": test.tool, "tool_response": test.output})
		events := filepath.Join(t.TempDir(), "events")
		cmd := exec.Command("sh", "-c", hook)
		cmd.Stdin = strings.NewReader(string(line) + "\n")
		cmd.Env = append(os.Environ(), "JENTERA_EVENTS="+events, "JENTERA_SUDO_ADVICE="+string(quoted), "JENTERA_GITHUB_ADVICE="+string(gitHub))
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%s: %v", test.name, err)
		}
		if stored, _ := os.ReadFile(events); string(stored) != string(line)+"\n" {
			t.Errorf("%s: stored %q", test.name, stored)
		}
		var answer struct {
			Specific struct{ HookEventName, AdditionalContext string } `json:"hookSpecificOutput"`
		}
		if len(out) > 0 {
			if err := json.Unmarshal(out, &answer); err != nil {
				t.Errorf("%s: %q: %v", test.name, out, err)
			}
		}
		if got := answer.Specific; test.advised != (got.AdditionalContext == advice) || test.gitHub != (got.AdditionalContext == server.GitHubAdvice) ||
			(test.advised || test.gitHub) != (got.HookEventName == test.event) {
			t.Errorf("%s: answered %q", test.name, out)
		}
	}
}

func TestMachine(t *testing.T) {
	for _, test := range []struct {
		name     string
		on       server.Server
		has, not []string
	}{
		{"sudo is active", server.Server{Sudo: "active", ProjectFolder: "/srv/projects"}, []string{"jentera-sudo COMMAND", "outside your own sandbox", "belong in /srv/projects,", "https://github.com/OWNER/REPO.git"}, []string{"Nothing can run as root", "jentera/heavy"}},
		{"a limit for heavy commands", server.Server{HeavyLimit: 2}, []string{"at most 2 heavy commands", "~/.jentera/heavy COMMAND"}, nil},
		{"sudo is off", server.Server{Sudo: "off"}, []string{"Nothing can run as root"}, []string{"jentera-sudo COMMAND", "outside your own sandbox"}},
		{"sudo is held", server.Server{Sudo: "held"}, []string{"Nothing can run as root"}, []string{"jentera-sudo COMMAND"}},
		{"a computer", server.Server{Agent: true, Platform: server.PlatformWindows, ProjectFolder: "/C:/Users/a/projects"}, []string{"jentera-admin COMMAND", "belong in C:/Users/a/projects,"}, []string{"jentera-sudo COMMAND"}},
	} {
		got := machine(&test.on)
		for _, text := range test.has {
			if !strings.Contains(got, text) {
				t.Errorf("%s: %q is missing in %s", test.name, text, got)
			}
		}
		for _, text := range test.not {
			if strings.Contains(got, text) {
				t.Errorf("%s: %q is in %s", test.name, text, got)
			}
		}
	}
}

func TestReferenceGuide(t *testing.T) {
	if none := referenceGuide(nil); none != "" {
		t.Errorf("without references: %s", none)
	}
	got := referenceGuide([]connection.Reference{{Name: "Repo", URL: "https://github.com/a/b"}, {Name: "Spesifikasi", URL: "https://docs.test/x"}})
	if !strings.HasPrefix(got, "\nReferences") || !strings.HasSuffix(got, ":\n- Repo: https://github.com/a/b\n- Spesifikasi: https://docs.test/x\n") {
		t.Errorf("guide = %s", got)
	}
}

func TestSkillGuide(t *testing.T) {
	windows := program{provider: Claude, platform: server.PlatformWindows}
	dir := windows.skillsAt(`C:\Users\a`, uuid.Nil, gotSkills)
	all := []Skill{{Name: "satu", About: "Pertama.", Always: true, Files: make([]SkillFile, 1)}, {Name: "lain"}, {Name: "dua", About: "Kedua.", Needs: "Python 3", Files: make([]SkillFile, 2)}}
	got := windows.skillGuide(dir, all)
	want := "\nRead these guides of the user before you start, and follow them in the whole task:\n- satu: Pertama. File: " + dir + `\satu\SKILL.md` +
		"\n\nYour leader chose these guides of the user for the task. Read one when you come to the work that it is for:\n- dua: Kedua. Needs: Python 3 File: " + dir + `\dua\SKILL.md` + "\nA path in a guide"
	if !strings.HasPrefix(got, want) || !strings.HasPrefix(dir, `C:\Users\a\.jentera\runs\`) {
		t.Errorf("guide = %s\nwant %s", got, want)
	}
	if none := windows.skillGuide(dir, nil); none != "" {
		t.Errorf("without skills: %s", none)
	}
	if got := newSkillGuide("/x/new-skills", all); !strings.Contains(got, "/x/new-skills/NAME/SKILL.md") || !strings.HasSuffix(got, "did not get them: lain. When what you found belongs in one of them, say so in your report and write no skill.\n") {
		t.Errorf("guide for new skills = %s", got)
	}
}

// here runs commands on this computer.
type here struct{ home string }

func (h here) Exec(ctx context.Context, in server.ExecInput, stdout, stderr io.Writer) (int, error) {
	cmd := exec.CommandContext(ctx, "sh", "-c", in.Script)
	cmd.Env, cmd.Stdin, cmd.Stdout, cmd.Stderr = append(os.Environ(), "HOME="+h.home), in.Stdin, stdout, stderr
	err := cmd.Run()
	return cmd.ProcessState.ExitCode(), err
}

func TestReadNewSkills(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".jentera", "runs", uuid.Nil.String())
	write := func(name, text string) {
		t.Helper()
		name = filepath.Join(dir, name)
		if err := errors.Join(os.MkdirAll(filepath.Dir(name), 0o700), os.WriteFile(name, []byte(text), 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	read := func() string {
		t.Helper()
		got, wrote, err := readNewSkills(t.Context(), here{home}, uuid.Nil)
		if err != nil {
			return err.Error()
		}
		all := []string{strings.Join(got, "+")}
		for _, skill := range wrote {
			for _, f := range skill.Files {
				all = append(all, skill.Name+"/"+f.Path+"="+string(f.Data))
			}
		}
		slices.Sort(all[1:])
		return strings.Join(all, " ")
	}
	if got := read(); got != "" {
		t.Errorf("without a folder: %q", got)
	}
	write("skills/lama/SKILL.md", "x")
	write("new-skills/rilis/SKILL.md", "isi")
	write("new-skills/rilis/scripts/a.sh", "true")
	write("new-skills/rilis/scripts/__pycache__/a.pyc", "sampah")
	write("rahasia", "kunci")
	if err := os.Symlink(filepath.Join(dir, "rahasia"), filepath.Join(dir, "new-skills/rilis/tautan")); err != nil {
		t.Fatal(err)
	}
	if got := read(); got != "lama rilis/SKILL.md=isi rilis/scripts/a.sh=true" {
		t.Errorf("read %q", got)
	}
	if got := read(); got != "" {
		t.Errorf("the same skills came again: %q", got)
	}
	write("new-skills/SKILL.md", "tanpa folder")
	if got := read(); got != "there is no folder with a skill" {
		t.Errorf("without the folder of a skill: %q", got)
	}
	write("new-skills/besar/isi", strings.Repeat("x", maxTaken+1))
	if got := read(); got != "unexpected EOF" {
		t.Errorf("too large: %q", got)
	}
}
