package ai

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/server"
)

// What a login can be.
const (
	LoginStarting  = "starting"
	LoginWaiting   = "waiting_browser"
	LoginChecking  = "checking"
	LoginSucceeded = "succeeded"
	LoginFailed    = "failed"
	LoginExpired   = "expired"
	LoginCancelled = "cancelled"
)

const (
	loginTime = 15 * time.Minute // as long as a code of Codex is good for
	keepLogin = 10 * time.Minute // after it ended
)

// Login is the official program of a server logging in. Its link and code are secrets of
// the user who started it, so they are only in memory and only for that user.
type Login struct {
	ID        uuid.UUID `json:"id"`
	Account   core.Ref  `json:"account"`
	Server    core.Ref  `json:"server"`
	Provider  string    `json:"provider"`
	Status    string    `json:"status"`
	URL       *string   `json:"url"`
	UserCode  *string   `json:"user_code"`
	NeedsCode bool      `json:"needs_code"`
	Error     *string   `json:"error"`
	ExpiresAt time.Time `json:"expires_at"`

	userID uuid.UUID
	cancel context.CancelFunc
	input  chan string // what the user pasted
}

func (l *Login) over() bool {
	return l.Status != LoginStarting && l.Status != LoginWaiting && l.Status != LoginChecking
}

var (
	errLoginOver = conflict("login_finished", "Login ini sudah berakhir. Minta link baru")
	// Where the links of the official programs lead. A server that was broken into could
	// print another one.
	loginHosts = regexp.MustCompile(`(^|\.)(openai\.com|chatgpt\.com|claude\.ai|claude\.com|anthropic\.com)$`)
	links      = regexp.MustCompile(`https://\S+`)
)

func official(link string) bool {
	u, err := url.Parse(link)
	return err == nil && u.Scheme == "https" && u.User == nil && loginHosts.MatchString(u.Hostname())
}

// StartLogin runs the login of the official program on a server, or returns the one that
// the user has going there.
func (s *Service) StartLogin(ctx context.Context, v Viewer, id, serverID uuid.UUID, restart bool) (*Login, error) {
	account, install, err := s.may(ctx, v, id, serverID)
	if err != nil {
		return nil, err
	}
	if account.Kind == KindAPIKey {
		return nil, conflict("account_not_allowed", "Akun ini memakai API key, bukan login lewat browser")
	}
	s.mu.Lock()
	for _, l := range s.logins {
		if l.Account.ID != id || l.Server.ID != serverID || l.over() {
			continue
		}
		if l.userID == v.ID && !restart {
			defer s.mu.Unlock()
			return new(*l), nil
		}
		l.Status = LoginCancelled
		l.cancel()
	}
	s.mu.Unlock()
	conn, err := s.servers.Dial(ctx, serverID)
	if err != nil {
		return nil, err
	}
	found, err := lookAt(ctx, conn, conn.Platform)
	if err != nil {
		_ = conn.Close()
		return nil, failed("Starting a login failed", serverID, err)
	}
	p, ok := found.programs[account.Provider]
	if !ok {
		_ = conn.Close()
		return nil, errMissing
	}
	p = p.of(found.home, account)
	if err := p.prepare(ctx, conn); err != nil {
		_ = conn.Close()
		return nil, failed("Starting a login failed", serverID, err)
	}
	running, cancel := context.WithTimeout(core.WithActor(s.ctx, core.Actor(ctx)), loginTime)
	l := &Login{ID: core.NewID(), Account: core.Ref{ID: id, Name: account.Label}, Server: core.Ref{ID: serverID, Name: install.ServerName}, Provider: account.Provider,
		Status: LoginStarting, ExpiresAt: time.Now().Add(loginTime), userID: v.ID, cancel: cancel, input: make(chan string, 1)}
	s.mu.Lock()
	s.logins[l.ID] = l
	view := *l
	s.mu.Unlock()
	s.record(ctx, "ai_account.login_start", account, map[string]any{"server_id": serverID, "server": install.ServerName})
	core.Background.Go("A login failed", func() {
		defer cancel()
		defer func() { _ = conn.Close() }()
		s.follow(running, conn, p, account, install, l)
		time.AfterFunc(keepLogin, func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			delete(s.logins, l.ID)
		})
	})
	return &view, nil
}

// set changes a login that is not over, and reports whether it did.
func (s *Service) set(l *Login, change func()) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if l.over() {
		return false
	}
	change()
	return true
}

func (s *Service) follow(ctx context.Context, conn *server.Conn, p program, account *AccountRecord, install *InstallRecord, l *Login) {
	login := p.claudeLogin
	if p.provider == Codex {
		// The user types a code on the page of ChatGPT: it cannot lead back to a server.
		login = p.codexLogin("chatgptDeviceCode")
	}
	problem, err := login(ctx, conn, account.Email, l.input, func(link string, code *string) {
		s.set(l, func() { l.Status, l.URL, l.UserCode, l.NeedsCode = LoginWaiting, &link, code, l.Provider == Claude })
	})
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		s.set(l, func() { l.Status, l.Error = LoginExpired, text("Waktunya habis. Minta link baru") })
		return
	}
	if ctx.Err() != nil {
		s.set(l, func() { l.Status = LoginCancelled })
		return
	}
	if err != nil || problem != "" {
		slog.Warn("A login of an AI program failed", "server_id", l.Server.ID, "provider", l.Provider, "error", err)
		if problem == "" {
			problem = "Program di server berhenti sebelum login selesai"
		}
		s.set(l, func() { l.Status, l.Error = LoginFailed, &problem })
		return
	}
	s.set(l, func() { l.Status = LoginChecking })
	if err := p.removeSecrets(ctx, conn); err != nil { // one way of logging in per server
		slog.Warn("Removing an old key failed", "server_id", l.Server.ID, "error", err)
	}
	found, err := lookAt(ctx, conn, conn.Platform)
	if err == nil {
		actor, now := core.Actor(ctx), time.Now()
		install.InstalledAt, install.InstalledByID, install.InstalledByName, install.KeyLast4 = &now, &actor.ID, &actor.Name, nil
		err = errors.Join(s.checkInstall(ctx, conn, found, account, install), s.repo.SaveInstall(ctx, install, "installed_at", "installed_by_id", "installed_by_name"))
	}
	switch {
	case err != nil:
		slog.Error("Checking a login failed", "server_id", l.Server.ID, "error", err)
		s.set(l, func() { l.Status, l.Error = LoginFailed, text("Login tidak bisa dicek. Coba Cek status") })
	case install.Status == OtherAccount:
		// It is a login, but of somebody else; the account page says what to do.
		s.set(l, func() {
			l.Status, l.Error = LoginFailed, text("Kamu login sebagai "+*install.Email+", padahal akun ini untuk "+account.Email+". Login ulang, atau pilih Pakai akun ini")
		})
	case install.Status != LoggedIn:
		s.set(l, func() { l.Status, l.Error = LoginFailed, text("Program di server masih menyebut belum login") })
	default:
		s.set(l, func() { l.Status = LoginSucceeded })
		s.record(ctx, "ai_account.login", account, map[string]any{"server_id": l.Server.ID, "server": l.Server.Name})
	}
	s.Changed(s.ctx, account.ID)
}

// loginFunc runs the login of a program: it shows the link, and for some a code to type
// there, passes on what the user pastes, and returns why the login failed, if the program
// said so.
type loginFunc func(ctx context.Context, conn Runner, email string, input <-chan string, show func(link string, code *string)) (problem string, err error)

const strangeLink = "Program di sana memberi link yang bukan milik penyedianya"

// codexLogin is the login of Codex of a kind that its app server knows.
func (p program) codexLogin(kind string) loginFunc {
	return func(ctx context.Context, conn Runner, _ string, _ <-chan string, show func(link string, code *string)) (problem string, err error) {
		completed := false
		err = talk(ctx, conn, p.run("app-server"), nil, func(line []byte) (string, bool) {
			if len(line) == 0 {
				return hello() + rpcLine(1, request{"account/login/start", map[string]string{"type": kind}}), false
			}
			var m rpcMessage
			if json.Unmarshal(line, &m) != nil {
				return "", false
			}
			switch {
			case m.ID != nil && *m.ID == 1:
				var answer struct{ VerificationURL, UserCode, AuthURL string }
				if m.Error != nil {
					problem = "Codex: " + m.Error.Message
				} else if json.Unmarshal(m.Result, &answer) == nil {
					if link := answer.VerificationURL + answer.AuthURL; !official(link) { // it gives one of them
						problem = strangeLink
					} else {
						show(link, text(answer.UserCode))
					}
				}
				return "", problem != ""
			case m.Method == "account/login/completed":
				var answer struct {
					Success bool
					Error   *string
				}
				completed = json.Unmarshal(m.Params, &answer) == nil && answer.Success
				if !completed {
					problem = "Login ditolak"
					if answer.Error != nil {
						problem = "Codex: " + *answer.Error
					}
				}
				return "", true
			}
			return "", false
		})
		if err == nil && !completed && problem == "" {
			err = errors.New("codex ended before the login was complete")
		}
		return problem, err
	}
}

// claudeLogin gives Claude Code the code that the user got from its page.
func (p program) claudeLogin(ctx context.Context, conn Runner, email string, input <-chan string, show func(link string, code *string)) (problem string, err error) {
	args := []string{"auth", "login"}
	if email != "" {
		args = append(args, "--email", email)
	}
	last, shown := "", false
	err = talk(ctx, conn, p.run(args...), input, func(line []byte) (string, bool) {
		words := strings.TrimSpace(string(line))
		if words != "" {
			last = words
		}
		if link := links.FindString(words); link != "" && !shown {
			if shown = official(link); shown {
				show(link, nil)
			} else {
				problem = strangeLink
			}
		}
		return "", problem != ""
	})
	if err != nil && problem == "" {
		// "Paste code here if prompted > Couldn't log in: That code wasn't accepted. ...", or
		// without the question where the error output is apart.
		if _, why, ok := strings.Cut(last+"\n"+err.Error(), "Couldn't log in: "); ok {
			why, _, _ = strings.Cut(why, "\n")
			problem = "Claude Code: " + why
		}
	}
	return problem, err
}

// mine returns a login that the user started. It is called with the lock.
func (s *Service) mine(v Viewer, id uuid.UUID) (*Login, error) {
	l := s.logins[id]
	if l == nil || l.userID != v.ID {
		return nil, core.ErrNotFound
	}
	return l, nil
}

// LoginOf returns a login to the user who started it.
func (s *Service) LoginOf(v Viewer, id uuid.UUID) (*Login, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	l, err := s.mine(v, id)
	if err != nil {
		return nil, err
	}
	return new(*l), nil
}

// SendCode gives the program what the user copied from the page. It is not kept.
func (s *Service) SendCode(v Viewer, id uuid.UUID, code string) (*Login, error) {
	code = strings.TrimSpace(code)
	if code == "" || strings.ContainsFunc(code, func(r rune) bool { return r < ' ' || r == 127 }) {
		return nil, core.NewError(http.StatusBadRequest, "validation_error", "Kode itu tidak lengkap")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	l, err := s.mine(v, id)
	if err != nil {
		return nil, err
	}
	if l.over() || !l.NeedsCode {
		return nil, errLoginOver
	}
	l.Status, l.NeedsCode = LoginChecking, false
	l.input <- code + "\n" // room for one, and only one is sent
	return new(*l), nil
}

// CancelLogin ends a login.
func (s *Service) CancelLogin(v Viewer, id uuid.UUID) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	l, err := s.mine(v, id)
	if err != nil {
		return err
	}
	if !l.over() {
		l.Status = LoginCancelled
	}
	l.cancel()
	return nil
}
