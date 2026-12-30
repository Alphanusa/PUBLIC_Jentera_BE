// Package stdio lets AI apps on the user's computer use the Local workspace. The desktop
// app carries their requests in, so there is no login and no token: an app is who it says
// it is. The user allows each app once, and the page that asks says that nothing proves
// its name. Any program that runs as the user could take the name of an allowed app, just
// as it could read a token that such an app keeps.
package stdio

import (
	"context"
	"encoding/base64"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/connection"
)

const (
	// host stands where a server shows the site of an app.
	host = "komputer ini"
	// requestTTL is how long the user has to answer, and how long a refusal lasts.
	requestTTL = 15 * time.Minute
	// afterwards is where the page that asks goes next.
	afterwards = "/koneksi"
	maxName    = 100
)

var (
	errWaiting = core.NewError(http.StatusForbidden, "waiting_for_user", "The user has not allowed this app in Jentera yet. The Jentera app is asking them now: tell the user to answer there, then try again")
	errDenied  = core.NewError(http.StatusForbidden, "denied_by_user", "The user refused this app in Jentera. Do not try again unless they ask you to; Jentera asks them again after 15 minutes")
)

type request struct {
	id      uuid.UUID
	app     connection.App
	expires time.Time
	denied  bool
}

// Service knows the apps by their names.
type Service struct {
	// Tools answers the MCP requests, with this Service as its tokens.
	Tools http.Handler

	connections *connection.Service
	owner       uuid.UUID
	asked       func(path string)

	mu   sync.Mutex
	open map[string]*request // by the name of the app
}

// New makes the service. asked hears of the page that asks the user about a new app.
func New(connections *connection.Service, owner uuid.UUID, asked func(path string)) *Service {
	return &Service{connections: connections, owner: owner, asked: asked, open: map[string]*request{}}
}

// Serve answers an MCP request of the app with this name.
func (s *Service) Serve(app string, w http.ResponseWriter, r *http.Request) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+base64.RawURLEncoding.EncodeToString([]byte(cleanName(app))))
	s.Tools.ServeHTTP(w, r)
}

// cleanName keeps a name on one line and short enough for the page that asks.
func cleanName(name string) string {
	runes := []rune(strings.Join(strings.Fields(name), " "))
	if len(runes) == 0 {
		return "Aplikasi tanpa nama"
	}
	return string(runes[:min(len(runes), maxName)])
}

// Verify is for the tools: the token is the name of the app.
func (s *Service) Verify(ctx context.Context, token string) (uuid.UUID, time.Time, error) {
	name, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return uuid.Nil, time.Time{}, core.ErrNotFound
	}
	app := connection.App{Name: string(name), Host: host}
	allowed, err := s.connections.Existing(ctx, s.owner, app)
	if err != nil {
		return uuid.Nil, time.Time{}, err
	}
	if len(allowed) > 0 {
		return allowed[0].ID, time.Now().Add(time.Hour), nil
	}
	return uuid.Nil, time.Time{}, s.ask(app)
}

// ask asks the user about an app, unless they are being asked or refused it just now.
func (s *Service) ask(app connection.App) error {
	s.mu.Lock()
	r := s.open[app.Name]
	if r != nil && time.Now().Before(r.expires) {
		s.mu.Unlock()
		if r.denied {
			return errDenied
		}
		return errWaiting
	}
	for name, old := range s.open {
		if time.Now().After(old.expires) {
			delete(s.open, name)
		}
	}
	r = &request{id: core.NewID(), app: app, expires: time.Now().Add(requestTTL)}
	s.open[app.Name] = r
	s.mu.Unlock()
	s.asked(afterwards + "/izinkan?request=" + r.id.String())
	return errWaiting
}

// find returns an open request. The lock is held.
func (s *Service) find(id uuid.UUID) (*request, error) {
	for _, r := range s.open {
		if r.id == id && !r.denied && time.Now().Before(r.expires) {
			return r, nil
		}
	}
	return nil, core.ErrNotFound
}

// Request returns an open request.
func (s *Service) Request(_ context.Context, _, id uuid.UUID) (*connection.Request, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.find(id)
	if err != nil {
		return nil, err
	}
	return &connection.Request{ID: r.id, App: r.app, CallbackHost: "Jentera", CallbackLocal: true, Existing: []*connection.Connection{}, ExpiresAt: r.expires}, nil
}

// Approve makes the connection in the name of the user in ctx. There is never an existing
// one, because then nobody is asked.
func (s *Service) Approve(ctx context.Context, id uuid.UUID, _ *uuid.UUID, label string, access connection.Access) (string, error) {
	// Held to the end, so that two answers make one connection.
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.find(id)
	if err != nil {
		return "", err
	}
	if _, err := s.connections.Approve(ctx, "stdio:"+r.app.Name, r.app, nil, label, access); err != nil {
		return "", err
	}
	delete(s.open, r.app.Name)
	return afterwards, nil
}

// Deny refuses the app for as long as the user had to answer.
func (s *Service) Deny(_ context.Context, id uuid.UUID) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.find(id)
	if err != nil {
		return "", err
	}
	r.denied, r.expires = true, time.Now().Add(requestTTL)
	return afterwards, nil
}
