package service

import (
	"context"
	"errors"
	"fmt"
	"html"
	"runtime/debug"
	"strings"
	"time"
	"unicode/utf8"

	"template/internal/common"
	"template/internal/common/types"
	authrepo "template/internal/modules/auth/repository"
	userrepo "template/internal/modules/user/repository"

	"github.com/gofiber/fiber/v3/log"
	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"
)

var (
	// ErrEmailNotVerified is returned by Login when the password is right but the
	// user has not confirmed their email address yet.
	ErrEmailNotVerified = errors.New("email not verified")
	// ErrInvalidToken is returned for the token of an email link that is unknown,
	// used, expired, or replaced by a newer one.
	ErrInvalidToken = authrepo.ErrInvalidToken
)

// TokenRepository stores the tokens of the links sent by email.
// *authrepo.Repository satisfies it.
type TokenRepository interface {
	CreateEmailToken(ctx context.Context, token *authrepo.EmailToken, wait time.Duration) (bool, error)
	VerifyEmail(ctx context.Context, tokenHash string, now time.Time) (uuid.UUID, error)
	ResetPassword(ctx context.Context, tokenHash, passwordHash string, now time.Time) (uuid.UUID, error)
	ChangeEmail(ctx context.Context, tokenHash string, now time.Time) (authrepo.EmailChange, error)
	DeleteSpentEmailTokens(ctx context.Context, wait time.Duration) (int64, error)
}

// backgroundTimeout bounds the work that runs after the request was answered.
const backgroundTimeout = 30 * time.Second

// linkInterval is the least time between two links of the same kind to one user;
// a request within it sends nothing (and still answers 202).
const linkInterval = 60 * time.Second

// The texts of the emails. Derived projects change the wording here.

// The verification email warns about sign-ups the recipient did not make: with
// AUTH_ALLOW_REGISTER=true anyone can register an address with their own password,
// and opening the link would let that password in.
func verifyEmailMessage(user *userrepo.User, link string, ttl time.Duration) common.Mail {
	return linkMail(user, "Confirm your email address",
		"Confirm your email address to start using your account:", "Confirm email address", link, ttl,
		"If you did not sign up and nobody invited you, do not open the link and ignore this email.")
}

func resetPasswordMessage(user *userrepo.User, link string, ttl time.Duration) common.Mail {
	return linkMail(user, "Reset your password",
		"Someone asked to reset the password of your account. Choose a new password here:", "Reset password", link, ttl,
		"If you did not ask for a new password, ignore this email; your password stays as it is.")
}

// confirmEmailMessage goes to the new address of an email change (user carries
// that address).
func confirmEmailMessage(user *userrepo.User, link string, ttl time.Duration) common.Mail {
	return linkMail(user, "Confirm your new email address",
		"Confirm this address to make it the email of your account:", "Confirm email address", link, ttl,
		"If you did not ask for this, ignore this email; nothing changes.")
}

// emailChangeNotice goes to the current address when a change to newEmail is
// asked for. It names the new address masked, so whoever reads the old mailbox
// does not learn it.
func emailChangeNotice(user *userrepo.User, newEmail string) common.Mail {
	what := fmt.Sprintf("A change of the email address of your account to %s was requested. "+
		"It takes effect when the link sent to that address is opened.", maskEmail(newEmail))
	advice := "If this was not you, change your password and remove the devices you do not recognize."
	esc := html.EscapeString
	return common.Mail{
		To:      user.Email,
		Subject: "Your email address is being changed",
		Text:    fmt.Sprintf("Hello %s,\n\n%s\n\n%s\n", user.Name, what, advice),
		HTML:    fmt.Sprintf(`<p>Hello %s,</p><p>%s</p><p>%s</p>`, esc(user.Name), esc(what), esc(advice)),
	}
}

// maskEmail keeps the first character and the domain of an address:
// budi@example.com becomes b***@example.com.
func maskEmail(email string) string {
	first, _ := utf8.DecodeRuneInString(email)
	_, domain, _ := strings.Cut(email, "@")
	return string(first) + "***@" + domain
}

// linkMail is an email whose only content is a link: a greeting, intro, the link
// (as a button labelled button in HTML), how long the link works, and what to do
// when the email was not expected (ignore).
func linkMail(user *userrepo.User, subject, intro, button, link string, ttl time.Duration, ignore string) common.Mail {
	footer := fmt.Sprintf("The link works once and expires in %s. %s", lifetime(ttl), ignore)
	esc := html.EscapeString
	return common.Mail{
		To:      user.Email,
		Subject: subject,
		Text:    fmt.Sprintf("Hello %s,\n\n%s\n\n%s\n\n%s\n", user.Name, intro, link, footer),
		HTML: fmt.Sprintf(`<p>Hello %s,</p><p>%s</p><p><a href="%s">%s</a></p><p>%s</p>`,
			esc(user.Name), esc(intro), esc(link), esc(button), esc(footer)),
	}
}

// lifetime writes d as whole hours or minutes: "72 hours", "1 hour", "30 minutes".
func lifetime(d time.Duration) string {
	n, unit := int(d/time.Minute), "minute"
	if d%time.Hour == 0 {
		n, unit = int(d/time.Hour), "hour"
	}
	if n != 1 {
		unit += "s"
	}
	return fmt.Sprintf("%d %s", n, unit)
}

// SendVerification emails the user a link to confirm their address
// (FRONTEND_URL/verify-email?token=...), valid for VerifyTokenTTL; older
// verification links of the user stop working. It returns at once and sends in
// the background, so a slow provider does not hold the request. A failure is only
// logged: the user can ask for a new link (POST /v1/auth/verify-email/resend).
func (s *Service) SendVerification(ctx context.Context, user *userrepo.User) {
	u := *user // the caller keeps using its copy
	background(ctx, "Verification email failed", func(ctx context.Context) error {
		return s.sendVerification(ctx, &u)
	})
}

func (s *Service) sendVerification(ctx context.Context, user *userrepo.User) error {
	link, err := s.newLink(ctx, user, nil, authrepo.PurposeVerify, "/verify-email", s.cfg.VerifyTokenTTL)
	if err != nil || link == "" {
		return err
	}
	return s.mailer.Send(ctx, verifyEmailMessage(user, link, s.cfg.VerifyTokenTTL))
}

// newLink stores a new token for the user and returns the frontend link that
// carries it, or "" when the user got a link of this kind less than linkInterval
// ago. The token has the format of a refresh token: 32 random bytes, of which only
// the SHA-256 is stored. A token with a session (sessionID not nil) is deleted
// when that session ends.
func (s *Service) newLink(ctx context.Context, user *userrepo.User, sessionID *uuid.UUID, purpose, path string, ttl time.Duration) (string, error) {
	token, tokenHash, err := newRefreshToken()
	if err != nil {
		return "", err
	}
	created, err := s.tokens.CreateEmailToken(ctx, &authrepo.EmailToken{
		UserID:    user.ID,
		SessionID: sessionID,
		Purpose:   purpose,
		Email:     user.Email,
		TokenHash: tokenHash,
		ExpiresAt: time.Now().Add(ttl),
	}, linkInterval)
	if err != nil || !created {
		return "", err
	}
	return strings.TrimRight(s.cfg.FrontendURL, "/") + path + "?token=" + token, nil
}

// VerifyEmail marks the email of the token's user verified. The token works once.
func (s *Service) VerifyEmail(ctx context.Context, token string) error {
	userID, err := s.tokens.VerifyEmail(ctx, hashRefreshToken(token), time.Now())
	if err != nil {
		return err
	}
	s.audit.Record(ctx, "auth.email_verified", userID, userID, nil)
	return nil
}

// ResendVerification sends a new verification link when email belongs to a user
// who has not confirmed it yet, and does nothing otherwise. It returns at once and
// works in the background, so the answer tells nobody, not even by its timing,
// whether the account exists or is verified.
func (s *Service) ResendVerification(ctx context.Context, email string) {
	background(ctx, "Resend verification email failed", func(ctx context.Context) error {
		return s.resendVerification(ctx, email)
	})
}

func (s *Service) resendVerification(ctx context.Context, email string) error {
	user, err := s.users.FindByEmail(ctx, email)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if user.EmailVerifiedAt != nil {
		return nil
	}
	return s.sendVerification(ctx, user)
}

// ForgotPassword sends a password reset link (FRONTEND_URL/reset-password?token=...,
// valid for ResetTokenTTL) when email belongs to a user, verified or not, and does
// nothing otherwise. Like ResendVerification it returns at once and works in the
// background, so the answer does not tell whether the account exists.
func (s *Service) ForgotPassword(ctx context.Context, email string) {
	background(ctx, "Password reset email failed", func(ctx context.Context) error {
		return s.forgotPassword(ctx, email)
	})
}

func (s *Service) forgotPassword(ctx context.Context, email string) error {
	user, err := s.users.FindByEmail(ctx, email)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	link, err := s.newLink(ctx, user, nil, authrepo.PurposeReset, "/reset-password", s.cfg.ResetTokenTTL)
	if err != nil || link == "" {
		return err
	}
	return s.mailer.Send(ctx, resetPasswordMessage(user, link, s.cfg.ResetTokenTTL))
}

// ResetPassword sets a new password with the token of a reset link. It also marks
// the email verified, since the link proved the address, and ends every session of
// the user, so none can be refreshed. Like a user's own password change, it does
// not raise the permission version: that would make every client of every user
// refresh, at the will of anyone who can ask for a reset link. Access tokens
// already issued to the user work until they expire (ACCESS_TOKEN_DURATION_MINUTES).
// The token works once.
func (s *Service) ResetPassword(ctx context.Context, token, password string) error {
	hashed, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	userID, err := s.tokens.ResetPassword(ctx, hashRefreshToken(token), string(hashed), time.Now())
	if err != nil {
		return err
	}
	s.audit.Record(ctx, "auth.password_reset", userID, userID, nil)
	return nil
}

// ChangeEmail starts a change of the user's own email to email, asked for from
// the session sessionID: in the background it sends a link to the new address
// (FRONTEND_URL/confirm-email?token=..., valid for VerifyTokenTTL) and a notice to
// the current one. The email only changes when the link is opened (ConfirmEmail),
// and the link stops working when the session ends, so a user who recovers their
// account (password reset, logout of every device, revoking the device) also ends
// a change someone else asked for from a stolen session. Without email
// (MAIL_PROVIDER=none) it changes the email at once, verified, and reports
// changed. The current email is a *common.ValidationError, and an email another
// active user has gorm.ErrDuplicatedKey. Like the other links, a user gets at most
// one per minute; a request within it sends nothing, the notice included.
func (s *Service) ChangeEmail(ctx context.Context, userID, sessionID uuid.UUID, email string) (changed bool, err error) {
	user, err := s.users.FindByID(ctx, userID)
	if err != nil {
		return false, err
	}
	email = userrepo.NormalizeEmail(email)
	if email == userrepo.NormalizeEmail(user.Email) {
		return false, &common.ValidationError{Errors: []types.FieldError{{Field: "email", Rule: "not_current"}}}
	}
	// The address differs from the user's, so a user found with it is another one.
	if _, err := s.users.FindByEmail(ctx, email); !errors.Is(err, gorm.ErrRecordNotFound) {
		if err == nil {
			return false, gorm.ErrDuplicatedKey
		}
		return false, err
	}
	emails := map[string]any{"old_email": user.Email, "new_email": email}
	if s.cfg.NoMail {
		// Like every address without email, the new one counts as verified. Saving
		// it as a new email also drops the links sent before the switch to none.
		now := time.Now()
		user.Email, user.EmailVerifiedAt = email, &now
		if err := s.users.UpdateNewEmail(ctx, user, "email", "email_verified_at"); err != nil {
			return false, err
		}
		s.audit.Record(ctx, "auth.email_changed", userID, userID, emails)
		return true, nil
	}
	s.audit.Record(ctx, "auth.email_change_requested", userID, userID, emails)
	background(ctx, "Email change emails failed", func(ctx context.Context) error {
		return s.sendEmailChange(ctx, user, sessionID, email)
	})
	return false, nil
}

// sendEmailChange sends the link of an email change to email, tied to the session
// that asked for it, and the notice to the user's current address. When no link is
// stored (the user got one less than linkInterval ago, the session has ended
// meanwhile, or storing it failed), nothing is sent, the notice included. Once the
// link is stored, a failed send of it does not hold back the notice.
func (s *Service) sendEmailChange(ctx context.Context, user *userrepo.User, sessionID uuid.UUID, email string) error {
	to := *user
	to.Email = email
	link, err := s.newLink(ctx, &to, &sessionID, authrepo.PurposeChangeEmail, "/confirm-email", s.cfg.VerifyTokenTTL)
	if err != nil || link == "" {
		return err
	}
	return errors.Join(
		s.mailer.Send(ctx, confirmEmailMessage(&to, link, s.cfg.VerifyTokenTTL)),
		s.mailer.Send(ctx, emailChangeNotice(user, email)),
	)
}

// ConfirmEmail makes the address of an email change link the user's email,
// verified, and ends the user's other links; sessions keep working. The token
// works once. When another user took the address meanwhile it returns
// gorm.ErrDuplicatedKey, and the token stays unused.
func (s *Service) ConfirmEmail(ctx context.Context, token string) error {
	change, err := s.tokens.ChangeEmail(ctx, hashRefreshToken(token), time.Now())
	if err != nil {
		return err
	}
	s.audit.Record(ctx, "auth.email_changed", change.UserID, change.UserID, map[string]any{"old_email": change.OldEmail, "new_email": change.NewEmail})
	return nil
}

// background runs work after the request has been answered, without the
// request's deadline but with its own (backgroundTimeout). Unlike common.Detach,
// the limit holds even when no request timeout is configured. A failure is logged,
// and so is a panic, which would otherwise end the process. At shutdown cmd/api
// waits for the work (common.Background) before it closes the database.
func background(ctx context.Context, what string, work func(context.Context) error) {
	common.Background.Go(what, func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), backgroundTimeout)
		defer cancel()
		defer func() {
			if p := recover(); p != nil {
				log.Errorw(what, "panic", fmt.Sprint(p), "stack", string(debug.Stack()))
			}
		}()
		if err := work(ctx); err != nil {
			log.Errorw(what, "error", err)
		}
	})
}
