package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/alphanusa/public_jentera_be/core/permission"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

// Provider talks to the OpenID Connect provider (Logto, or any other that puts the
// permissions of an API resource in the "scope" claim of a JWT access token).
type Provider struct {
	issuer, clientID, clientSecret, resource, redirectURL string
	client                                                *http.Client

	mu   sync.Mutex
	disc *discovered
}

type discovered struct {
	endpoint      oauth2.Endpoint
	idTokens      *oidc.IDTokenVerifier
	accessTokens  *oidc.IDTokenVerifier
	endSessionURL string
	revocationURL string
}

func NewProvider(issuer, clientID, clientSecret, resource, redirectURL string) *Provider {
	return &Provider{issuer: issuer, clientID: clientID, clientSecret: clientSecret, resource: resource, redirectURL: redirectURL,
		client: &http.Client{Timeout: 10 * time.Second}}
}

// discover reads the provider's metadata on first use, not at start, so Jentera
// starts while the provider is down.
func (p *Provider) discover(ctx context.Context) (*discovered, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.disc != nil {
		return p.disc, nil
	}
	provider, err := oidc.NewProvider(oidc.ClientContext(ctx, p.client), p.issuer)
	if err != nil {
		return nil, err
	}
	var extra struct {
		EndSession string `json:"end_session_endpoint"`
		Revocation string `json:"revocation_endpoint"`
	}
	if err := provider.Claims(&extra); err != nil {
		return nil, err
	}
	p.disc = &discovered{
		endpoint:      provider.Endpoint(),
		idTokens:      provider.Verifier(&oidc.Config{ClientID: p.clientID}),
		accessTokens:  provider.Verifier(&oidc.Config{ClientID: p.resource}),
		endSessionURL: extra.EndSession,
		revocationURL: extra.Revocation,
	}
	return p.disc, nil
}

func (p *Provider) authURL(d *discovered, scopes []string, flow flow, options ...oauth2.AuthCodeOption) string {
	config := oauth2.Config{ClientID: p.clientID, Endpoint: d.endpoint, RedirectURL: p.redirectURL, Scopes: scopes}
	return config.AuthCodeURL(flow.State, append(options, oidc.Nonce(flow.Nonce), oauth2.S256ChallengeOption(flow.Verifier))...)
}

// loginURL asks for the permissions and a refresh token. prompt=consent is what
// OpenID Connect requires for offline_access; the user sees no extra page for a
// first-party application in Logto. An app also asks for "login", so that another app on
// the device cannot get a login without the user noticing.
func (p *Provider) loginURL(ctx context.Context, flow flow) (string, error) {
	d, err := p.discover(ctx)
	if err != nil {
		return "", err
	}
	scopes := append([]string{oidc.ScopeOpenID, "profile", "email", oidc.ScopeOfflineAccess}, permission.All...)
	prompt := "consent"
	if flow.App != nil {
		prompt = "login consent"
	}
	return p.authURL(d, scopes, flow, oauth2.SetAuthURLParam("resource", p.resource), oauth2.SetAuthURLParam("prompt", prompt)), nil
}

// confirmURL asks the provider to verify the user again, however recent their login.
func (p *Provider) confirmURL(ctx context.Context, flow flow, acr string) (string, error) {
	d, err := p.discover(ctx)
	if err != nil {
		return "", err
	}
	return p.authURL(d, []string{oidc.ScopeOpenID}, flow, oauth2.SetAuthURLParam("max_age", "0"), oauth2.SetAuthURLParam("acr_values", acr)), nil
}

type tokens struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	IDToken      string `json:"id_token"`
}

// errRefused is the provider saying no, as opposed to not answering.
var errRefused = errors.New("refused by the login provider")

// token calls the token endpoint. golang.org/x/oauth2 cannot send "resource" with a
// refresh, and Logto needs it there to return a JWT.
func (p *Provider) token(ctx context.Context, form url.Values) (tokens, error) {
	var out tokens
	d, err := p.discover(ctx)
	if err != nil {
		return out, err
	}
	status, body, err := p.post(ctx, d.endpoint.TokenURL, form)
	if err != nil {
		return out, err
	}
	if status != http.StatusOK {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(body, &e)
		if e.Error == "invalid_grant" {
			return out, fmt.Errorf("%w: %s", errRefused, e.Error)
		}
		return out, fmt.Errorf("token endpoint answered %d %q", status, e.Error)
	}
	return out, json.Unmarshal(body, &out)
}

func (p *Provider) post(ctx context.Context, address string, form url.Values) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, address, strings.NewReader(form.Encode()))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.SetBasicAuth(url.QueryEscape(p.clientID), url.QueryEscape(p.clientSecret))
	res, err := p.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	return res.StatusCode, body, err
}

// idClaims is what Jentera reads from an ID token.
type idClaims struct {
	Sub      string   `json:"sub"`
	Name     string   `json:"name"`
	Username string   `json:"username"`
	Email    string   `json:"email"`
	ACR      string   `json:"acr"`
	AMR      []string `json:"amr"`
	AuthTime int64    `json:"auth_time"`
}

// exchange trades the code of a callback for tokens and checks the ID token.
func (p *Provider) exchange(ctx context.Context, code string, flow flow) (tokens, idClaims, error) {
	var claims idClaims
	form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {p.redirectURL}, "code_verifier": {flow.Verifier}}
	if flow.Action == nil {
		form.Set("resource", p.resource)
	}
	t, err := p.token(ctx, form)
	if err != nil {
		return t, claims, err
	}
	d, err := p.discover(ctx)
	if err != nil {
		return t, claims, err
	}
	id, err := d.idTokens.Verify(oidc.ClientContext(ctx, p.client), t.IDToken)
	if err != nil {
		return t, claims, fmt.Errorf("%w: id token: %w", errRefused, err)
	}
	if id.Nonce != flow.Nonce {
		return t, claims, fmt.Errorf("%w: id token has another nonce", errRefused)
	}
	return t, claims, id.Claims(&claims)
}

// permissions checks an access token (signature, issuer, audience, expiry, subject)
// and returns the permissions in it.
func (p *Provider) permissions(ctx context.Context, accessToken, sub string) (permission.Set, time.Time, error) {
	d, err := p.discover(ctx)
	if err != nil {
		return nil, time.Time{}, err
	}
	token, err := d.accessTokens.Verify(oidc.ClientContext(ctx, p.client), accessToken)
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("access token: %w", err)
	}
	if token.Subject != sub {
		return nil, time.Time{}, errors.New("access token belongs to another user")
	}
	var claims struct {
		Scope string `json:"scope"`
	}
	if err := token.Claims(&claims); err != nil {
		return nil, time.Time{}, err
	}
	return permission.FromScopes(strings.Fields(claims.Scope)), token.Expiry, nil
}

// refresh returns new tokens for the permission check.
func (p *Provider) refresh(ctx context.Context, refreshToken string) (tokens, error) {
	return p.token(ctx, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refreshToken}, "resource": {p.resource}})
}

// revoke ends the refresh token at the provider, as far as the provider can.
func (p *Provider) revoke(ctx context.Context, refreshToken string) error {
	d, err := p.discover(ctx)
	if err != nil || d.revocationURL == "" {
		return err
	}
	status, _, err := p.post(ctx, d.revocationURL, url.Values{"token": {refreshToken}, "token_type_hint": {"refresh_token"}})
	if err == nil && status != http.StatusOK {
		err = fmt.Errorf("revocation endpoint answered %d", status)
	}
	return err
}

// logoutURL is where the browser ends its session at the provider, or "".
func (p *Provider) logoutURL(ctx context.Context, returnURL string) string {
	d, err := p.discover(ctx)
	if err != nil || d.endSessionURL == "" {
		return ""
	}
	u, err := url.Parse(d.endSessionURL)
	if err != nil {
		return ""
	}
	q := u.Query()
	q.Set("client_id", p.clientID)
	q.Set("post_logout_redirect_uri", returnURL)
	u.RawQuery = q.Encode()
	return u.String()
}

// strongEnough reports whether a verification at level got satisfies wanted: an MFA
// verification also satisfies the basic level.
func strongEnough(got, wanted, basic, mfa string) bool {
	return got == wanted || slices.Equal([]string{got, wanted}, []string{mfa, basic})
}
