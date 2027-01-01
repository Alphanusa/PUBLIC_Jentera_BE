package git

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/audit"
	"github.com/alphanusa/public_jentera_be/core/connection"
	"github.com/alphanusa/public_jentera_be/core/permission"
)

const (
	// waitFor is how long git waits for a person to open a repo. The question stays after
	// that, because the answer is for the connection and not for this one call.
	waitFor   = 10 * time.Minute
	waitEvery = time.Second
	// leastLeft is the time that a token must have left to be handed out again. A large
	// clone needs it only at its start.
	leastLeft = 10 * time.Minute
	// lookEvery is how often a repo that is not open may make Jentera ask GitHub again.
	lookEvery = 15 * time.Second
	maxAsk    = 64 << 10
)

// Asker is who works in a terminal or command.
type Asker struct {
	// OwnerID is who opened the terminal. With a connection in Via its owner counts.
	OwnerID uuid.UUID
	Via     core.Via
	Session core.Ref // zero for a command
	AI      bool     // also an agent that a person started
}

// issued is a token that Jentera handed out. holder is the connection that got it, or
// uuid.Nil for a person.
type issued struct {
	app, holder uuid.UUID
	repo        string
	token       token
}

// unanswered is why git gets no token. Nobody has to look at an error: git says it.
type unanswered struct {
	why  string
	stop bool // nothing else may be tried
}

func (e *unanswered) Error() string { return e.why }

var (
	errStopped = &unanswered{"semua AI sedang dihentikan lewat stop darurat", true}
	errRevoked = &unanswered{"koneksi AI yang membuka sesi ini sudah diputus", true}
)

// Serve answers the credential helper of git on a server. core/server/git.go describes the
// answers.
func (s *Service) Serve(w http.ResponseWriter, r *http.Request, server core.Ref) {
	session, what, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxAsk))
	if r.Method != http.MethodPost || err != nil {
		http.Error(w, "not a question of git", http.StatusBadRequest)
		return
	}
	asked := map[string]string{}
	for line := range strings.Lines(string(raw)) {
		if key, value, ok := strings.Cut(strings.TrimRight(line, "\r\n"), "="); ok {
			asked[key] = value
		}
	}
	switch what {
	case "erase":
		s.forget(asked["password"])
	case "get":
		say := func(text string) {
			_, _ = fmt.Fprintf(w, "# %s\n", text)
			_ = http.NewResponseController(w).Flush()
		}
		t, err := s.answer(r.Context(), server, session, asked, say)
		if r.Context().Err() != nil {
			return
		}
		known, refusal := (*unanswered)(nil), (*core.APIError)(nil)
		switch {
		case err == nil:
			_, _ = fmt.Fprintf(w, "protocol=https\nhost=github.com\nusername=x-access-token\npassword=%s\npassword_expiry_utc=%d\n", t.Token, t.ExpiresAt.Unix())
		case errors.As(err, &known) && known.stop:
			say(known.why)
			_, _ = fmt.Fprintln(w, "quit=1")
		case errors.As(err, &known):
			_, _ = fmt.Fprintln(w, known.why)
		case errors.As(err, &refusal):
			_, _ = fmt.Fprintln(w, refusal.Message)
		default:
			slog.Error("Answering git failed", "server_id", server.ID, "session_id", session, "error", err)
			_, _ = fmt.Fprintln(w, "Terjadi kesalahan di Jentera saat mengambil akses GitHub")
		}
	default:
		http.NotFound(w, r)
	}
}

// repoOf reads OWNER/NAME from the path that git asks for, which can go on after it.
func repoOf(asked map[string]string) string {
	if asked["protocol"] != "https" || !strings.EqualFold(asked["host"], "github.com") {
		return ""
	}
	owner, rest, _ := strings.Cut(strings.Trim(asked["path"], "/"), "/")
	name, _, _ := strings.Cut(rest, "/")
	if name = strings.TrimSuffix(name, ".git"); owner == "" || name == "" {
		return ""
	}
	return owner + "/" + name
}

func (s *Service) answer(ctx context.Context, server core.Ref, session string, asked map[string]string, say func(string)) (*token, error) {
	repo := repoOf(asked)
	if repo == "" {
		return nil, &unanswered{}
	}
	asker, err := s.Asker(ctx, server.ID, session)
	if errors.Is(err, core.ErrNotFound) {
		return nil, &unanswered{}
	}
	if err != nil {
		return nil, err
	}
	if asker.AI {
		if err := s.Emergency.Check(); err != nil {
			return nil, errStopped
		}
	}
	owner, grant := asker.OwnerID, (*connection.Grant)(nil)
	if asker.Via.Connection.ID != uuid.Nil {
		if grant, err = s.Connections.Look(ctx, asker.Via.Connection.ID); err == nil {
			err = grant.Active()
		}
		if errors.Is(err, core.ErrNotFound) {
			return nil, errRevoked
		}
		if err != nil {
			return nil, err
		}
		owner = grant.Connection.OwnerID
	} else if may, err := s.Owners.Permissions(ctx, owner); err != nil {
		return nil, err
	} else if !may.Has(permission.MCPManage) {
		return nil, &unanswered{}
	}
	a, installation, name, err := s.opens(ctx, owner, repo)
	if err != nil {
		return nil, err
	}
	ctx = core.WithVia(core.WithActor(ctx, core.Ref{ID: a.OwnerID, Name: a.OwnerName}), asker.Via)
	holder := uuid.Nil
	if grant != nil {
		holder = grant.Connection.ID
		if !grant.Repo(name) {
			if err := s.ask(ctx, grant, asker, server, name, say); err != nil {
				return nil, err
			}
		}
	}
	t, err := s.token(ctx, a, installation, name, holder, audit.Entry{Action: "git.token", Server: server, Session: asker.Session})
	if err == nil && asker.AI && s.Emergency.Check() != nil { // the stop came meanwhile
		s.revoke(ctx, func(other issued) bool { return other.token.Token == t.Token })
		return nil, errStopped
	}
	return t, err
}

// opens finds the app of a person that opens a repo, and how GitHub writes the repo.
func (s *Service) opens(ctx context.Context, owner uuid.UUID, repo string) (*Record, *Installation, string, error) {
	apps, err := s.Repo.List(ctx, &owner)
	if err != nil {
		return nil, nil, "", err
	}
	look := func() (*Record, *Installation, string) {
		for i := range apps {
			if found := apps[i].installation(repo); found != nil {
				for _, r := range found.Repos {
					if strings.EqualFold(r.Name, repo) {
						return &apps[i], found, r.Name
					}
				}
			}
		}
		return nil, nil, ""
	}
	if a, i, name := look(); a != nil {
		return a, i, name, nil
	}
	if len(apps) == 0 {
		return nil, nil, "", &unanswered{why: "GitHub belum dihubungkan. User bisa menghubungkannya sekali untuk semua server" + s.at("/koneksi")}
	}
	// The repo may be new, or opened a moment ago.
	for i := range apps {
		if checked := apps[i].CheckedAt; checked == nil || time.Since(*checked) > lookEvery {
			if err := s.look(ctx, &apps[i]); err != nil {
				slog.Warn("Looking for a repo at GitHub failed", "app_id", apps[i].ID, "error", err)
			}
		}
	}
	if a, i, name := look(); a != nil {
		return a, i, name, nil
	}
	account, _, _ := strings.Cut(repo, "/")
	for i := range apps {
		if strings.EqualFold(apps[i].Account, account) && apps[i].Problem == nil {
			return nil, nil, "", &unanswered{why: "Repo " + repo + " belum dibuka untuk Jentera. User bisa memilihnya di " + s.view(&apps[i]).InstallURL}
		}
	}
	return nil, nil, "", &unanswered{why: "GitHub " + account + " belum dihubungkan. User bisa menghubungkannya" + s.at("/koneksi")}
}

func (s *Service) at(page string) string {
	if s.URL == "" {
		return " di halaman Koneksi di Jentera"
	}
	return " di " + s.URL + page
}

// ask waits until the owner of a connection opened a repo to it.
func (s *Service) ask(ctx context.Context, grant *connection.Grant, asker *Asker, server core.Ref, repo string, say func(string)) error {
	reason := "git di server " + server.Name
	if asker.Session.ID != uuid.Nil {
		reason = "git di sesi " + asker.Session.Name + ", server " + server.Name
	}
	request, err := s.Connections.RequestAccess(ctx, grant, asker.Via.Chat, connection.Ask{Kind: connection.KindRepo, Repo: &repo, Reason: reason})
	if err != nil {
		return err
	}
	say("menunggu izin user untuk repo " + repo + s.at("/izin"))
	ctx, cancel := context.WithTimeout(ctx, waitFor)
	defer cancel()
	tick := time.NewTicker(waitEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return &unanswered{"user belum menjawab permintaan izin untuk repo " + repo + ". Permintaannya masih ada; coba lagi setelah dijawab", true}
		case <-tick.C:
		}
		// The repo may be open in another way, such as the same question of another chat.
		now, err := s.Connections.Look(ctx, grant.Connection.ID)
		if err != nil {
			return errRevoked
		}
		if now.Repo(repo) {
			return s.Connections.Withdraw(ctx, request.ID)
		}
		status, err := s.Connections.AccessStatus(ctx, now, request.ID)
		if err != nil {
			return err
		}
		if status.Status != connection.StatusPending && status.Status != connection.StatusApproved {
			return &unanswered{"user tidak mengizinkan repo " + repo, true}
		}
		if s.Emergency.Check() != nil {
			return errStopped
		}
	}
}

// token returns a token for one repo: the one of before, or a new one.
func (s *Service) token(ctx context.Context, a *Record, i *Installation, repo string, holder uuid.UUID, entry audit.Entry) (*token, error) {
	s.mu.Lock()
	for _, t := range s.issued {
		if t.app == a.ID && t.holder == holder && t.repo == repo && time.Until(t.token.ExpiresAt) > leastLeft {
			s.mu.Unlock()
			return &t.token, nil
		}
	}
	s.mu.Unlock()
	key, err := s.proof(a)
	if err != nil {
		return nil, err
	}
	_, name, _ := strings.Cut(repo, "/")
	t, err := s.hub.token(ctx, key, i.ID, map[string]any{"repositories": []string{name}})
	if status := refused(err); status != 0 {
		slog.Warn("GitHub gave no token for a repo", "app_id", a.ID, "repo", repo, "error", err)
		if err := s.look(ctx, a); err != nil {
			return nil, err
		}
		return nil, &unanswered{why: "GitHub tidak memberi akses ke repo " + repo + ". User bisa memeriksanya" + s.at("/koneksi")}
	}
	if err != nil {
		slog.Warn("Asking GitHub for a token failed", "app_id", a.ID, "error", err)
		return nil, errUnreachable
	}
	now := time.Now()
	s.mu.Lock()
	kept := s.issued[:0]
	for _, old := range s.issued {
		if old.token.ExpiresAt.After(now) {
			kept = append(kept, old)
		}
	}
	s.issued = append(kept, issued{a.ID, holder, repo, *t})
	s.mu.Unlock()
	entry.Details = map[string]any{"repo": repo, "app": a.Name}
	s.Audit.Record(ctx, entry)
	return t, nil
}

// forget drops a token that did not work, so that git gets another one next time.
func (s *Service) forget(password string) {
	if password == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	kept := s.issued[:0]
	for _, t := range s.issued {
		if t.token.Token != password {
			kept = append(kept, t)
		}
	}
	s.issued = kept
}
