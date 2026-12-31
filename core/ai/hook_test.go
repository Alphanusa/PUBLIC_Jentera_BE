package ai

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alphanusa/public_jentera_be/core/server"
)

// TestHook runs the hook as the programs do, with what they give it on stdin.
func TestHook(t *testing.T) {
	advice := (&server.Server{Name: "web", Sudo: "active"}).RootAdvice("") + inSandbox
	quoted, _ := json.Marshal(advice)
	for _, test := range []struct {
		name, event, tool, output string
		advised                   bool
	}{
		{"sudo-rs", "PostToolUseFailure", "Bash", "Exit code 1\nsudo: I'm sorry jentera. I'm afraid I can't do that", true},
		{"sudo", "PostToolUse", "Bash", "sudo: a terminal is required to read the password; either use the -S option\nsudo: a password is required", true},
		{"a question for the password", "PostToolUse", "Bash", "[sudo] password for jentera: ", true},
		{"a sandbox", "PostToolUse", "Bash", `sudo: The "no new privileges" flag is set, which prevents sudo from running as root.`, true},
		{"no program", "PostToolUseFailure", "Bash", "/bin/sh: 1: jentera-sudo: not found", true},
		{"a warning of a sudo that works", "PostToolUse", "Bash", "sudo: unable to resolve host web: Name or service not known\n0", false},
		{"a refusal by a person", "PostToolUseFailure", "Bash", "Exit code 77\njentera-sudo: ditolak di Jentera", false},
		{"a file about sudo", "PostToolUse", "Read", "jentera is not in the sudoers file", false},
		{"before a command", "PermissionRequest", "Bash", "sudo: a password is required", false},
	} {
		line, _ := json.Marshal(map[string]any{"session_id": "x", "hook_event_name": test.event, "tool_name": test.tool, "tool_response": test.output})
		events := filepath.Join(t.TempDir(), "events")
		cmd := exec.Command("sh", "-c", hook)
		cmd.Stdin = strings.NewReader(string(line) + "\n")
		cmd.Env = append(os.Environ(), "JENTERA_EVENTS="+events, "JENTERA_SUDO_ADVICE="+string(quoted))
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
		if got := answer.Specific; test.advised != (got.AdditionalContext == advice) || test.advised != (got.HookEventName == test.event) {
			t.Errorf("%s: answered %q", test.name, out)
		}
	}
}
