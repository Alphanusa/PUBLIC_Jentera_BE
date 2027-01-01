package ai

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"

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
		{"sudo is active", server.Server{Sudo: "active", ProjectFolder: "/srv/projects"}, []string{"jentera-sudo COMMAND", "outside your own sandbox", "belong in /srv/projects,", "https://github.com/OWNER/REPO.git"}, []string{"Nothing can run as root"}},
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

func TestSkillGuide(t *testing.T) {
	windows := program{provider: Claude, platform: server.PlatformWindows}
	dir := windows.skillsAt(`C:\Users\a`, uuid.Nil)
	got := windows.skillGuide(dir, []Skill{{Name: "satu", About: "Pertama.", Always: true}, {Name: "dua", About: "Kedua.", Needs: "Python 3", Files: make([]SkillFile, 2)}})
	want := "\nRead these guides of the user before you start, and follow them in the whole task:\n- satu: Pertama. File: " + dir + `\satu\SKILL.md` +
		"\n\nYour leader chose these guides of the user for the task. Read one when you come to the work that it is for:\n- dua: Kedua. Needs: Python 3 File: " + dir + `\dua\SKILL.md` + "\nA path in a guide"
	if !strings.HasPrefix(got, want) || !strings.HasPrefix(dir, `C:\Users\a\.jentera\runs\`) {
		t.Errorf("guide = %s\nwant %s", got, want)
	}
	if none := windows.skillGuide(dir, nil); none != "" {
		t.Errorf("without skills: %s", none)
	}
}
