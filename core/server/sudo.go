package server

import "fmt"

// SudoRefused finds what sudo and the shell say when plain sudo runs nothing for the user
// of Jentera, who may run only jentera-sudo: sudo-rs of new Ubuntus, the older sudo, its
// question for a password, and a server without the program. It is for regexp and grep -E.
const SudoRefused = `sudo: I.m sorry|sudo: a (password|terminal) is required|sudo: interactive authentication is required|` +
	`\[sudo[]:]|incorrect password attempt|is not in the sudoers file|is not allowed to (execute|run sudo)|may not run sudo|` +
	`no new privileges|sudo: (command )?not found|sudo tidak aktif untuk Jentera`

// RootAdvice tells an AI how a command gets root on the server, or what the user has to do
// first. page is the address of the server in the web app, or "".
func (v *Server) RootAdvice(page string) string {
	const never = " Do not look for another way to root. Never type a password or ask for one; Ctrl+C ends a question for it."
	where := fmt.Sprintf("the page of the server %q in Jentera", v.Name)
	if page != "" {
		where += " (" + page + ")"
	}
	reinstall := fmt.Sprintf(`open %s, press "Pasang ulang" (or "Perbarui") under "Jentera Agent", then "Buat perintah baru", and run that command where the page says`, where)
	switch {
	case v.Agent:
		return "This is the computer of a person. For a command that needs root or Administrator write jentera-admin COMMAND, without sudo. " +
			"The system asks on the screen of that computer, so somebody has to be there: tell the user before you run it." + never
	case v.Sudo == "active":
		return "Plain sudo is refused here on purpose. Write jentera-sudo instead: jentera-sudo COMMAND. It waits until a person allows the command in Jentera, " +
			"for up to 10 minutes, so give it that time. It takes no options of sudo and no stdin, and runs in /, so write full paths. " +
			"For several commands use jentera-sudo sh -c '...'. Use options that ask nothing, like -y. Only for a program that the user has to answer, for example with a password, " +
			"write jentera-sudo -t COMMAND in a terminal session and let the user type there." + never
	case v.Sudo == "held":
		reason := "a safety check failed"
		if v.SudoHeldReason != nil {
			reason = *v.SudoHeldReason
		}
		return "Sudo is on hold on this server, so nothing can run as root, also not with jentera-sudo. The reason: " + reason +
			". Tell the user, who can repair it: " + reinstall + "." + never
	}
	return "Sudo is not active on this server, so nothing can run as root, also not with jentera-sudo. No tool and no new connection of your app changes that; only the user can. " +
		"Do the work without root when that is possible. Else give the user these steps: " + reinstall +
		`, and answer y to "Aktifkan sudo lewat persetujuan?", because Enter alone means no. After that write jentera-sudo instead of sudo, and a person allows each command in Jentera.` + never
}
