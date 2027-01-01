package server

import (
	"context"
	"log/slog"
	"net"
	"net/http"

	"golang.org/x/crypto/ssh"

	"github.com/alphanusa/public_jentera_be/core"
)

// gitHelper is the credential helper of git in what Jentera starts on a server. It asks
// Jentera over a socket in the home folder, which the SSH connection brings there, so a
// server never keeps a token. When Jentera has none for a repo, the own settings of the
// user decide, as without Jentera. The answer is for git, except:
//   - a line that begins with "# " is for the person, at once
//   - "quit=1" says that nothing else may be tried. Git does not get it, because it would
//     print this whole text then; without an answer it asks for a name and a password.
//   - any other text without "password=" says why there is no token, for when the own
//     settings of the user have none either
//
// It has no single quotes and no line breaks, because GitEnv puts it between single quotes.
const gitHelper = `!j() { q=$(cat); ` +
	`own() { printf "%s\n" "$q" | (unset GIT_CONFIG_PARAMETERS; git credential "$1"); }; ` +
	`ask() { printf "%s\n" "$q" | curl -qsNf --noproxy jentera --unix-socket "${USERPROFILE:-$HOME}/.jentera/$JENTERA_ID.git.sock" --data-binary @- "http://jentera/$JENTERA_SESSION/$1" 2>/dev/null; }; ` +
	`case $1 in ` +
	`get) a=$(ask get | while IFS= read -r l; do case $l in "# "*) echo "Jentera: ${l#??}" >&2;; *) printf "%s\n" "$l";; esac; done); ` +
	`case $a in *password=*) printf "%s\n" "$a";; quit=*) ;; ` +
	`*) (GIT_TERMINAL_PROMPT=0; export GIT_TERMINAL_PROMPT; own fill) 2>/dev/null || [ -z "$a" ] || echo "Jentera: $a" >&2;; esac;; ` +
	`store) case $q in *username=x-access-token*) ;; *) own approve;; esac;; ` +
	`erase) case $q in *username=x-access-token*) ask erase;; *) own reject;; esac;; ` +
	`esac; }; j`

// gitToken prints the token for a repo, for programs that are not git, such as gh. Without
// an argument it is the repo of the folder.
const gitToken = `!t() { r=${1:-$(git remote get-url origin)}; printf "protocol=https\nhost=github.com\npath=%s\n\n" "${r#*github.com[:/]}" | git credential fill | sed -n "s/^password=//p"; }; t`

// GitEnv makes git in a terminal or command of Jentera ask Jentera how to log in to
// GitHub. The variable is the one that "git -c" uses for its subprocesses. Those of
// GIT_CONFIG_COUNT would not do: Codex takes variables with KEY in the name away from the
// commands that it runs, and git fails when only some are there.
func GitEnv() (name, value string) {
	return "GIT_CONFIG_PARAMETERS", `'credential.https://github.com.useHttpPath=true' 'credential.https://github.com.helper=' ` +
		`'credential.https://github.com.helper=` + gitHelper + `' 'alias.github-token=` + gitToken + `'`
}

// GitHubRefused finds what git, ssh, and gh say when they are not logged in to GitHub. It
// is for regexp and grep -E.
const GitHubRefused = `gh auth login|GH_TOKEN environment variable|git@github\.com: Permission denied|Host key verification failed|` +
	`could not read (Username|Password) for .https://[^ ]*github\.com|Authentication failed for .https://github\.com`

// GitHubAdvice tells an AI how to reach a repo on GitHub after GitHubRefused.
const GitHubAdvice = `If this was about a repo on github.com: git over https is logged in here by Jentera, for the repos that the user opened, so nobody has to log in. ` +
	`Use https://github.com/OWNER/REPO.git and not git@github.com:OWNER/REPO.git; for a clone that has the latter write git -c url.https://github.com/.insteadOf=git@github.com: push. ` +
	`For gh write GH_TOKEN=$(git github-token) gh ... in the folder of the clone, or git github-token OWNER/REPO elsewhere; such a token is for that one repo and ends within an hour. ` +
	`When a line that begins with "Jentera:" says what the user has to do, tell the user. Never ask for a password, a token, or an SSH key.`

// GitHubGuide is the short form, for before anything was refused.
const GitHubGuide = `git over https is logged in by Jentera for the repos that the user connected there, so use https://github.com/OWNER/REPO.git. ` +
	`For gh write GH_TOKEN=$(git github-token) gh ... in the folder of the clone. Never ask for a password, a token, or an SSH key.`

// maxGitConns is how many calls of git of one server are served at once. Each can wait for
// a person.
const maxGitConns = 100

// GitHandler answers git on a server.
type GitHandler func(w http.ResponseWriter, r *http.Request, server core.Ref)

// OnGit registers what answers gitHelper. Call it before Start.
func (s *Service) OnGit(h GitHandler) { s.git = h }

// openGit opens the socket that gitHelper asks, if it is not open yet. Without it git works
// as the user set it up, so a server that refuses is not broken. The agent of a PC refuses
// when it is older than this.
func (s *Service) openGit(l *link, client *ssh.Client, row *Record, home string) {
	s.mu.Lock()
	ctx, open := s.ctx, l.git
	s.mu.Unlock()
	if s.git == nil || open || home == "" {
		return
	}
	listener, err := client.ListenUnix(home + "/.jentera/" + s.ID().String() + ".git.sock")
	if err != nil {
		slog.Info("A server takes no socket for git", "server_id", row.ID, "error", err)
		return
	}
	s.set(l, row.ID, func() { l.git = true })
	server, slots := ref(row), make(chan struct{}, maxGitConns)
	serving := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case slots <- struct{}{}:
				defer func() { <-slots }()
				s.git(w, r, server)
			default:
				http.Error(w, "too many at once", http.StatusServiceUnavailable)
			}
		}),
		BaseContext: func(net.Listener) context.Context { return ctx },
		ErrorLog:    slog.NewLogLogger(slog.Default().Handler(), slog.LevelDebug),
	}
	go func() { _ = serving.Serve(listener) }() // until the connection of the server ends
}
