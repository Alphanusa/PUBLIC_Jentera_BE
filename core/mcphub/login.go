package mcphub

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"time"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
	"golang.org/x/oauth2"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/connection"
)

const (
	// loginFor is how long a person may take for a login.
	loginFor = 10 * time.Minute
	// loginPage of the web app is where the login of a server sends the browser back to. It
	// hands what it got to FinishLogin, so that only the person who began can end it.
	loginPage = "/koneksi/mcp/masuk"
)

// login is an OAuth login at a server.
type login struct {
	ClientID     string           `json:"client_id"`
	ClientSecret string           `json:"client_secret,omitempty"`
	Given        bool             `json:"given,omitempty"` // the client is one that the person made there
	TokenURL     string           `json:"token_url,omitempty"`
	AuthStyle    oauth2.AuthStyle `json:"auth_style,omitempty"`
	Token        *oauth2.Token    `json:"token,omitempty"`
}

// pending is a login that a person began.
type pending struct {
	owner  uuid.UUID
	mcp    uuid.UUID
	answer chan *auth.AuthorizationResult
	done   chan struct{} // closed when it is over
	err    error
}

var (
	errNoLogin    = core.Conflict("login_unsupported", "Login lewat browser belum bisa dipakai di workspace Lokal. Pakai kunci, kalau MCP itu punya")
	errLoginGone  = core.NewError(http.StatusNotFound, "login_expired", "Login ini sudah lewat waktunya, atau dimulai orang lain. Mulai lagi dari halaman Koneksi MCP")
	errLoginEnded = core.Conflict("login_failed", "Login tidak selesai. Coba lagi")
)

// StartLogin returns the address where the person logs in, or "" when the server lets
// Jentera in without.
func (s *Service) StartLogin(ctx context.Context, viewer connection.Viewer, id uuid.UUID) (string, error) {
	m, err := s.find(ctx, viewer, id)
	if err != nil {
		return "", err
	}
	if m.OwnerID != viewer.ID {
		return "", errOwner
	}
	if s.URL == "" {
		return "", errNoLogin
	}
	keys, err := s.open(m)
	if err != nil {
		return "", err
	}
	address := make(chan string, 1)
	p := &pending{owner: viewer.ID, mcp: id, answer: make(chan *auth.AuthorizationResult), done: make(chan struct{})}
	var got *login
	config := &auth.AuthorizationCodeHandlerConfig{RedirectURL: s.URL + loginPage, RequestRefreshToken: true, AcceptUnadvertisedIss: true,
		Client: &http.Client{Transport: s.transport, Timeout: dialFor, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		AuthorizationCodeFetcher: func(ctx context.Context, args *auth.AuthorizationArgs) (*auth.AuthorizationResult, error) {
			u, err := url.Parse(args.URL)
			if err != nil || u.Scheme != "https" && !s.Local {
				return nil, errors.New("the address of the login is not one to open")
			}
			state := u.Query().Get("state")
			s.mu.Lock()
			s.logins[state] = p
			s.mu.Unlock()
			defer func() {
				s.mu.Lock()
				delete(s.logins, state)
				s.mu.Unlock()
			}()
			address <- args.URL
			select {
			case answer := <-p.answer:
				return answer, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		},
		NewTokenSource: func(_ context.Context, c *oauth2.Config, token *oauth2.Token) (oauth2.TokenSource, error) {
			got = &login{ClientID: c.ClientID, ClientSecret: c.ClientSecret, TokenURL: c.Endpoint.TokenURL, AuthStyle: c.Endpoint.AuthStyle, Token: token}
			return oauth2.StaticTokenSource(token), nil
		}}
	if keys.Login != nil && keys.Login.Given {
		config.PreregisteredClient = &oauthex.ClientCredentials{ClientID: keys.Login.ClientID}
		if keys.Login.ClientSecret != "" {
			config.PreregisteredClient.ClientSecretAuth = &oauthex.ClientSecretAuth{ClientSecret: keys.Login.ClientSecret}
		}
	} else {
		config.DynamicClientRegistrationConfig = &auth.DynamicClientRegistrationConfig{Metadata: &oauthex.ClientRegistrationMetadata{ClientName: "Jentera",
			RedirectURIs: []string{s.URL + loginPage}, GrantTypes: []string{"authorization_code", "refresh_token"}, ResponseTypes: []string{"code"}, TokenEndpointAuthMethod: "none"}}
	}
	handler, err := auth.NewAuthorizationCodeHandler(config)
	if err != nil {
		return "", err
	}
	// It goes on after this request, until the person is back.
	going, cancel := context.WithTimeout(context.WithoutCancel(ctx), loginFor)
	core.Background.Go("Logging in to an MCP server failed", func() {
		defer cancel()
		defer close(p.done)
		p.err = s.loggedIn(going, m, handler, &got)
	})
	select {
	case to := <-address:
		return to, nil
	case <-p.done:
		return "", p.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// loggedIn waits for the login and stores what came of it.
func (s *Service) loggedIn(ctx context.Context, m *Record, handler auth.OAuthHandler, got **login) error {
	s.look(ctx, m, handler)
	if *got == nil && m.Status != StatusReady {
		if m.Problem == nil {
			return errLoginEnded
		}
		slog.Warn("A login to an MCP server failed", "mcp_id", m.ID, "problem", *m.Problem)
		return core.Conflict("login_failed", "Login tidak berhasil. "+*m.Problem)
	}
	if login := *got; login != nil {
		keys, err := s.open(m)
		if err != nil {
			return err
		}
		login.Given = keys.Login != nil && keys.Login.Given
		*keys = secret{Query: keys.Query, Login: login}
		if err := s.seal(m, keys); err != nil {
			return err
		}
		m.Auth = AuthLogin
	}
	if err := s.Repo.Update(ctx, m, append([]string{"secret"}, looked...)...); err != nil {
		return err
	}
	s.drop(func(key linkKey, _ *link) bool { return key.mcp == m.ID })
	s.record(ctx, "mcp.login", m, nil)
	return nil
}

// FinishLogin ends the login with what the browser of the user in ctx brought back, and
// returns the server.
func (s *Service) FinishLogin(ctx context.Context, state, code, issuer string) (*Server, error) {
	user := core.Actor(ctx).ID
	s.mu.Lock()
	p := s.logins[state]
	if p != nil && p.owner == user {
		delete(s.logins, state) // it works once
	}
	s.mu.Unlock()
	if p == nil || p.owner != user {
		return nil, errLoginGone
	}
	select {
	case p.answer <- &auth.AuthorizationResult{Code: code, State: state, Iss: issuer}:
	case <-p.done:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	select {
	case <-p.done:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if p.err != nil {
		return nil, p.err
	}
	return s.Get(ctx, connection.Viewer{ID: user}, p.mcp)
}

// token returns the token for a server, and renews it when it is over. The new one may be
// the only one that works afterwards, so it is stored first.
// shortcut: two Jenteras on one database could renew it at the same time. Lock the row
// when that is supported.
func (s *Service) token(ctx context.Context, id uuid.UUID) (string, error) {
	s.tokens.Lock()
	defer s.tokens.Unlock()
	m, err := s.Repo.Find(ctx, id)
	if err != nil {
		return "", err
	}
	keys, err := s.open(m)
	if err != nil {
		return "", err
	}
	if keys.Login == nil || keys.Login.Token == nil {
		return "", errLogin
	}
	l := keys.Login
	if l.Token.Valid() {
		return l.Token.AccessToken, nil
	}
	if l.Token.RefreshToken == "" {
		return "", errLogin
	}
	client := &http.Client{Transport: s.transport, Timeout: dialFor, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	config := &oauth2.Config{ClientID: l.ClientID, ClientSecret: l.ClientSecret, Endpoint: oauth2.Endpoint{TokenURL: l.TokenURL, AuthStyle: l.AuthStyle}}
	// Not with ctx: a call that is given up must not lose the new token.
	renewing := context.WithValue(context.WithoutCancel(ctx), oauth2.HTTPClient, client)
	token, err := config.TokenSource(renewing, l.Token).Token()
	if refused := (*oauth2.RetrieveError)(nil); errors.As(err, &refused) && refused.Response != nil && refused.Response.StatusCode/100 == 4 {
		slog.Warn("An MCP server did not renew its token", "mcp_id", id, "code", refused.ErrorCode)
		return "", errLogin
	}
	if err != nil {
		return "", err
	}
	l.Token = token
	if err := s.seal(m, keys); err != nil {
		return "", err
	}
	return token.AccessToken, s.Repo.Update(renewing, m, "secret")
}
