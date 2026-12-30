package service

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"regexp"
	"time"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/approval"
	repository "github.com/alphanusa/public_jentera_be/internal/modules/auth/repository"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
)

// codeTTL is how long an app has to pick up what the browser brings back.
const codeTTL = time.Minute

var errInvalidCode = core.NewError(fiber.StatusBadRequest, "invalid_code", "Kode salah atau sudah kedaluwarsa")

// app is the application that started a trip to the provider.
type app struct {
	RedirectURI, Challenge, State, Name string
}

var loopback = regexp.MustCompile(`^http://127\.0\.0\.1:[0-9]{1,5}/auth$`)

// AppRedirect reports whether the browser may be sent to uri with a code: only to an
// app on the same device.
func AppRedirect(uri string) bool { return uri == "jentera://auth" || loopback.MatchString(uri) }

// AppLogin is an app asking for a login.
type AppLogin struct {
	RedirectURI   string `query:"redirect_uri"`
	CodeChallenge string `query:"code_challenge" validate:"required,len=43"`
	State         string `query:"state" validate:"required,min=16,max=200"`
	Name          string `query:"name" validate:"required,max=100"`
}

// StartAppLogin is StartLogin for an app.
func (s *Service) StartAppLogin(ctx context.Context, in AppLogin) (address, state string, err error) {
	f := newFlow("/")
	f.App = &app{in.RedirectURI, in.CodeChallenge, in.State, in.Name}
	return s.start(ctx, f)
}

func (a *app) back(key, value string) string {
	return withQuery(withQuery(a.RedirectURI, key, value), "state", a.State)
}

// saveCode keeps v for the app and returns the code that gets it once.
func (s *Service) saveCode(ctx context.Context, kind string, v any) (string, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	code := core.RandomToken()
	return code, s.cache.Set(ctx, "authcode:"+kind+":"+code, string(raw), codeTTL)
}

func (s *Service) takeCode(ctx context.Context, kind, code string, v any) error {
	key := "authcode:" + kind + ":" + code
	raw, err := s.cache.Get(ctx, key)
	if err != nil || s.cache.Delete(ctx, key) != nil || json.Unmarshal([]byte(raw), v) != nil {
		return errInvalidCode
	}
	return nil
}

// appLogin waits for the app that owns it. The login is stored only when the app comes.
type appLogin struct {
	Login     repository.Login
	Challenge string
}

// AppToken trades the code of an app login for its token.
func (s *Service) AppToken(ctx context.Context, code, verifier string) (token string, expires time.Time, err error) {
	var waiting appLogin
	if err := s.takeCode(ctx, "login", code, &waiting); err != nil {
		return "", expires, err
	}
	sum := sha256.Sum256([]byte(verifier))
	if subtle.ConstantTimeCompare([]byte(base64.RawURLEncoding.EncodeToString(sum[:])), []byte(waiting.Challenge)) != 1 {
		return "", expires, errInvalidCode
	}
	token, err = s.saveLogin(ctx, &waiting.Login)
	return token, waiting.Login.ExpiresAt, err
}

// confirmed waits for the app whose login asked for it.
type confirmed struct {
	LoginID uuid.UUID
	Action  Action
	Proof   approval.Confirmation
}

// finishAppConfirmation checks what the provider said and leaves the action to the app:
// the browser does not have the app's login, so it cannot prove who is there.
func (s *Service) finishAppConfirmation(ctx context.Context, f flow, cb Callback) (code string, err error) {
	login, err := s.repo.FindLoginByID(ctx, f.LoginID)
	if err != nil {
		return "", errConfirmationExpired
	}
	proof, err := s.verify(ctx, f, cb, login)
	if err != nil {
		return "", err
	}
	return s.saveCode(ctx, "confirm", confirmed{f.LoginID, *f.Action, proof})
}

// ConfirmApp carries out the action that the login id verified itself for.
func (s *Service) ConfirmApp(ctx context.Context, id Identity, code string) error {
	var c confirmed
	if err := s.takeCode(ctx, "confirm", code, &c); err != nil {
		return err
	}
	if c.LoginID != id.LoginID {
		return errInvalidCode
	}
	return s.confirmed[c.Action.Kind](ctx, id, c.Action, c.Proof)
}

// Login is one device of a user as the API shows it.
type Login struct {
	ID        uuid.UUID `json:"id"`
	Name      string    `json:"name"`
	App       bool      `json:"app"`
	Current   bool      `json:"current"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

// Logins lists where the user of id is logged in, newest first.
func (s *Service) Logins(ctx context.Context, id Identity) ([]Login, error) {
	rows, err := s.repo.Logins(ctx, id.User.ID)
	list := make([]Login, len(rows))
	for i, row := range rows {
		list[i] = Login{row.ID, row.Name, row.App, row.ID == id.LoginID, row.CreatedAt, row.ExpiresAt}
	}
	return list, err
}

// EndLogin logs one device of the user of id out.
func (s *Service) EndLogin(ctx context.Context, id Identity, loginID uuid.UUID) error {
	login, err := s.repo.FindLoginByID(ctx, loginID)
	if err != nil {
		return err
	}
	if login.UserID != id.User.ID {
		return core.ErrNotFound
	}
	return s.end(ctx, login)
}
