package middleware

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"template/internal/common"
	"template/internal/common/permission"
	"template/internal/common/types"

	"github.com/gofiber/fiber/v3"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

// ErrPermissionsChanged means the token's permissions are outdated: they were
// built from an older permission version. The client refreshes its tokens and
// retries.
var ErrPermissionsChanged = errors.New("permissions_changed")

// errPermissionsUnavailable means the permission version, or the permissions of a
// token from another node catalog, could not be read, so the token cannot be
// checked. It is a server error, not the client's.
var errPermissionsUnavailable = errors.New("read permissions")

// PermissionSource reports the current permission version and resolves a user's
// permissions. *service.Permissions from the auth module satisfies it, reading the
// version from the database at most once per interval.
type PermissionSource interface {
	CurrentVersion() (int64, error)
	// Effective resolves the user's permissions from the database.
	Effective(ctx context.Context, userID uuid.UUID) (permission.Set, int64, error)
}

// Sessions reports the password confirmation stored on a session.
// *authrepo.Repository from the auth module satisfies it.
type Sessions interface {
	// SudoUntil returns until when the active session of the user holds its last
	// password confirmation, or the zero time.
	SudoUntil(ctx context.Context, sessionID, userID uuid.UUID) (time.Time, error)
}

// Auth memeriksa JWT access token yang ditandatangani dengan secret key milik API.
// Dibuat sekali saat start, lalu dipakai route modul mana pun lewat Authenticate()
// dan Require().
type Auth struct {
	secretKey []byte
	catalog   *permission.Catalog
	perms     PermissionSource
	sessions  Sessions
}

// New membuat Auth untuk secret key penanda tangan access token, katalog node,
// sumber versi permission, and the sessions that sudo is checked against.
func New(secretKey string, catalog *permission.Catalog, perms PermissionSource, sessions Sessions) *Auth {
	return &Auth{secretKey: []byte(secretKey), catalog: catalog, perms: perms, sessions: sessions}
}

// AccessClaims is the access token, signed by the auth service and checked here.
// Perm is the user's permission bitset (permission.Set.Encode), PV the permission
// version it was built from, and PC the hash of the node catalog that gives the
// bits their meaning. Verify rejects tokens whose PV is outdated, and resolves the
// permissions of a token with another PC from the database. SID is the session
// the token belongs to, and SudoExp (Unix seconds) when its password confirmation
// stops covering sensitive actions.
type AccessClaims struct {
	jwt.RegisteredClaims
	Type    string `json:"type"`
	Perm    string `json:"perm"`
	PV      int64  `json:"pv"`
	PC      string `json:"pc"`
	SID     string `json:"sid"`
	SudoExp int64  `json:"sudo_exp,omitempty"`
}

// Identity is what a valid access token says about the caller.
type Identity struct {
	UserID      uuid.UUID
	SessionID   uuid.UUID
	Permissions permission.Set
	// SudoUntil is when, by the token, the session's password confirmation expires
	// (zero: none). InSudo also checks the session stored in the database.
	SudoUntil time.Time
}

// Verify memvalidasi JWT access token dan mengembalikan identitas pemiliknya.
// Token dengan versi permission lama menghasilkan ErrPermissionsChanged.
//
// A token built with another node catalog comes from an instance that runs
// another version of the API, during a rolling deploy that changes the nodes. Its
// bits mean nothing here, so its permissions are resolved from the database for
// this request instead of refusing it: otherwise the client, refreshing on
// whichever instance answers, could be refused back and forth until the deploy
// ends. Only such a token costs queries (three per request, not cached, until it
// is refreshed); Effective returns the final set, with denies applied and expired
// grants left out.
func (a *Auth) Verify(ctx context.Context, token string) (Identity, error) {
	var id Identity
	if token == "" {
		return id, fmt.Errorf("missing or malformed JWT")
	}
	var claims AccessClaims
	// Only accept the algorithm we sign with, and reject tokens without an expiry.
	_, err := jwt.ParseWithClaims(token, &claims, func(token *jwt.Token) (interface{}, error) {
		return a.secretKey, nil
	}, jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}), jwt.WithExpirationRequired())
	if err != nil {
		return id, err
	}

	if claims.Type != "access" {
		return id, fmt.Errorf("invalid token type")
	}
	if id.UserID, err = uuid.Parse(claims.Subject); err != nil {
		return id, fmt.Errorf("invalid user ID in JWT: %w", err)
	}
	if id.SessionID, err = uuid.Parse(claims.SID); err != nil {
		return id, fmt.Errorf("invalid JWT schema")
	}

	current, err := a.perms.CurrentVersion()
	if err != nil {
		return id, fmt.Errorf("%w: %w", errPermissionsUnavailable, err)
	}
	// A newer version than ours is fine: another instance issued the token after a
	// change this instance has not read yet.
	if claims.PV < current {
		return id, ErrPermissionsChanged
	}
	if claims.PC != a.catalog.Hash() {
		if id.Permissions, _, err = a.perms.Effective(ctx, id.UserID); err != nil {
			return id, fmt.Errorf("%w: %w", errPermissionsUnavailable, err)
		}
	} else if id.Permissions, err = a.catalog.Decode(claims.Perm); err != nil {
		return id, fmt.Errorf("invalid JWT schema")
	}
	if claims.SudoExp > 0 {
		id.SudoUntil = time.Unix(claims.SudoExp, 0)
	}
	return id, nil
}

// Authenticate adalah middleware yang mewajibkan JWT access token valid dengan
// permission terkini. Hasilnya disimpan di locals "userId", "permissions",
// "sessionId", dan "sudoUntil". The user ID also goes into the request's context
// (common.UserID), where services read who made a change for the audit log.
func (a *Auth) Authenticate() fiber.Handler {
	return func(c fiber.Ctx) error {
		id, err := a.Verify(c.Context(), bearerToken(c.Get("Authorization")))
		if errors.Is(err, errPermissionsUnavailable) {
			return common.InternalError(c, "Internal server error", err)
		}
		if err != nil {
			return c.Status(fiber.StatusUnauthorized).JSON(types.Response{
				Message: "Unauthorized",
				Error:   err.Error(),
			})
		}

		c.Locals("userId", id.UserID)
		c.Locals("permissions", id.Permissions)
		c.Locals("sessionId", id.SessionID)
		c.Locals("sudoUntil", id.SudoUntil)
		c.SetContext(common.WithUserID(c.Context(), id.UserID))
		return c.Next()
	}
}

// bearerToken returns the token of an Authorization header. The scheme is matched
// in any case, and may be followed by more than one space (RFC 7235, section
// 2.1). A header without the scheme is returned whole, as before, so the token
// check refuses anything that is not a token.
func bearerToken(header string) string {
	scheme, token, ok := strings.Cut(header, " ")
	if ok && strings.EqualFold(scheme, "Bearer") {
		return strings.TrimLeft(token, " ")
	}
	return header
}

// SessionID mengembalikan id session milik access token yang sedang dipakai.
func SessionID(c fiber.Ctx) uuid.UUID {
	id, _ := c.Locals("sessionId").(uuid.UUID)
	return id
}

// InSudo reports whether the user confirmed their password recently (POST
// /v1/auth/sudo): the access token carries the confirmation, and its session,
// read from the database, is still active and holds a confirmation that has not
// ended. So a session that ended (logout, logout-all, revoking the device, a
// password reset) takes sudo away at once, also from access tokens that are still
// valid. Only a token that carries sudo costs a query.
func (a *Auth) InSudo(c fiber.Ctx) (bool, error) {
	claimed, _ := c.Locals("sudoUntil").(time.Time)
	if !time.Now().Before(claimed) {
		return false, nil
	}
	userID, _ := c.Locals("userId").(uuid.UUID)
	stored, err := a.sessions.SudoUntil(c.Context(), SessionID(c), userID)
	if err != nil {
		return false, err
	}
	return time.Now().Before(stored), nil
}

// SudoRequired menjawab 403 "sudo_required": client meminta password, memanggil
// POST /v1/auth/sudo, lalu mengulang request dengan access token yang baru.
func SudoRequired(c fiber.Ctx) error {
	return c.Status(fiber.StatusForbidden).JSON(types.Response{
		Message: "Confirm your password to continue",
		Error:   "sudo_required",
	})
}

// RequireSudo mewajibkan konfirmasi password yang masih berlaku untuk aksi
// sensitif (see InSudo). Pasang setelah Require(), supaya user tanpa izin ditolak
// tanpa diminta password. Sudo tidak memberi izin apa pun.
func (a *Auth) RequireSudo() fiber.Handler {
	return func(c fiber.Ctx) error {
		ok, err := a.InSudo(c)
		if err != nil {
			return common.InternalError(c, "Internal server error", err)
		}
		if ok {
			return c.Next()
		}
		return SudoRequired(c)
	}
}

// Permissions mengembalikan permission user yang sedang login (dari access
// token). Tanpa Authenticate, hasilnya Set kosong yang menolak semua node.
func Permissions(c fiber.Ctx) permission.Set {
	perms, _ := c.Locals("permissions").(permission.Set)
	return perms
}

// Require mewajibkan user memiliki seluruh node yang diberikan; pasang setelah
// Authenticate(). Tanpa node, atau dengan node yang tidak ada di katalog, Require
// panic saat route didaftarkan, sehingga salah ketik ketahuan saat start dan route
// tidak terbuka tanpa sengaja.
func (a *Auth) Require(nodes ...string) fiber.Handler {
	if len(nodes) == 0 {
		panic("auth.Require: no permission node given")
	}
	for _, n := range nodes {
		if !a.catalog.Contains(n) {
			panic(fmt.Sprintf("auth.Require: permission node %q is not in the catalog", n))
		}
	}
	return func(c fiber.Ctx) error {
		if Permissions(c).Has(nodes...) {
			return c.Next()
		}
		return c.Status(fiber.StatusForbidden).JSON(types.Response{
			Message: "You do not have permission to access this resource",
			Error:   "Forbidden",
		})
	}
}
