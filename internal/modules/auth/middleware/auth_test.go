package middleware

import (
	"context"
	"errors"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"template/internal/common"
	"template/internal/common/permission"

	"github.com/gofiber/fiber/v3"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

const testSecret = "test-secret-key-0123456789abcdef0123"

// fixedVersion is the permission version, and gives every user the permissions
// resolved from grants; resolved counts how often it was asked to, user is the
// last user it was asked for, and resolveErr fails that.
type fixedVersion struct {
	version    int64
	err        error
	grants     []permission.Grant
	resolved   int
	user       uuid.UUID
	resolveErr error
}

func (f *fixedVersion) CurrentVersion() (int64, error) { return f.version, f.err }

func (f *fixedVersion) Effective(_ context.Context, userID uuid.UUID) (permission.Set, int64, error) {
	f.resolved++
	f.user = userID
	return testCatalog.Resolve(f.grants), f.version, f.resolveErr
}

// noSessions is for tests that check no sudo: it fails every lookup.
type noSessions struct{}

func (noSessions) SudoUntil(context.Context, uuid.UUID, uuid.UUID) (time.Time, error) {
	return time.Time{}, errors.New("no session store in this test")
}

// storedSudo holds the password confirmation of each active session (by session
// ID); a session it does not hold has ended. err fails every lookup.
type storedSudo struct {
	until map[string]time.Time
	err   error
}

func (s *storedSudo) SudoUntil(_ context.Context, sessionID, _ uuid.UUID) (time.Time, error) {
	return s.until[sessionID.String()], s.err
}

var testCatalog = permission.MustCatalog([]permission.Node{
	{Name: "note.note.read"},
	{Name: "note.note.delete"},
})

// sign builds an access token the way the auth service does, with AccessClaims.
func sign(t *testing.T, claims AccessClaims) string {
	t.Helper()
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(testSecret))
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func claims(pv int64, grants ...permission.Grant) AccessClaims {
	return AccessClaims{
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   uuid.NewString(),
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Minute)),
		},
		Type: "access",
		Perm: testCatalog.Resolve(grants).Encode(),
		PV:   pv,
		PC:   testCatalog.Hash(),
		SID:  uuid.NewString(),
	}
}

func TestAuthenticateAndRequire(t *testing.T) {
	// The database gives the user note.note.read, as the tokens below do.
	versions := &fixedVersion{version: 7, grants: []permission.Grant{{Node: "note.note.read", Value: true}}}
	auth := New(testSecret, testCatalog, versions, noSessions{})
	app := fiber.New()
	app.Get("/read", auth.Authenticate(), auth.Require("note.note.read"), func(c fiber.Ctx) error {
		return c.SendString(strings.Join(Permissions(c).Names(), ","))
	})
	app.Get("/delete", auth.Authenticate(), auth.Require("note.note.delete"), func(c fiber.Ctx) error {
		return c.SendString("deleted")
	})

	reader := []permission.Grant{{Node: "note.note.read", Value: true}}
	// otherCatalog is a token of an instance with other nodes (a rolling deploy):
	// its bits mean nothing here, so they are left empty.
	otherCatalog := func(pv int64) AccessClaims {
		cl := claims(pv)
		cl.PC = "00000000"
		return cl
	}
	refresh := claims(7, reader...)
	refresh.Type = "refresh"

	for _, tc := range []struct {
		name       string
		path       string
		token      string
		wantCode   int
		wantInBody string
	}{
		{"current version", "/read", sign(t, claims(7, reader...)), 200, "note.note.read"},
		{"version newer than this instance knows", "/read", sign(t, claims(8, reader...)), 200, "note.note.read"},
		{"outdated version", "/read", sign(t, claims(6, reader...)), 401, "permissions_changed"},
		{"another node catalog", "/read", sign(t, otherCatalog(7)), 200, "note.note.read"},
		{"another node catalog, its permissions are resolved", "/delete", sign(t, otherCatalog(7)), 403, "Forbidden"},
		{"another node catalog, outdated version", "/read", sign(t, otherCatalog(6)), 401, "permissions_changed"},
		{"missing node", "/delete", sign(t, claims(7, reader...)), 403, "Forbidden"},
		{"wildcard grant", "/delete", sign(t, claims(7, permission.Grant{Node: "note.*", Value: true})), 200, "deleted"},
		{"refresh token type", "/read", sign(t, refresh), 401, "invalid token type"},
		{"no token", "/read", "", 401, "missing or malformed JWT"},
	} {
		req := httptest.NewRequest("GET", tc.path, nil)
		if tc.token != "" {
			req.Header.Set("Authorization", "Bearer "+tc.token)
		}
		resp, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != tc.wantCode || !strings.Contains(string(body), tc.wantInBody) {
			t.Errorf("%s: got %d %s, want %d containing %q", tc.name, resp.StatusCode, body, tc.wantCode, tc.wantInBody)
		}
	}
	// Only the two tokens of another catalog with the current version were resolved:
	// the others cost no query.
	if versions.resolved != 2 {
		t.Errorf("permissions resolved %d times, want 2", versions.resolved)
	}

	status := func(cl AccessClaims) int {
		t.Helper()
		req := httptest.NewRequest("GET", "/read", nil)
		req.Header.Set("Authorization", "Bearer "+sign(t, cl))
		resp, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode
	}
	// The permissions are resolved for the token's subject.
	cl := otherCatalog(7)
	if got := status(cl); got != 200 || versions.user.String() != cl.Subject {
		t.Errorf("another node catalog: status %d, resolved for %v; want 200, for the token's subject %s", got, versions.user, cl.Subject)
	}
	versions.resolveErr = errors.New("connection refused")
	if got := status(otherCatalog(7)); got != 500 {
		t.Errorf("permissions of another catalog unreadable: status = %d, want 500", got)
	}
	versions.err = errors.New("connection refused")
	if got := status(claims(7, reader...)); got != 500 {
		t.Errorf("version unreadable: status = %d, want 500", got)
	}
}

// The Bearer scheme is matched in any case (RFC 7235).
func TestAuthenticateAcceptsTheBearerSchemeInAnyCase(t *testing.T) {
	auth := New(testSecret, testCatalog, &fixedVersion{version: 7}, noSessions{})
	app := fiber.New()
	app.Get("/", auth.Authenticate(), func(c fiber.Ctx) error { return c.SendString("ok") })
	token := sign(t, claims(7))
	for header, want := range map[string]int{
		"Bearer " + token:  200,
		"bearer " + token:  200,
		"BEARER " + token:  200,
		"Bearer  " + token: 200,
		"Basic " + token:   401,
		"Bearer":           401,
	} {
		req := httptest.NewRequest("GET", "/", nil)
		req.Header.Set("Authorization", header)
		resp, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != want {
			t.Errorf("Authorization %.12q...: status = %d, want %d", header, resp.StatusCode, want)
		}
	}
}

// Services read the caller from the request's context (for the audit log).
func TestAuthenticateStoresTheUserInTheContext(t *testing.T) {
	auth := New(testSecret, testCatalog, &fixedVersion{version: 7}, noSessions{})
	app := fiber.New()
	app.Get("/", auth.Authenticate(), func(c fiber.Ctx) error {
		return c.SendString(common.UserID(c.Context()).String())
	})
	cl := claims(7)
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Authorization", "Bearer "+sign(t, cl))
	resp, err := app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	if string(body) != cl.Subject {
		t.Errorf("user in the context = %q, want the token's subject %q", body, cl.Subject)
	}
}

func TestRequireRefusesUnknownOrNoNodes(t *testing.T) {
	auth := New(testSecret, testCatalog, &fixedVersion{}, noSessions{})
	for name, nodes := range map[string][]string{
		"a node outside the catalog": {"note.note.reed"},
		"no node":                    nil,
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("Require with %s did not panic", name)
				}
			}()
			auth.Require(nodes...)
		}()
	}
}

// BenchmarkVerifyAndRequire is the whole per-request permission check: signature,
// cached version, catalog hash, bitset decode, and the bit lookup.
func BenchmarkVerifyAndRequire(b *testing.B) {
	auth := New(testSecret, testCatalog, &fixedVersion{version: 7}, noSessions{})
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims(7, permission.Grant{Node: "note.*", Value: true})).SignedString([]byte(testSecret))
	if err != nil {
		b.Fatal(err)
	}
	for b.Loop() {
		id, err := auth.Verify(context.Background(), token)
		if err != nil || !id.Permissions.Has("note.note.read") {
			b.Fatal("check failed", err)
		}
	}
}

// Sudo needs both the token's claim and the stored session: a session that ended
// (logout, logout-all, a revoked device, a password reset) or whose confirmation
// ended takes sudo away from access tokens that still carry it.
func TestRequireSudo(t *testing.T) {
	sessions := &storedSudo{until: map[string]time.Time{}}
	auth := New(testSecret, testCatalog, &fixedVersion{version: 7}, sessions)
	app := fiber.New()
	app.Delete("/note", auth.Authenticate(), auth.Require("note.note.delete"), auth.RequireSudo(), func(c fiber.Ctx) error {
		return c.SendString("deleted")
	})
	deleter := permission.Grant{Node: "note.*", Value: true}
	reader := permission.Grant{Node: "note.note.read", Value: true}
	inAMinute := time.Now().Add(time.Minute)
	// withSudo signs a token whose claim says sudo until until, of a session that
	// holds it until stored (zero: the session has ended).
	withSudo := func(until, stored time.Time, g permission.Grant) string {
		cl := claims(7, g)
		cl.SudoExp = until.Unix()
		if !stored.IsZero() {
			sessions.until[cl.SID] = stored
		}
		return sign(t, cl)
	}

	for _, tc := range []struct {
		name      string
		token     string
		wantCode  int
		wantError string
	}{
		{"no sudo", sign(t, claims(7, deleter)), 403, "sudo_required"},
		{"sudo expired", withSudo(time.Now().Add(-time.Second), inAMinute, deleter), 403, "sudo_required"},
		{"sudo valid", withSudo(inAMinute, inAMinute, deleter), 200, "deleted"},
		{"sudo without the permission", withSudo(inAMinute, inAMinute, reader), 403, "Forbidden"},
		{"the session has ended", withSudo(inAMinute, time.Time{}, deleter), 403, "sudo_required"},
		{"the session's sudo has ended", withSudo(inAMinute, time.Now().Add(-time.Second), deleter), 403, "sudo_required"},
	} {
		req := httptest.NewRequest("DELETE", "/note", nil)
		req.Header.Set("Authorization", "Bearer "+tc.token)
		resp, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != tc.wantCode || !strings.Contains(string(body), tc.wantError) {
			t.Errorf("%s: got %d %s, want %d with %q", tc.name, resp.StatusCode, body, tc.wantCode, tc.wantError)
		}
	}

	sessions.err = errors.New("connection refused")
	req := httptest.NewRequest("DELETE", "/note", nil)
	req.Header.Set("Authorization", "Bearer "+withSudo(inAMinute, inAMinute, deleter))
	resp, err := app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 500 {
		t.Errorf("session unreadable: status = %d, want 500", resp.StatusCode)
	}
}
