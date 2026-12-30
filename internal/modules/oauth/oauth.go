// Package oauth is the authorization server for the MCP address: how an AI app gets a
// token after a logged-in user approved it. It speaks OAuth 2.1 for public clients:
// authorization codes with PKCE, rotating refresh tokens, client ID metadata documents,
// and dynamic registration. What a token may do is decided by core/connection.
package oauth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/connection"
)

const (
	requestTTL = 15 * time.Minute
	codeTTL    = 2 * time.Minute
	accessTTL  = time.Hour
	// refreshTTL counts from the last use, because every use gives a new one.
	refreshTTL = 90 * 24 * time.Hour
	// retryTime is how long a used refresh token may come back: the app did not get the
	// answer, or two of its processes refreshed at once. Later it means that it leaked.
	retryTime = 30 * time.Second

	scope = "mcp"
)

// Service gives tokens to approved apps.
type Service struct {
	repo        *Repository
	connections *connection.Service
	documents   *http.Client
	publicURL   string
}

// New makes the service. documents reads the descriptions of apps (NewDocumentClient).
func New(repo *Repository, connections *connection.Service, documents *http.Client, publicURL string) *Service {
	s := &Service{repo: repo, connections: connections, documents: documents, publicURL: publicURL}
	connections.OnRevoked(func(ctx context.Context, id uuid.UUID) {
		// Requests look at the connection too, so a failure here opens nothing.
		if err := repo.withdraw(ctx, id); err != nil {
			slog.Error("Deleting the tokens of a revoked connection failed", "connection_id", id, "error", err)
		}
	})
	return s
}

// Resource is the MCP address, which is also what every token is for.
func (s *Service) Resource() string { return s.publicURL + "/mcp" }

func (s *Service) isResource(value string) bool {
	return strings.TrimSuffix(value, "/") == s.Resource()
}

// Authorization is what an app sends with the user's browser.
type Authorization struct {
	ResponseType        string `query:"response_type"`
	ClientID            string `query:"client_id"`
	RedirectURI         string `query:"redirect_uri"`
	CodeChallenge       string `query:"code_challenge"`
	CodeChallengeMethod string `query:"code_challenge_method"`
	Resource            string `query:"resource"`
	State               string `query:"state"`
}

// challenge is a SHA-256 in base64url.
var challenge = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)

// Start checks an app and returns where to send the browser: to the page that asks the
// user, or back to the app with an error, but only to an address that the app listed.
func (s *Service) Start(ctx context.Context, a Authorization) (string, error) {
	page := func(key, value string) string { return "/koneksi/izinkan?" + key + "=" + url.QueryEscape(value) }
	if a.ClientID == "" || a.RedirectURI == "" || len(a.State) > 2000 {
		return page("error", "bad_request"), nil
	}
	c, err := s.client(ctx, a.ClientID)
	switch {
	case errors.Is(err, errUnknownApp):
		return page("error", "unknown_app"), nil
	case errors.Is(err, errAppUnreachable):
		slog.Warn("Reading the description of an AI app failed", "client_id", a.ClientID, "error", err)
		return page("error", "app_unreachable"), nil
	case err != nil:
		return "", err
	case !c.allows(a.RedirectURI):
		return page("error", "bad_redirect"), nil
	}
	refuse := func(code, description string) (string, error) {
		return s.answer(a.RedirectURI, a.State, url.Values{"error": {code}, "error_description": {description}}), nil
	}
	switch {
	case a.ResponseType != "code":
		return refuse("unsupported_response_type", "only code is supported")
	case a.CodeChallengeMethod != "S256" || !challenge.MatchString(a.CodeChallenge):
		return refuse("invalid_request", "PKCE with S256 is required")
	case !s.isResource(a.Resource):
		return refuse("invalid_target", "resource must be "+s.Resource())
	}
	// A random id, not NewID: whoever knows it can see and claim the request.
	q := &request{ID: uuid.New(), ClientID: c.id, App: c.app, RedirectURI: a.RedirectURI, State: a.State, Challenge: a.CodeChallenge, ExpiresAt: time.Now().Add(requestTTL)}
	if err := s.repo.createRequest(ctx, q); err != nil {
		return "", err
	}
	return page("request", q.ID.String()), nil
}

// answer adds values to an address that was checked before.
func (s *Service) answer(redirectURI, state string, values url.Values) string {
	u, err := url.Parse(redirectURI)
	if err != nil { // it was parsed when the request came in
		return "/koneksi/izinkan?error=bad_redirect"
	}
	q := u.Query()
	for key, value := range values {
		q[key] = value
	}
	if state != "" {
		q.Set("state", state)
	}
	q.Set("iss", s.publicURL) // RFC 9207
	u.RawQuery = q.Encode()
	return u.String()
}

// Request is what the user has to decide about.
type Request struct {
	ID            uuid.UUID                `json:"id"`
	App           connection.App           `json:"app"`
	CallbackHost  string                   `json:"callback_host"`
	CallbackLocal bool                     `json:"callback_local"`
	Existing      []*connection.Connection `json:"existing"`
	ExpiresAt     time.Time                `json:"expires_at"`
}

// Request returns an open request. The first user who asks for it owns it.
func (s *Service) Request(ctx context.Context, user, id uuid.UUID) (*Request, error) {
	q, err := s.repo.claimRequest(ctx, id, user)
	if err != nil {
		return nil, err
	}
	existing, err := s.connections.Existing(ctx, user, q.App)
	if err != nil {
		return nil, err
	}
	u, local, _ := callback(q.RedirectURI)
	return &Request{ID: q.ID, App: q.App, CallbackHost: u.Host, CallbackLocal: local, Existing: existing, ExpiresAt: q.ExpiresAt}, nil
}

// Approve makes the connection in the name of the user in ctx and returns where the
// browser takes the code. existing is a connection to use again, or nil.
func (s *Service) Approve(ctx context.Context, id uuid.UUID, existing *uuid.UUID, label string, access connection.Access) (string, error) {
	q, err := s.repo.takeRequest(ctx, id, core.Actor(ctx).ID)
	if err != nil {
		return "", err
	}
	c, err := s.connections.Approve(ctx, q.ClientID, q.App, existing, label, access)
	if err != nil {
		// A choice that is not valid leaves the request open.
		return "", errors.Join(err, s.repo.createRequest(context.WithoutCancel(ctx), q))
	}
	if existing != nil {
		if err := s.repo.withdraw(ctx, c.ID); err != nil {
			return "", err
		}
	}
	code, now := core.RandomToken(), time.Now()
	err = s.repo.createTokens(ctx, &token{Hash: core.HashToken(code), Kind: kindCode, ConnectionID: c.ID, ClientID: q.ClientID,
		RedirectURI: q.RedirectURI, Challenge: q.Challenge, CreatedAt: now, ExpiresAt: now.Add(codeTTL)})
	if err != nil {
		return "", err
	}
	return s.answer(q.RedirectURI, q.State, url.Values{"code": {code}}), nil
}

// Deny refuses the app and returns where the browser tells it.
func (s *Service) Deny(ctx context.Context, id uuid.UUID) (string, error) {
	q, err := s.repo.takeRequest(ctx, id, core.Actor(ctx).ID)
	if err != nil {
		return "", err
	}
	return s.answer(q.RedirectURI, q.State, url.Values{"error": {"access_denied"}, "error_description": {"the user refused"}}), nil
}

// Error is an error for the app, in the form of RFC 6749.
type Error struct {
	Code        string `json:"error"`
	Description string `json:"error_description"`
}

func (e *Error) Error() string { return e.Code + ": " + e.Description }

// Tokens is the answer of the token address.
type Tokens struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int    `json:"expires_in"`
	RefreshToken string `json:"refresh_token"`
	Scope        string `json:"scope"`
}

// Exchange is a request to the token address.
type Exchange struct {
	GrantType, ClientID, Resource   string
	Code, RedirectURI, CodeVerifier string
	RefreshToken                    string
}

// Exchange gives tokens for a code or a refresh token. The error is an *Error when it is
// the app's.
func (s *Service) Exchange(ctx context.Context, in Exchange) (*Tokens, error) {
	if in.Resource != "" && !s.isResource(in.Resource) {
		return nil, &Error{"invalid_target", "resource must be " + s.Resource()}
	}
	kind, value := kindCode, in.Code
	switch in.GrantType {
	case "authorization_code":
	case "refresh_token":
		kind, value = kindRefresh, in.RefreshToken
	default:
		return nil, &Error{"unsupported_grant_type", "use authorization_code or refresh_token"}
	}
	invalid := &Error{"invalid_grant", "it is unknown, used, or expired"}
	hash := core.HashToken(value)
	// Everything that can be wrong with an unused token is checked before it is used up.
	row, err := s.repo.findToken(ctx, hash)
	if errors.Is(err, core.ErrNotFound) || err == nil && row.Kind != kind {
		return nil, invalid
	}
	if err != nil {
		return nil, err
	}
	if in.ClientID != row.ClientID {
		return nil, &Error{"invalid_client", "client_id does not match"}
	}
	if kind == kindCode && (in.RedirectURI != "" && in.RedirectURI != row.RedirectURI || !verifies(in.CodeVerifier, row.Challenge)) {
		return nil, &Error{"invalid_grant", "redirect_uri or code_verifier does not match"}
	}
	row, first, err := s.repo.useToken(ctx, kind, hash)
	if errors.Is(err, core.ErrNotFound) {
		return nil, invalid
	}
	if err != nil {
		return nil, err
	}
	if !first {
		if row.UsedAt == nil {
			return nil, invalid // expired
		}
		if kind == kindCode || time.Since(*row.UsedAt) > retryTime {
			if err := s.repo.withdraw(ctx, row.ConnectionID); err != nil {
				return nil, err
			}
			s.connections.Leaked(ctx, row.ConnectionID)
			return nil, invalid
		}
	}
	access, refresh, now := core.RandomToken(), core.RandomToken(), time.Now()
	err = s.repo.createTokens(ctx,
		&token{Hash: core.HashToken(access), Kind: kindAccess, ConnectionID: row.ConnectionID, ClientID: row.ClientID, CreatedAt: now, ExpiresAt: now.Add(accessTTL)},
		&token{Hash: core.HashToken(refresh), Kind: kindRefresh, ConnectionID: row.ConnectionID, ClientID: row.ClientID, CreatedAt: now, ExpiresAt: now.Add(refreshTTL)})
	if err != nil {
		return nil, err
	}
	return &Tokens{AccessToken: access, TokenType: "Bearer", ExpiresIn: int(accessTTL.Seconds()), RefreshToken: refresh, Scope: scope}, nil
}

// verifies checks PKCE: the app that has the code is the one that asked for it.
func verifies(verifier, challenge string) bool {
	if len(verifier) < 43 || len(verifier) > 128 {
		return false
	}
	sum := sha256.Sum256([]byte(verifier))
	return subtle.ConstantTimeCompare([]byte(base64.RawURLEncoding.EncodeToString(sum[:])), []byte(challenge)) == 1
}

// Revoke ends the connection of a token. An unknown token is no error (RFC 7009).
func (s *Service) Revoke(ctx context.Context, value string) error {
	row, err := s.repo.findToken(ctx, core.HashToken(value))
	if err == nil {
		err = s.connections.Disconnect(ctx, row.ConnectionID)
	}
	if errors.Is(err, core.ErrNotFound) {
		return nil
	}
	return err
}

// Verify returns the connection of an access token and when the token expires, or
// core.ErrNotFound.
func (s *Service) Verify(ctx context.Context, value string) (uuid.UUID, time.Time, error) {
	row, err := s.repo.findToken(ctx, core.HashToken(value))
	if err != nil {
		return uuid.Nil, time.Time{}, err
	}
	if row.Kind != kindAccess || !time.Now().Before(row.ExpiresAt) {
		return uuid.Nil, time.Time{}, core.ErrNotFound
	}
	return row.ConnectionID, row.ExpiresAt, nil
}

// Registration is an app that describes itself (RFC 7591).
type Registration struct {
	ClientName   string   `json:"client_name"`
	RedirectURIs []string `json:"redirect_uris"`
}

// Registered is the answer to a Registration.
type Registered struct {
	ClientID                string   `json:"client_id"`
	ClientIDIssuedAt        int64    `json:"client_id_issued_at"`
	ClientName              string   `json:"client_name"`
	RedirectURIs            []string `json:"redirect_uris"`
	GrantTypes              []string `json:"grant_types"`
	ResponseTypes           []string `json:"response_types"`
	TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
	Scope                   string   `json:"scope"`
}

// Register gives an app an id. The id gives access to nothing.
func (s *Service) Register(ctx context.Context, in Registration) (*Registered, error) {
	if len(in.RedirectURIs) == 0 || len(in.RedirectURIs) > 20 || slices.ContainsFunc(in.RedirectURIs, func(raw string) bool {
		_, _, ok := callback(raw)
		return !ok
	}) {
		return nil, &Error{"invalid_redirect_uri", "use https, or http on localhost"}
	}
	c := &registered{ID: core.RandomToken(), Name: appName(in.ClientName), RedirectURIs: in.RedirectURIs, CreatedAt: time.Now()}
	if c.Name == "" {
		c.Name = "Aplikasi tanpa nama"
	}
	if err := s.repo.createClient(ctx, c); err != nil {
		return nil, err
	}
	return &Registered{ClientID: c.ID, ClientIDIssuedAt: c.CreatedAt.Unix(), ClientName: c.Name, RedirectURIs: c.RedirectURIs, GrantTypes: grantTypes,
		ResponseTypes: []string{"code"}, TokenEndpointAuthMethod: "none", Scope: scope}, nil
}

var grantTypes = []string{"authorization_code", "refresh_token"}

// StartCleanup deletes what has expired every hour until ctx ends.
func (s *Service) StartCleanup(ctx context.Context) {
	core.Background.Go("OAuth cleanup failed", func() {
		ticker := time.NewTicker(time.Hour)
		defer ticker.Stop()
		for {
			if err := s.repo.cleanup(ctx, time.Now()); err != nil && ctx.Err() == nil {
				slog.Error("Deleting expired OAuth tokens failed", "error", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	})
}
