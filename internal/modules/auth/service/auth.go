package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/alphanusa/public_jentera_be/core/approval"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/audit"
	"github.com/alphanusa/public_jentera_be/core/permission"
	"github.com/alphanusa/public_jentera_be/internal/common"
	repository "github.com/alphanusa/public_jentera_be/internal/modules/auth/repository"

	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/log"
	"github.com/google/uuid"
	"golang.org/x/oauth2"
	"gorm.io/gorm"
)

const (
	flowTTL = 10 * time.Minute
	// clockSkew is how far the provider's clock may be from ours.
	clockSkew = 10 * time.Second
)

var (
	errUnauthenticated     = core.NewError(fiber.StatusUnauthorized, "unauthenticated", "Kamu belum masuk")
	errConfirmationExpired = core.Conflict("confirmation_expired", "Sesi login sudah berganti")
	errProvider            = core.NewError(fiber.StatusBadGateway, "provider_unavailable", "Penyedia login tidak bisa dihubungi")
)

// Config is the login setup.
type Config struct {
	PublicURL    string
	ACRBasic     string
	ACRMFA       string
	CheckEvery   time.Duration
	LoginMaxTime time.Duration
}

// Service logs users in through the provider and keeps their permissions current.
type Service struct {
	repo     *repository.Repository
	provider *Provider
	cache    common.CacheProvider
	vault    *core.Vault
	audit    *audit.Service
	config   Config

	confirmed map[string]ConfirmedFunc
	keeps     func(ctx context.Context, userID uuid.UUID) (bool, error)
	lost      []func(ctx context.Context, user core.Ref, remaining permission.Set)
}

func New(repo *repository.Repository, provider *Provider, cache common.CacheProvider, vault *core.Vault, audit *audit.Service, config Config) *Service {
	return &Service{repo: repo, provider: provider, cache: cache, vault: vault, audit: audit, config: config, confirmed: map[string]ConfirmedFunc{}}
}

// Identity is a logged-in user.
type Identity struct {
	LoginID     uuid.UUID
	App         bool // logged in from an application, not a browser
	User        core.Ref
	Email       string
	Permissions permission.Set
}

// Action is what a repeated verification unlocks: exactly this, once.
type Action struct {
	Kind   string    `json:"kind"`
	ID     uuid.UUID `json:"id"`
	Value  string    `json:"value"`
	Always bool      `json:"always"`
}

// ConfirmedFunc carries out an action after the verification.
type ConfirmedFunc func(ctx context.Context, id Identity, action Action, confirmation approval.Confirmation) error

// Confirmer asks a user to verify again before an action; *Service satisfies it.
type Confirmer interface {
	OnConfirmed(kind string, f ConfirmedFunc)
	RequireConfirmation(ctx context.Context, id Identity, level string, action Action, returnTo string) error
}

// OnConfirmed registers what kind of action does. Call it before serving requests.
func (s *Service) OnConfirmed(kind string, f ConfirmedFunc) { s.confirmed[kind] = f }

// OnPermissionsLost registers f for users whose permissions shrank, with what is
// left. Call it before serving requests.
func (s *Service) OnPermissionsLost(f func(ctx context.Context, user core.Ref, remaining permission.Set)) {
	s.lost = append(s.lost, f)
}

// OnEnd registers f, which says whether something acts for a user after their last login
// ended. Their permissions are then still read from the provider. Call it before serving
// requests.
func (s *Service) OnEnd(f func(ctx context.Context, userID uuid.UUID) (bool, error)) { s.keeps = f }

// Permissions returns what a user may do as last read from the provider.
func (s *Service) Permissions(ctx context.Context, userID uuid.UUID) (permission.Set, error) {
	return s.repo.Permissions(ctx, userID)
}

// flow is one trip to the provider and back, kept for flowTTL.
type flow struct {
	State    string
	Nonce    string
	Verifier string
	ReturnTo string
	Created  time.Time
	App      *app `json:",omitempty"` // set when an app logs in
	// Set when the trip confirms an action of a logged-in user.
	Action  *Action
	LoginID uuid.UUID
	ACR     string
	// ToApp says that ReturnTo is an app, which finishes the confirmation itself.
	ToApp bool
}

func newFlow(returnTo string) flow {
	return flow{State: core.RandomToken(), Nonce: core.RandomToken(), Verifier: oauth2.GenerateVerifier(), ReturnTo: LocalPath(returnTo), Created: time.Now()}
}

func (s *Service) saveFlow(ctx context.Context, f flow) error {
	raw, err := json.Marshal(f)
	if err != nil {
		return err
	}
	return s.cache.Set(ctx, "authflow:"+f.State, string(raw), flowTTL)
}

// takeFlow returns the flow of state and deletes it, so it works once.
func (s *Service) takeFlow(ctx context.Context, state string) (f flow, ok bool) {
	raw, err := s.cache.Get(ctx, "authflow:"+state)
	if err != nil || s.cache.Delete(ctx, "authflow:"+state) != nil {
		return f, false
	}
	return f, json.Unmarshal([]byte(raw), &f) == nil
}

// LocalPath returns path when it is a path on this site, and "/" otherwise, so a
// login link cannot send the user to another site.
func LocalPath(path string) string {
	u, err := url.Parse(path)
	if err != nil || u.IsAbs() || u.Host != "" || !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") || strings.ContainsAny(path, "\\\r\n\t") {
		return "/"
	}
	return path
}

func withQuery(path, key, value string) string {
	u, err := url.Parse(path)
	if err != nil {
		return "/"
	}
	q := u.Query()
	q.Set(key, value)
	u.RawQuery = q.Encode()
	return u.String()
}

// StartLogin returns the provider's login address and the state that the browser
// must bring back in a cookie.
func (s *Service) StartLogin(ctx context.Context, returnTo string) (address, state string, err error) {
	return s.start(ctx, newFlow(returnTo))
}

func (s *Service) start(ctx context.Context, f flow) (address, state string, err error) {
	if address, err = s.provider.loginURL(ctx, f); err != nil {
		log.Errorw("Login provider unavailable", "error", err)
		return "", "", errProvider
	}
	return address, f.State, s.saveFlow(ctx, f)
}

// RequireConfirmation returns the 403 "confirmation_required" that sends the user to
// the provider, bound to this login and action.
func (s *Service) RequireConfirmation(ctx context.Context, id Identity, level string, action Action, returnTo string) error {
	f := newFlow(returnTo)
	f.Action, f.LoginID, f.ACR = &action, id.LoginID, s.config.ACRBasic
	if id.App {
		if !AppRedirect(returnTo) {
			return core.NewError(fiber.StatusBadRequest, "bad_return_to", "return_to harus alamat aplikasi")
		}
		f.ReturnTo, f.ToApp = returnTo, true
	}
	if level == approval.ConfirmMFA {
		f.ACR = s.config.ACRMFA
	}
	address, err := s.provider.confirmURL(ctx, f, f.ACR)
	if err != nil {
		log.Errorw("Login provider unavailable", "error", err)
		return errProvider
	}
	if err := s.saveFlow(ctx, f); err != nil {
		return err
	}
	e := core.NewError(fiber.StatusForbidden, "confirmation_required", "Verifikasi dirimu dulu untuk melanjutkan")
	e.Data = map[string]string{"confirmation_url": address}
	return e
}

// Callback is the browser coming back from the provider.
type Callback struct {
	State, Code, Error string
	StateCookie        string // from StartLogin
	LoginToken         string // the current login, for a confirmation
}

// Finish completes a login or a confirmation. It returns the path, or the address of
// an app, to send the browser to and, after a login, the token for its cookie. Failures are part of the
// path, because the browser is navigating.
func (s *Service) Finish(ctx context.Context, cb Callback) (path, token string) {
	f, ok := s.takeFlow(ctx, cb.State)
	if !ok {
		return "/masuk?error=login_expired", ""
	}
	if f.Action != nil {
		code, appCode := "ok", ""
		var err error
		if f.ToApp {
			appCode, err = s.finishAppConfirmation(ctx, f, cb)
		} else {
			err = s.finishConfirmation(ctx, f, cb)
		}
		if err != nil {
			if code = core.ErrorCode(err); code == "" {
				log.Errorw("Confirmed action failed", "request_id", core.RequestInfoFrom(ctx).RequestID, "error", err)
				code = "confirmation_failed"
			}
		}
		if err == nil && f.ToApp {
			return withQuery(f.ReturnTo, "confirmation_code", appCode), ""
		}
		return withQuery(f.ReturnTo, "confirmation", code), ""
	}
	login, code := s.finishLogin(ctx, f, cb)
	if code == "" {
		var err error
		if f.App != nil {
			var appCode string
			if appCode, err = s.saveCode(ctx, "login", appLogin{*login, f.App.Challenge}); err == nil {
				return f.App.back("code", appCode), ""
			}
		} else if token, err = s.saveLogin(ctx, login); err == nil {
			return f.ReturnTo, token
		}
		log.Errorw("Saving the login failed", "error", err)
		code = "login_failed"
	}
	if f.App != nil {
		return f.App.back("error", code), ""
	}
	return "/masuk?error=" + code, ""
}

// finishLogin checks the callback of a login and returns the login, not stored yet, or
// the code of what went wrong.
func (s *Service) finishLogin(ctx context.Context, f flow, cb Callback) (*repository.Login, string) {
	// Without the cookie, someone could make a victim's browser finish a login that
	// the attacker started.
	if cb.StateCookie != f.State {
		return nil, "login_expired"
	}
	if cb.Error != "" {
		if cb.Error == "access_denied" {
			return nil, "login_cancelled"
		}
		log.Warnw("Login provider returned an error", "error", cb.Error)
		return nil, "login_failed"
	}
	t, claims, err := s.provider.exchange(ctx, cb.Code, f)
	if err == nil && claims.Sub == "" {
		err = errors.New("id token without sub")
	}
	var perms permission.Set
	var expiry time.Time
	if err == nil {
		perms, expiry, err = s.provider.permissions(ctx, t.AccessToken, claims.Sub)
	}
	if err != nil {
		log.Errorw("Login failed", "request_id", core.RequestInfoFrom(ctx).RequestID, "error", err)
		s.audit.Record(ctx, audit.Entry{Action: "auth.login", Outcome: audit.Failed})
		return nil, "login_failed"
	}
	name := claims.Name
	for _, other := range []string{claims.Username, claims.Email, claims.Sub} {
		if name == "" {
			name = other
		}
	}
	if len(perms) == 0 {
		s.audit.Record(ctx, audit.Entry{Action: "auth.login", Outcome: audit.Denied, Details: map[string]any{"name": name, "email": claims.Email}})
		return nil, "no_access"
	}

	now := time.Now()
	user := repository.User{ID: core.NewID(), Sub: claims.Sub, Name: name, Email: claims.Email, CreatedAt: now, LastLoginAt: now}
	if err := s.repo.SaveUser(ctx, &user); err != nil {
		log.Errorw("Saving the user failed", "error", err)
		return nil, "login_failed"
	}
	login := &repository.Login{ID: core.NewID(), UserID: user.ID, User: user, Name: "Browser", Permissions: perms,
		CheckedAt: now, CreatedAt: now, ExpiresAt: now.Add(s.config.LoginMaxTime)}
	if t.RefreshToken != "" {
		login.RefreshToken = s.vault.Seal("refresh "+login.ID.String(), []byte(t.RefreshToken))
	} else {
		// The permissions cannot be checked again, so they last as long as the token.
		log.Warn("The login provider gave no refresh token; logins end when their access token does")
		login.ExpiresAt = expiry
	}
	if f.App != nil {
		login.App, login.Name = true, f.App.Name
	}
	return login, ""
}

// saveLogin stores the login and returns its token, which only its owner will know.
func (s *Service) saveLogin(ctx context.Context, login *repository.Login) (string, error) {
	token := core.RandomToken()
	login.TokenHash = core.HashToken(token)
	if err := s.repo.CreateLogin(ctx, login); err != nil {
		return "", err
	}
	s.audit.Record(ctx, audit.Entry{Action: "auth.login", Actor: core.Ref{ID: login.UserID, Name: login.User.Name}, Details: map[string]any{"device": login.Name}})
	return token, nil
}

func (s *Service) finishConfirmation(ctx context.Context, f flow, cb Callback) error {
	login, err := s.findLogin(ctx, cb.LoginToken)
	if err != nil || login.ID != f.LoginID {
		return errConfirmationExpired
	}
	proof, err := s.verify(ctx, f, cb, login)
	if err != nil {
		return err
	}
	id := identity(login)
	return s.confirmed[f.Action.Kind](core.WithActor(ctx, id.User), id, *f.Action, proof)
}

// verify checks that the user of login just verified themselves as f asked.
func (s *Service) verify(ctx context.Context, f flow, cb Callback, login *repository.Login) (proof approval.Confirmation, err error) {
	if cb.Error != "" {
		// Logto and others answer unmet_authentication_requirements when the user
		// cannot reach the level.
		if cb.Error == "access_denied" {
			return proof, core.Conflict("confirmation_cancelled", "Verifikasi dibatalkan")
		}
		log.Warnw("Login provider refused the confirmation", "error", cb.Error)
		return proof, core.Conflict("confirmation_unsupported", "Penyedia login tidak bisa memverifikasi dengan cara ini")
	}
	_, claims, err := s.provider.exchange(ctx, cb.Code, f)
	switch {
	case errors.Is(err, errRefused):
		return proof, core.Conflict("confirmation_failed", "Verifikasi gagal")
	case err != nil:
		log.Errorw("Login provider unavailable", "error", err)
		return proof, errProvider
	case claims.Sub != login.User.Sub:
		return proof, core.Conflict("confirmation_failed", "Verifikasi dari akun lain")
	case claims.ACR == "":
		return proof, core.Conflict("confirmation_unsupported", "Penyedia login tidak menyebut tingkat verifikasinya")
	case !strongEnough(claims.ACR, f.ACR, s.config.ACRBasic, s.config.ACRMFA):
		return proof, core.Conflict("confirmation_failed", "Verifikasi kurang kuat")
	case claims.AuthTime == 0 || time.Unix(claims.AuthTime, 0).Before(f.Created.Add(-clockSkew)):
		return proof, core.Conflict("confirmation_failed", "Verifikasi sudah lama")
	}
	return approval.Confirmation{ACR: claims.ACR, AMR: claims.AMR, AuthTime: time.Unix(claims.AuthTime, 0)}, nil
}

func (s *Service) findLogin(ctx context.Context, token string) (*repository.Login, error) {
	if token == "" {
		return nil, errUnauthenticated
	}
	login, err := s.repo.FindLogin(ctx, core.HashToken(token))
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, errUnauthenticated
	}
	return login, err
}

func identity(login *repository.Login) Identity {
	return Identity{LoginID: login.ID, App: login.App, User: core.Ref{ID: login.UserID, Name: login.User.Name}, Email: login.User.Email, Permissions: login.Permissions}
}

// Identify returns the user of a login token, or a 401 APIError.
func (s *Service) Identify(ctx context.Context, token string) (Identity, error) {
	login, err := s.findLogin(ctx, token)
	if err != nil {
		return Identity{}, err
	}
	return identity(login), nil
}

// Logout ends the login and returns where to end the provider's session ("": nowhere).
func (s *Service) Logout(ctx context.Context, token string) (string, error) {
	login, err := s.findLogin(ctx, token)
	if err != nil {
		return "", err
	}
	return s.provider.logoutURL(ctx, s.config.PublicURL+"/masuk"), s.end(ctx, login)
}

// end ends a login that a person gave up.
func (s *Service) end(ctx context.Context, login *repository.Login) error {
	if err := s.retire(ctx, login); err != nil {
		return err
	}
	s.audit.Record(ctx, audit.Entry{Action: "auth.logout", Details: map[string]any{"device": login.Name}})
	return nil
}

// needed reports whether login is the last one of a user for whom something still acts.
func (s *Service) needed(ctx context.Context, login *repository.Login) (bool, error) {
	if login.RefreshToken == nil || s.keeps == nil {
		return false, nil
	}
	others, err := s.repo.OtherLogins(ctx, login)
	if err != nil || others {
		return false, err
	}
	return s.keeps(ctx, login.UserID)
}

// retire takes a login away from its device: it goes on in the background when it is
// needed there, and else gives up its access at the provider.
func (s *Service) retire(ctx context.Context, login *repository.Login) error {
	needed, err := s.needed(ctx, login)
	if err != nil {
		return err
	}
	if needed {
		return s.repo.ToBackground(ctx, login.ID, core.HashToken(core.RandomToken()))
	}
	return s.drop(ctx, login)
}

// drop deletes a login and gives up its access at the provider.
func (s *Service) drop(ctx context.Context, login *repository.Login) error {
	if err := s.repo.DeleteLogin(ctx, login.ID); err != nil {
		return err
	}
	if login.RefreshToken != nil {
		refresh, err := s.vault.Open("refresh "+login.ID.String(), login.RefreshToken)
		if err == nil {
			err = s.provider.revoke(ctx, string(refresh))
		}
		if err != nil {
			log.Warnw("Revoking the refresh token failed", "error", err)
		}
	}
	return nil
}

// StartChecks reads the permissions of every login again once they are CheckEvery old,
// give or take a quarter.
func (s *Service) StartChecks(ctx context.Context) {
	core.Background.Go("Permission checks failed", func() {
		ticker := time.NewTicker(min(time.Minute, s.config.CheckEvery/4))
		defer ticker.Stop()
		for {
			s.checkAll(ctx)
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	})
}

func (s *Service) checkAll(ctx context.Context) {
	expired, err := s.repo.ExpiredLogins(ctx)
	for i := range expired {
		err = errors.Join(err, s.retire(ctx, &expired[i]))
	}
	if err != nil && ctx.Err() == nil {
		log.Errorw("Ending expired logins failed", "error", err)
	}
	logins, err := s.repo.LoginsToCheck(ctx, time.Now().Add(-s.config.CheckEvery))
	if err != nil {
		if ctx.Err() == nil {
			log.Errorw("Listing logins to check failed", "error", err)
		}
		return
	}
	for i := range logins {
		if ctx.Err() != nil {
			return
		}
		// Once sent, a rotated refresh token must be stored, also during shutdown.
		ctx := context.WithoutCancel(ctx)
		if logins[i].Background {
			if needed, err := s.needed(ctx, &logins[i]); err == nil && !needed {
				if err := s.drop(ctx, &logins[i]); err != nil {
					log.Warnw("Ending a background login failed", "error", err)
				}
				continue
			}
		}
		if err := s.check(ctx, &logins[i]); err != nil {
			log.Warnw("Permission check failed, keeping the last known permissions", "error", err)
		}
	}
}

// check refreshes one login. A provider that does not answer changes nothing; one
// that refuses, or gives no permission any more, ends the login.
func (s *Service) check(ctx context.Context, login *repository.Login) error {
	label := "refresh " + login.ID.String()
	refresh, err := s.vault.Open(label, login.RefreshToken)
	if err != nil {
		return err
	}
	before, perms := login.Permissions, permission.Set{}
	t, err := s.provider.refresh(ctx, string(refresh))
	if err != nil && !errors.Is(err, errRefused) {
		return err
	}
	if err == nil {
		if t.RefreshToken != "" {
			login.RefreshToken = s.vault.Seal(label, []byte(t.RefreshToken))
		}
		var checkErr error
		if perms, _, checkErr = s.provider.permissions(ctx, t.AccessToken, login.User.Sub); checkErr != nil {
			// Keep the rotated refresh token and try again on the next round.
			return errors.Join(checkErr, s.repo.UpdateLogin(ctx, login))
		}
	}
	user := core.Ref{ID: login.UserID, Name: login.User.Name}
	if len(perms) == 0 {
		if err := s.repo.DeleteLogin(ctx, login.ID); err != nil {
			return err
		}
		s.audit.Record(ctx, audit.Entry{Action: "auth.access_revoked", Actor: user})
	} else {
		login.Permissions, login.CheckedAt = perms, time.Now()
		if err := s.repo.UpdateLogin(ctx, login); err != nil {
			return err
		}
	}
	for _, p := range before {
		if !perms.Has(p) {
			for _, f := range s.lost {
				f(ctx, user, perms)
			}
			break
		}
	}
	return nil
}
