package server

import (
	"regexp"
	"strings"
	"testing"
)

func TestRootAdvice(t *testing.T) {
	reason, page := "/etc/sudoers.d/jentera tidak aman: tidak ada", "https://jentera.contoh.id/server/1"
	for _, test := range []struct {
		name  string
		on    Server
		has   []string
		hasNo []string
	}{
		{"active", Server{Sudo: "active"}, []string{"jentera-sudo COMMAND"}, []string{page, "Pasang ulang", "jentera-admin"}},
		{"held", Server{Sudo: "held", SudoHeldReason: &reason}, []string{reason, page, "Pasang ulang"}, []string{"jentera-sudo COMMAND"}},
		{"off", Server{Sudo: "off"}, []string{"not active", page, "Pasang ulang", "Aktifkan sudo lewat persetujuan?"}, []string{"jentera-sudo COMMAND"}},
		{"a computer", Server{Sudo: "off", Agent: true}, []string{"jentera-admin COMMAND"}, []string{"jentera-sudo", page}},
	} {
		advice := test.on.RootAdvice(page)
		for _, text := range test.has {
			if !strings.Contains(advice, text) {
				t.Errorf("%s: no %q in %q", test.name, text, advice)
			}
		}
		for _, text := range test.hasNo {
			if strings.Contains(advice, text) {
				t.Errorf("%s: %q in %q", test.name, text, advice)
			}
		}
	}
}

func TestSudoRefused(t *testing.T) {
	refused := regexp.MustCompile(SudoRefused)
	for text, want := range map[string]bool{
		"sudo: I'm sorry jentera. I'm afraid I can't do that":                           true, // sudo-rs
		"sudo: interactive authentication is required":                                  true,
		"[sudo: authenticate] Password: ":                                               true,
		"[sudo] password for jentera: ":                                                 true, // the older sudo
		"sudo: a password is required":                                                  true,
		"sudo: 3 incorrect password attempts":                                           true,
		"jentera is not in the sudoers file.":                                           true,
		"Sorry, user jentera is not allowed to execute '/usr/bin/id' as root on web.":   true,
		"bash: line 1: sudo: command not found":                                         true,
		"sh: 1: jentera-sudo: not found":                                                true,
		"jentera-sudo: sudo tidak aktif untuk Jentera x: open izin.pub: no such file":   true,
		"sudo: unable to resolve host web: Name or service not known":                   false,
		"sudo: ls2: command not found":                                                  false,
		"jentera-sudo: menunggu persetujuan di Jentera, paling lama 10m0s\nuid=0(root)": false,
		"jentera-sudo: ditolak di Jentera":                                              false,
	} {
		if got := refused.MatchString(text); got != want {
			t.Errorf("%q: %v", text, got)
		}
	}
}
