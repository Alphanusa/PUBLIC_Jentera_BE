package oauth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/audit"
	"github.com/alphanusa/public_jentera_be/core/connection"
	"github.com/alphanusa/public_jentera_be/core/permission"
	"github.com/alphanusa/public_jentera_be/internal/common/pgtest"
	auditrepo "github.com/alphanusa/public_jentera_be/internal/modules/audit/repository"
	connectionrepo "github.com/alphanusa/public_jentera_be/internal/modules/connection/repository"
)

type owners struct{ perms permission.Set }

func (o *owners) Permissions(context.Context, uuid.UUID) (permission.Set, error) { return o.perms, nil }

const verifier = "a-verifier-that-is-long-enough-for-pkce-0123456789"

func challengeOf(v string) string {
	sum := sha256.Sum256([]byte(v))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

type fixture struct {
	*testing.T
	svc         *Service
	connections *connection.Service
	ctx         context.Context
	user        core.Ref
}

func setup(t *testing.T, documents *http.Client) *fixture {
	db := pgtest.DB(t)
	log := audit.New(auditrepo.New(db))
	servers := func(context.Context, uuid.UUID) (string, error) { return "", core.ErrNotFound }
	connections := connection.New(connectionrepo.New(db), &owners{permission.All}, servers, log, core.NewEvents())
	user := core.Ref{ID: core.NewID(), Name: "Dana"}
	return &fixture{t, New(NewRepository(db), connections, documents, "https://jentera.test"), connections, core.WithActor(context.Background(), user), user}
}

func (f *fixture) register(redirect string) string {
	f.Helper()
	c, err := f.svc.Register(f.ctx, Registration{ClientName: "Codex\x1b[31m", RedirectURIs: []string{redirect}})
	if err != nil {
		f.Fatal(err)
	}
	if c.ClientName != "Codex[31m" {
		f.Fatalf("client name %q", c.ClientName)
	}
	return c.ClientID
}

func (f *fixture) authorization(client, redirect string) Authorization {
	return Authorization{ResponseType: "code", ClientID: client, RedirectURI: redirect, CodeChallenge: challengeOf(verifier), CodeChallengeMethod: "S256",
		Resource: "https://jentera.test/mcp", State: "s t"}
}

func (f *fixture) start(a Authorization) *url.URL {
	f.Helper()
	address, err := f.svc.Start(f.ctx, a)
	if err != nil {
		f.Fatal(err)
	}
	u, err := url.Parse(address)
	if err != nil {
		f.Fatal(err)
	}
	return u
}

// connect goes through the whole approval and returns the code.
func (f *fixture) connect(client, redirect string, existing *uuid.UUID) string {
	f.Helper()
	u := f.start(f.authorization(client, redirect))
	id, err := uuid.Parse(u.Query().Get("request"))
	if err != nil {
		f.Fatalf("no request in %s", u)
	}
	address, err := f.svc.Approve(f.ctx, id, existing, "", connection.Access{AllServers: true, AllAccounts: true, Capabilities: []string{"terminal"}})
	if err != nil {
		f.Fatal(err)
	}
	u, _ = url.Parse(address)
	q := u.Query()
	if !strings.HasPrefix(address, redirect) || q.Get("state") != "s t" || q.Get("iss") != "https://jentera.test" || q.Get("code") == "" {
		f.Fatalf("redirect %s", address)
	}
	if _, err := f.svc.Approve(f.ctx, id, nil, "", connection.Access{}); !errors.Is(err, core.ErrNotFound) {
		f.Fatalf("a second answer: %v", err)
	}
	return q.Get("code")
}

func (f *fixture) exchange(in Exchange, want string) *Tokens {
	f.Helper()
	tokens, err := f.svc.Exchange(f.ctx, in)
	var e *Error
	if errors.As(err, &e) && e.Code == want {
		return nil
	}
	if err != nil || want != "" {
		f.Fatalf("got %v, want %q", err, want)
	}
	return tokens
}

func (f *fixture) valid(token string) bool {
	f.Helper()
	id, _, err := f.svc.Verify(f.ctx, token)
	if err == nil {
		_, err = f.connections.Grant(f.ctx, id)
	}
	if err != nil && !errors.Is(err, core.ErrNotFound) {
		f.Fatal(err)
	}
	return err == nil
}

func TestTokens(t *testing.T) {
	f := setup(t, http.DefaultClient)
	const registered, asked = "http://localhost/callback", "http://localhost:43117/callback"
	client := f.register(registered)
	code := f.connect(client, asked, nil)
	in := Exchange{GrantType: "authorization_code", ClientID: client, Code: code, RedirectURI: asked, CodeVerifier: verifier, Resource: "https://jentera.test/mcp"}

	// Every mistake is refused, and none of them uses up the code.
	for _, tc := range []struct {
		want   string
		change func(*Exchange)
	}{
		{"unsupported_grant_type", func(x *Exchange) { x.GrantType = "password" }},
		{"invalid_client", func(x *Exchange) { x.ClientID = "other" }},
		{"invalid_target", func(x *Exchange) { x.Resource = "https://other.test/mcp" }},
		{"invalid_grant", func(x *Exchange) { x.CodeVerifier = "" }},
		{"invalid_grant", func(x *Exchange) { x.CodeVerifier = strings.Repeat("x", 50) }},
		{"invalid_grant", func(x *Exchange) { x.RedirectURI = "http://localhost:1/callback" }},
		{"invalid_grant", func(x *Exchange) { x.Code = "guess" }},
		{"invalid_grant", func(x *Exchange) { x.GrantType, x.RefreshToken = "refresh_token", code }},
	} {
		wrong := in
		tc.change(&wrong)
		f.exchange(wrong, tc.want)
	}
	first := f.exchange(in, "")
	if !f.valid(first.AccessToken) || f.valid(first.RefreshToken) || f.valid("guess") {
		t.Fatal("only the access token opens the MCP address")
	}

	refresh := Exchange{GrantType: "refresh_token", ClientID: client, RefreshToken: first.RefreshToken}
	second := f.exchange(refresh, "")
	// The answer got lost: the app may try again for a moment.
	third := f.exchange(refresh, "")
	if !f.valid(second.AccessToken) || !f.valid(third.AccessToken) {
		t.Fatal("refreshed tokens do not work")
	}

	// Later the same token means that somebody copied it.
	f.exec("UPDATE oauth.tokens SET used_at = ? WHERE hash = ?", time.Now().Add(-time.Minute), core.HashToken(first.RefreshToken))
	f.exchange(refresh, "invalid_grant")
	if f.valid(first.AccessToken) || f.valid(third.AccessToken) {
		t.Fatal("a reused refresh token must end every token of the connection")
	}
	f.exchange(Exchange{GrantType: "refresh_token", ClientID: client, RefreshToken: third.RefreshToken}, "invalid_grant")

	// Approving again goes on with the same connection.
	list, err := f.connections.List(f.ctx, connection.Viewer{ID: f.user.ID})
	if err != nil || len(list) != 1 {
		t.Fatalf("connections %v %v", list, err)
	}
	in.Code = f.connect(client, asked, &list[0].ID)
	fourth := f.exchange(in, "")
	if !f.valid(fourth.AccessToken) {
		t.Fatal("the connection does not work again")
	}
	if list, _ = f.connections.List(f.ctx, connection.Viewer{ID: f.user.ID}); len(list) != 1 {
		t.Fatalf("%d connections", len(list))
	}

	// A code works once; the second time ends what the first gave.
	f.exchange(in, "invalid_grant")
	if f.valid(fourth.AccessToken) {
		t.Fatal("a reused code must end the tokens")
	}

	// Disconnecting ends a token at once.
	in.Code = f.connect(client, asked, &list[0].ID)
	fifth := f.exchange(in, "")
	if _, err := f.connections.Revoke(f.ctx, connection.Viewer{ID: core.NewID()}, list[0].ID); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("someone else's connection: %v", err)
	}
	if _, err := f.connections.Revoke(f.ctx, connection.Viewer{ID: f.user.ID}, list[0].ID); err != nil {
		t.Fatal(err)
	}
	if f.valid(fifth.AccessToken) {
		t.Fatal("a revoked connection still works")
	}

	// An app can end its own connection, and a second time is no error.
	in.Code = f.connect(client, asked, nil)
	sixth := f.exchange(in, "")
	for range 2 {
		if err := f.svc.Revoke(f.ctx, sixth.RefreshToken); err != nil {
			t.Fatal(err)
		}
	}
	if f.valid(sixth.AccessToken) {
		t.Fatal("revoking the refresh token must end the access token")
	}
}

func (f *fixture) exec(query string, args ...any) {
	f.Helper()
	if err := pgtest.DB(f.T).Exec(query, args...).Error; err != nil {
		f.Fatal(err)
	}
}

func TestAuthorize(t *testing.T) {
	f := setup(t, http.DefaultClient)
	const redirect = "https://app.test/cb?x=1"
	client := f.register(redirect)
	for _, tc := range []struct {
		want   string // in the address the browser is sent to
		change func(*Authorization)
	}{
		{"/koneksi/izinkan?error=bad_request", func(a *Authorization) { a.RedirectURI = "" }},
		{"/koneksi/izinkan?error=unknown_app", func(a *Authorization) { a.ClientID = "nobody" }},
		{"/koneksi/izinkan?error=unknown_app", func(a *Authorization) { a.ClientID = "https://app.test/" }},
		{"/koneksi/izinkan?error=bad_redirect", func(a *Authorization) { a.RedirectURI = "https://evil.test/cb?x=1" }},
		{"/koneksi/izinkan?error=bad_redirect", func(a *Authorization) { a.RedirectURI = "https://app.test/cb" }},
		{"error=unsupported_response_type", func(a *Authorization) { a.ResponseType = "token" }},
		{"error=invalid_request", func(a *Authorization) { a.CodeChallenge, a.CodeChallengeMethod = "", "" }},
		{"error=invalid_request", func(a *Authorization) { a.CodeChallengeMethod = "plain" }},
		{"error=invalid_target", func(a *Authorization) { a.Resource = "" }},
		{"error=invalid_target", func(a *Authorization) { a.Resource = "https://jentera.test/v1" }},
	} {
		a := f.authorization(client, redirect)
		tc.change(&a)
		u := f.start(a)
		if !strings.Contains(u.String(), tc.want) || strings.HasPrefix(tc.want, "error") != strings.HasPrefix(u.String(), "https://app.test/cb?") {
			t.Errorf("got %s, want %s", u, tc.want)
		}
	}

	u := f.start(f.authorization(client, redirect))
	id := uuid.MustParse(u.Query().Get("request"))
	request, err := f.svc.Request(f.ctx, f.user.ID, id)
	if err != nil || request.CallbackHost != "app.test" || request.CallbackLocal || len(request.Existing) != 0 {
		t.Fatalf("%+v %v", request, err)
	}
	other := core.WithActor(f.ctx, core.Ref{ID: core.NewID(), Name: "Eve"})
	if _, err := f.svc.Request(other, core.Actor(other).ID, id); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("another user sees the request: %v", err)
	}
	if _, err := f.svc.Approve(other, id, nil, "", connection.Access{}); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("another user answers the request: %v", err)
	}
	// An answer that is not valid leaves the request open.
	if _, err := f.svc.Approve(f.ctx, id, nil, "", connection.Access{Folders: []string{"srv"}}); core.ErrorCode(errors.Unwrap(err)) == "" && !strings.Contains(err.Error(), "bad_folder") {
		t.Errorf("a relative folder: %v", err)
	}
	address, err := f.svc.Deny(f.ctx, id)
	if err != nil || !strings.HasPrefix(address, "https://app.test/cb?") || !strings.Contains(address, "error=access_denied") {
		t.Errorf("denied: %s %v", address, err)
	}
	if _, err := f.svc.Request(f.ctx, f.user.ID, id); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("an answered request: %v", err)
	}

	for _, bad := range []string{"javascript:alert(1)", "http://app.test/cb", "https://u:p@app.test/", "https://app.test/#x", "cursor://x", ""} {
		if _, err := f.svc.Register(f.ctx, Registration{RedirectURIs: []string{bad}}); err == nil {
			t.Errorf("redirect_uri %q was accepted", bad)
		}
	}
}

func TestClientDocument(t *testing.T) {
	var app *httptest.Server
	app = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := app.URL + r.URL.Path
		switch r.URL.Path {
		case "/moved":
			http.Redirect(w, r, "/app.json", http.StatusFound)
			return
		case "/other":
			id = "https://claude.ai/oauth"
		case "/large":
			_, _ = w.Write(make([]byte, documentSize+1))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"client_id": id, "client_name": "Claude Code", "redirect_uris": []string{"http://localhost/callback", "http://127.0.0.1/callback"}})
	}))
	defer app.Close()
	documents := app.Client()
	documents.CheckRedirect = NewDocumentClient().CheckRedirect
	f := setup(t, documents)

	c, err := f.svc.client(f.ctx, app.URL+"/app.json")
	if err != nil || c.app.Name != "Claude Code" || c.app.Host != strings.TrimPrefix(app.URL, "https://") {
		t.Fatalf("%+v %v", c, err)
	}
	for uri, want := range map[string]bool{
		"http://localhost:5000/callback": true, "http://127.0.0.1:9/callback": true, "http://localhost/callback": true,
		"http://[::1]:9/callback": false, "http://localhost:5000/other": false, "https://localhost:5000/callback": false, "http://localhost.evil.test/callback": false,
	} {
		if c.allows(uri) != want {
			t.Errorf("allows(%s) = %v", uri, !want)
		}
	}
	for path, want := range map[string]error{"/moved": errAppUnreachable, "/other": errUnknownApp, "/large": errAppUnreachable} {
		if _, err := f.svc.client(f.ctx, app.URL+path); !errors.Is(err, want) {
			t.Errorf("%s: %v", path, err)
		}
	}
	// The real client does not go to an address inside a network.
	f.svc.documents = NewDocumentClient()
	if _, err := f.svc.client(f.ctx, app.URL+"/app.json"); !errors.Is(err, errAppUnreachable) || !strings.Contains(err.Error(), "not a public address") {
		t.Errorf("a private address: %v", err)
	}
	for ip, want := range map[string]bool{"1.1.1.1": true, "10.0.0.1": false, "169.254.169.254": false, "::ffff:127.0.0.1": false, "100.64.0.1": false,
		"fd00::1": false, "64:ff9b::a00:1": false, "2606:4700::1111": true, "0.0.0.0": false} {
		if public(netip.MustParseAddr(ip)) != want {
			t.Errorf("public(%s) = %v", ip, !want)
		}
	}
}
