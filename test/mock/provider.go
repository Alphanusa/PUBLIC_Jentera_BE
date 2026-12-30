// Package mock is a pretend world to try Jentera in: a login provider that lets anyone
// in, and a server in a container. It is never part of the API: Jentera only knows it as
// the address in OIDC_ISSUER.
package mock

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html/template"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

// Client is how Jentera signs in to the provider.
const (
	ClientID     = "jentera"
	ClientSecret = "rahasia-uji" //nolint:gosec // only for this pretend provider
	ACRBasic     = "urn:logto:acr:1fa"
	ACRMFA       = "urn:logto:acr:mfa"
)

// Provider behaves like Logto as far as Jentera sees it. Instead of asking for a
// password it shows a list of people to be.
type Provider struct {
	issuer, resource string
	key              *rsa.PrivateKey

	mu     sync.Mutex
	users  map[string][]string // permissions by name
	noMFA  bool
	grants map[string]grant // by code or refresh token
}

type grant struct {
	user, redirect, nonce, challenge, acr string
	scopes                                []string
	at                                    time.Time
}

func NewProvider(issuer, resource string) (*Provider, error) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	return &Provider{issuer: issuer, resource: resource, key: key, grants: map[string]grant{}, users: map[string][]string{
		"admin":     {"admin"},
		"operator":  {"server:read", "session:read", "session:control"},
		"pengamat":  {"server:read", "session:read"},
		"penyetuju": {"server:read", "session:read", "sudo:approve"},
		"tamu":      {},
	}}, err
}

// SetPermissions changes what name may do, as an admin would in Logto.
func (p *Provider) SetPermissions(name string, permissions ...string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.users[name] = permissions
}

// SetMFA says whether people can reach the MFA level.
func (p *Provider) SetMFA(can bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.noMFA = !can
}

func (p *Provider) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.Method + " " + r.URL.Path {
	case "GET /.well-known/openid-configuration":
		writeJSON(w, 200, map[string]any{
			"issuer": p.issuer, "authorization_endpoint": p.issuer + "/auth", "token_endpoint": p.issuer + "/token",
			"jwks_uri": p.issuer + "/jwks", "end_session_endpoint": p.issuer + "/logout", "revocation_endpoint": p.issuer + "/revoke",
			"id_token_signing_alg_values_supported": []string{"RS256"},
		})
	case "GET /jwks":
		writeJSON(w, 200, jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: p.key.Public(), KeyID: "uji", Algorithm: "RS256", Use: "sig"}}})
	case "GET /auth":
		p.authorize(w, r)
	case "POST /token":
		p.token(w, r)
	case "POST /revoke":
		p.mu.Lock()
		delete(p.grants, r.PostFormValue("token"))
		p.mu.Unlock()
	case "GET /logout":
		http.Redirect(w, r, r.URL.Query().Get("post_logout_redirect_uri"), http.StatusFound)
	default:
		http.NotFound(w, r)
	}
}

var page = template.Must(template.New("").Parse(`<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width">
<title>Penyedia login tiruan</title><body style="font:16px sans-serif;max-width:30rem;margin:4rem auto">
<h1>Penyedia login tiruan</h1><p>{{if .ACR}}Verifikasi ulang ({{.ACR}}) sebagai:{{else}}Masuk sebagai:{{end}}</p>
<ul>{{range .Choices}}<li><p><a href="{{.URL}}">{{.Name}}</a> {{.Permissions}}</p></li>{{end}}</ul>`))

func (p *Provider) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	back, err := url.Parse(q.Get("redirect_uri"))
	if err != nil || q.Get("client_id") != ClientID || q.Get("code_challenge_method") != "S256" || !strings.HasPrefix(q.Get("redirect_uri"), p.resource+"/") {
		http.Error(w, "permintaan login tidak valid", http.StatusBadRequest)
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	name := q.Get("user")
	if name == "" {
		type choice struct{ URL, Name, Permissions string }
		var choices []choice
		for _, name := range append(slices.Sorted(maps.Keys(p.users)), "batal") {
			q.Set("user", name)
			choices = append(choices, choice{"/auth?" + q.Encode(), name, strings.Join(p.users[name], " ")})
		}
		_ = page.Execute(w, map[string]any{"Choices": choices, "ACR": q.Get("acr_values")})
		return
	}
	answer := url.Values{"state": {q.Get("state")}}
	acr := q.Get("acr_values")
	switch _, known := p.users[name]; {
	case !known:
		answer.Set("error", "access_denied")
	case acr == ACRMFA && p.noMFA:
		answer.Set("error", "unmet_authentication_requirements")
	default:
		code := rand.Text()
		p.grants[code] = grant{user: name, redirect: q.Get("redirect_uri"), nonce: q.Get("nonce"), challenge: q.Get("code_challenge"),
			acr: acr, scopes: strings.Fields(q.Get("scope")), at: time.Now()}
		answer.Set("code", code)
	}
	back.RawQuery = answer.Encode()
	http.Redirect(w, r, back.String(), http.StatusFound)
}

func (p *Provider) token(w http.ResponseWriter, r *http.Request) {
	id, secret, _ := r.BasicAuth()
	if id != ClientID || secret != ClientSecret {
		writeJSON(w, 401, map[string]string{"error": "invalid_client"})
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	kind := r.PostFormValue("grant_type")
	secretName := map[string]string{"authorization_code": "code", "refresh_token": "refresh_token"}[kind]
	given := r.PostFormValue(secretName)
	g, ok := p.grants[given]
	delete(p.grants, given) // codes and refresh tokens work once
	if ok && kind == "authorization_code" {
		sum := sha256.Sum256([]byte(r.PostFormValue("code_verifier")))
		ok = g.redirect == r.PostFormValue("redirect_uri") && g.challenge == base64.RawURLEncoding.EncodeToString(sum[:])
	}
	if !ok {
		writeJSON(w, 400, map[string]string{"error": "invalid_grant"})
		return
	}
	now := time.Now()
	sub := "sub-" + g.user
	idToken := map[string]any{"iss": p.issuer, "aud": ClientID, "sub": sub, "iat": now.Unix(), "exp": now.Add(time.Hour).Unix(),
		"nonce": g.nonce, "name": strings.ToUpper(g.user[:1]) + g.user[1:], "username": g.user, "email": g.user + "@contoh.id", "auth_time": g.at.Unix()}
	if g.acr != "" {
		idToken["acr"], idToken["amr"] = g.acr, []string{"pwd"}
	}
	out := map[string]any{"token_type": "Bearer", "expires_in": 3600, "id_token": p.sign(idToken, "")}
	if r.PostFormValue("resource") == p.resource {
		var scopes []string
		for _, s := range p.users[g.user] {
			if slices.Contains(g.scopes, s) {
				scopes = append(scopes, s)
			}
		}
		out["access_token"] = p.sign(map[string]any{"iss": p.issuer, "aud": p.resource, "sub": sub, "iat": now.Unix(),
			"exp": now.Add(time.Hour).Unix(), "scope": strings.Join(scopes, " ")}, "at+jwt")
	} else {
		out["access_token"] = rand.Text()
	}
	if slices.Contains(g.scopes, "offline_access") {
		refresh := rand.Text()
		p.grants[refresh] = g
		out["refresh_token"] = refresh
	}
	writeJSON(w, 200, out)
}

func (p *Provider) sign(claims map[string]any, kind jose.ContentType) string {
	options := (&jose.SignerOptions{}).WithHeader("kid", "uji")
	if kind != "" {
		options = options.WithType(kind)
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: p.key}, options)
	if err != nil {
		panic(err)
	}
	token, err := jwt.Signed(signer).Claims(claims).Serialize()
	if err != nil {
		panic(err)
	}
	return token
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		fmt.Println("mock provider:", err)
	}
}
