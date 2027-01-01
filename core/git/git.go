package git

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/audit"
	"github.com/alphanusa/public_jentera_be/core/connection"
	"github.com/alphanusa/public_jentera_be/core/emergency"
	"github.com/alphanusa/public_jentera_be/core/permission"
)

// Page of the web app is where GitHub sends the browser back to, after the app was made and
// after its repos were chosen. It hands what it got to Finish, so that only the person who
// began can end it.
const Page = "/koneksi/github"

// beginFor is how long a person may take to make the app. GitHub keeps its code as long.
const beginFor = time.Hour

// Deps are the parts of Jentera that this package uses.
type Deps struct {
	Repo        Repository
	Vault       *core.Vault
	Connections *connection.Service
	Owners      connection.Owners
	Emergency   *emergency.Service
	Audit       *audit.Service
	Events      *core.Events
	// Asker tells who works in a terminal or command of a server, or is core.ErrNotFound.
	Asker func(ctx context.Context, serverID uuid.UUID, session string) (*Asker, error)
	URL   string // of the web app; empty in the Local workspace
	// API and Web are where GitHub is. Only tests set them.
	API, Web string
}

// Service keeps the apps and hands out their tokens.
type Service struct {
	Deps
	hub gitHub

	mu      sync.Mutex
	pending map[string]pending // by state
	issued  []issued
}

// pending is an app that a person is making.
type pending struct {
	owner uuid.UUID
	until time.Time
}

// New makes the service.
func New(deps Deps) *Service {
	s := &Service{Deps: deps, hub: gitHub{gitHubAPI, gitHubWeb}, pending: map[string]pending{}}
	if deps.API != "" {
		s.hub = gitHub{deps.API, deps.Web}
	}
	return s
}

// Form is what the browser sends to GitHub with a POST, as the field "manifest". The page
// there shows a filled-in new app, and the person only confirms it.
type Form struct {
	URL      string   `json:"url"`
	Manifest Manifest `json:"manifest"`
}

// Manifest describes a new GitHub App.
type Manifest struct {
	Name          string            `json:"name"`
	URL           string            `json:"url"`
	Description   string            `json:"description"`
	RedirectURL   string            `json:"redirect_url"`
	SetupURL      string            `json:"setup_url,omitempty"`
	SetupOnUpdate bool              `json:"setup_on_update,omitempty"`
	Public        bool              `json:"public"`
	Permissions   map[string]string `json:"default_permissions"`
}

var (
	organizationName = regexp.MustCompile(`^[A-Za-z0-9-]{1,39}$`)
	errOrganization  = core.NewError(http.StatusBadRequest, "bad_organization", "Nama organisasi GitHub hanya berisi huruf, angka, dan tanda hubung, seperti di alamatnya: github.com/NAMA")
	errGone          = core.NewError(http.StatusNotFound, "git_expired", "Proses ini sudah lewat waktunya, atau dimulai orang lain. Mulai lagi dari halaman Koneksi")
	errUnreachable   = core.NewError(http.StatusBadGateway, "github_unreachable", "GitHub sedang tidak bisa dihubungi. Coba lagi sebentar lagi")
)

// Begin starts to connect GitHub for the user in ctx: their own account there, or an
// organization. back is where the browser can reach the Local workspace, which has no
// address of its own; a server uses its own address.
func (s *Service) Begin(ctx context.Context, organization, back string) (*Form, error) {
	if organization = strings.TrimSpace(organization); organization != "" && !organizationName.MatchString(organization) {
		return nil, errOrganization
	}
	home := s.URL
	if home == "" {
		u, err := url.Parse(back)
		if err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" || u.Path != "" || u.RawQuery != "" || u.User != nil {
			return nil, core.NewError(http.StatusBadRequest, "bad_address", "Alamat workspace Lokal tidak dikenal")
		}
		home = back
	}
	// Names are unique in all of GitHub and have at most 34 characters.
	number := make([]byte, 3)
	rand.Read(number) //nolint:errcheck // never fails since Go 1.24
	name := "Jentera"
	if organization != "" {
		name += " " + organization[:min(len(organization), 18)]
	}
	m := Manifest{Name: name + " " + hex.EncodeToString(number), URL: home, Description: "Git untuk terminal dan agent di Jentera", RedirectURL: home + Page, Permissions: permissions}
	if s.URL != "" { // the address of the Local workspace changes at every start
		m.SetupURL, m.SetupOnUpdate = home+Page, true
	}
	to := s.hub.web + "/settings/apps/new"
	if organization != "" {
		to = s.hub.web + "/organizations/" + organization + "/settings/apps/new"
	}
	state, now := core.RandomToken(), time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	for key, p := range s.pending {
		if now.After(p.until) {
			delete(s.pending, key)
		}
	}
	s.pending[state] = pending{core.Actor(ctx).ID, now.Add(beginFor)}
	return &Form{URL: to + "?state=" + state, Manifest: m}, nil
}

// Finish stores the app that the user in ctx made, with what the browser brought back.
func (s *Service) Finish(ctx context.Context, state, code string) (*App, error) {
	user := core.Actor(ctx)
	s.mu.Lock()
	p, ok := s.pending[state]
	s.mu.Unlock()
	if !ok || p.owner != user.ID || time.Now().After(p.until) {
		return nil, errGone
	}
	app, err := s.hub.convert(ctx, code)
	if refused(err) == 0 && err != nil {
		slog.Warn("Reading a new GitHub App failed", "error", err)
		return nil, errUnreachable // the code still works
	}
	s.mu.Lock()
	delete(s.pending, state)
	s.mu.Unlock()
	if err != nil {
		slog.Warn("GitHub did not hand over a new app", "error", err)
		return nil, errGone
	}
	now := time.Now()
	a := &Record{ID: core.NewID(), Provider: GitHub, OwnerID: user.ID, OwnerName: user.Name, Name: app.Name, AppID: app.ID, Slug: app.Slug, Account: app.Owner.Login,
		Organization: app.Owner.Type == "Organization", Installations: []Installation{}, CheckedAt: &now, CreatedAt: now}
	a.Secret = s.Vault.Seal(a.label(), []byte(app.PEM))
	// Not with ctx: GitHub gives the key only once.
	if err := s.Repo.Create(context.WithoutCancel(ctx), a); err != nil {
		return nil, err
	}
	s.record(ctx, "git.connect", a)
	return s.view(a), nil
}

func (a *Record) label() string { return "git app " + a.ID.String() }

func (s *Service) proof(a *Record) (string, error) {
	key, err := s.Vault.Open(a.label(), a.Secret)
	if err != nil {
		return "", err
	}
	return proof(a.AppID, key)
}

// record notes what a person did with an app, and tells their browsers that it changed.
func (s *Service) record(ctx context.Context, action string, a *Record) {
	s.Audit.Record(ctx, audit.Entry{Action: action, Details: map[string]any{"app": a.Name, "account": a.Account}})
	s.changed(a)
}

func (s *Service) changed(a *Record) {
	s.Events.Publish(core.Event{Type: "git.updated", Permission: permission.MCPManage, Data: map[string]any{"id": a.ID}})
}

func (s *Service) find(ctx context.Context, viewer connection.Viewer, id uuid.UUID) (*Record, error) {
	a, err := s.Repo.Find(ctx, id)
	if err == nil && !viewer.Admin && a.OwnerID != viewer.ID {
		err = core.ErrNotFound
	}
	return a, err
}

// List returns the apps that the viewer may see.
func (s *Service) List(ctx context.Context, viewer connection.Viewer) ([]*App, error) {
	owner := &viewer.ID
	if viewer.Admin {
		owner = nil
	}
	rows, err := s.Repo.List(ctx, owner)
	list := make([]*App, len(rows))
	for i := range rows {
		list[i] = s.view(&rows[i])
	}
	return list, err
}

// Check asks GitHub again which repos an app may use.
func (s *Service) Check(ctx context.Context, viewer connection.Viewer, id uuid.UUID) (*App, error) {
	a, err := s.find(ctx, viewer, id)
	if err != nil {
		return nil, err
	}
	if err := s.look(ctx, a); err != nil {
		return nil, err
	}
	return s.view(a), nil
}

// look reads where the app may work and stores it.
func (s *Service) look(ctx context.Context, a *Record) error {
	key, err := s.proof(a)
	if err != nil {
		return err
	}
	found, err := s.hub.installations(ctx, key)
	before, _ := json.Marshal([]any{a.Installations, a.Problem})
	now := time.Now()
	a.CheckedAt = &now
	switch status := refused(err); {
	case err == nil:
		a.Installations, a.Problem = found, nil
	case status == http.StatusUnauthorized || status == http.StatusNotFound:
		gone := "GitHub tidak mengenal app ini lagi, mungkin karena sudah dihapus di sana. Putuskan di sini, lalu hubungkan lagi"
		a.Installations, a.Problem = []Installation{}, &gone
	default:
		slog.Warn("Asking GitHub for the repos of an app failed", "app_id", a.ID, "error", err)
		return errUnreachable
	}
	if err := s.Repo.Update(ctx, a, "installations", "problem", "checked_at"); err != nil {
		return err
	}
	// The web app asks every few seconds while the user picks repos.
	if after, _ := json.Marshal([]any{a.Installations, a.Problem}); !bytes.Equal(before, after) {
		s.changed(a)
	}
	return nil
}

// Delete forgets an app and ends its access at GitHub. The app itself stays there until the
// person deletes it: GitHub lets nobody else do that.
func (s *Service) Delete(ctx context.Context, viewer connection.Viewer, id uuid.UUID) error {
	a, err := s.find(ctx, viewer, id)
	if err != nil {
		return err
	}
	if err := s.Repo.Delete(ctx, id); err != nil {
		return err
	}
	s.revoke(ctx, func(t issued) bool { return t.app == id })
	if key, err := s.proof(a); err == nil {
		for _, i := range a.Installations {
			if err := s.hub.uninstall(ctx, key, i.ID); err != nil && refused(err) != http.StatusNotFound {
				slog.Warn("Uninstalling a GitHub App failed", "account", i.Account, "error", err)
			}
		}
	}
	s.record(ctx, "git.disconnect", a)
	return nil
}

// HasOwner reports whether the user connected something, so that their permissions must
// stay known after their last login.
func (s *Service) HasOwner(ctx context.Context, userID uuid.UUID) (bool, error) {
	rows, err := s.Repo.List(ctx, &userID)
	return len(rows) > 0, err
}

// ConnectionEnded ends the tokens of a connection.
func (s *Service) ConnectionEnded(ctx context.Context, id uuid.UUID) {
	s.revoke(ctx, func(t issued) bool { return t.holder == id })
}

// Halt ends every token at the emergency stop.
func (s *Service) Halt(ctx context.Context) error {
	s.revoke(ctx, func(issued) bool { return true })
	return nil
}

// Halted names no sessions: the terminals do.
func (s *Service) Halted(context.Context) []emergency.Item { return nil }

// revoke forgets tokens and ends them at GitHub.
func (s *Service) revoke(ctx context.Context, which func(issued) bool) {
	s.mu.Lock()
	var ending, staying []issued
	for _, t := range s.issued {
		if which(t) {
			ending = append(ending, t)
		} else {
			staying = append(staying, t)
		}
	}
	s.issued = staying
	s.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), askFor)
	defer cancel()
	var wg sync.WaitGroup
	for _, t := range ending {
		wg.Go(func() {
			if err := s.hub.revoke(ctx, t.token.Token); err != nil && refused(err) != http.StatusUnauthorized && !errors.Is(err, context.Canceled) {
				slog.Warn("Ending a token at GitHub failed; it ends by itself", "repo", t.repo, "expires_at", t.token.ExpiresAt, "error", err)
			}
		})
	}
	wg.Wait()
}
