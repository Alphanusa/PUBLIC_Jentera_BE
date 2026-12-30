package common

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3/log"
)

// Mail is one email to one recipient. Text and HTML hold the same message; the
// recipient's mail client shows the one it supports.
type Mail struct {
	To      string
	Subject string
	Text    string
	HTML    string
}

// Mailer sends emails. NewMailer returns the one MAIL_PROVIDER selects.
type Mailer interface {
	Send(ctx context.Context, mail Mail) error
}

// mailSendTimeout bounds how long one send can take when the provider does not answer.
const mailSendTimeout = 10 * time.Second

// NewMailer returns the sender MAIL_PROVIDER selects: "smtp" sends through an SMTP
// server (see NewSMTPMailer), "log" writes each email to the log and sends
// nothing, and "none" runs the API without email (see NoMailer). It returns an
// error, and the API refuses to start, when the settings cannot deliver mail: an
// unknown provider, SMTP settings that NewSMTPMailer refuses, the log sender (the
// default) outside development, or link settings that checkLinkSettings refuses.
func NewMailer() (Mailer, error) {
	var mailer Mailer
	switch ENV.MAIL_PROVIDER {
	case "none":
		// No links are sent, so FRONTEND_URL and the link lifetimes are not needed.
		return NoMailer{}, nil
	case "resend":
		// Removed in favour of SMTP; Resend has an SMTP server, so say how to switch.
		return nil, errors.New("MAIL_PROVIDER=resend was removed; send through Resend's SMTP server instead: MAIL_PROVIDER=smtp, SMTP_HOST=smtp.resend.com, SMTP_PORT=465, SMTP_USERNAME=resend, SMTP_PASSWORD=<your Resend API key>")
	case "smtp":
		m, err := NewSMTPMailer(ENV.SMTP_HOST, ENV.SMTP_PORT, ENV.SMTP_TLS, ENV.SMTP_USERNAME, ENV.SMTP_PASSWORD, ENV.MAIL_FROM)
		if err != nil {
			return nil, err
		}
		if m.SendsPasswordInClear() {
			log.Warnw("SMTP_TLS=none: the SMTP password crosses the network unencrypted; use it only on a private network", "host", ENV.SMTP_HOST)
		}
		mailer = m
	case "log":
		if !IsDevelopment() {
			return nil, errors.New("MAIL_PROVIDER=log sends no email and needs APP_ENV=development; set MAIL_PROVIDER=smtp with SMTP_HOST and MAIL_FROM, or MAIL_PROVIDER=none to run without email")
		}
		mailer = LogMailer{}
	default:
		return nil, fmt.Errorf("MAIL_PROVIDER must be smtp, log, or none (got %q)", ENV.MAIL_PROVIDER)
	}
	// Checked after the provider, so an unconfigured deployment first learns that
	// it needs a provider.
	if err := checkLinkSettings(); err != nil {
		return nil, err
	}
	return mailer, nil
}

// checkLinkSettings refuses settings that would make the links in emails useless:
// a FRONTEND_URL that is not an absolute http(s) URL, has a query or fragment (the
// links append /verify-email?token=...), or is not https outside development, and
// link lifetimes that are not positive.
func checkLinkSettings() error {
	frontend := ENV.FRONTEND_URL
	u, err := url.Parse(frontend)
	switch {
	case frontend == "":
		return errors.New("FRONTEND_URL is not set; the links in verification and password reset emails point to it")
	case err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "":
		return fmt.Errorf("FRONTEND_URL must be an absolute URL such as https://app.example.com (got %q)", frontend)
	case strings.ContainsAny(frontend, "?#"):
		return fmt.Errorf("FRONTEND_URL must not have a query or fragment; the links add their own (got %q)", frontend)
	case u.Scheme != "https" && !IsDevelopment():
		return fmt.Errorf("FRONTEND_URL must use https outside development (got %q)", frontend)
	case ENV.EMAIL_VERIFY_TOKEN_HOURS <= 0:
		return fmt.Errorf("EMAIL_VERIFY_TOKEN_HOURS must be more than 0 (got %d)", ENV.EMAIL_VERIFY_TOKEN_HOURS)
	case ENV.PASSWORD_RESET_TOKEN_MINUTES <= 0:
		return fmt.Errorf("PASSWORD_RESET_TOKEN_MINUTES must be more than 0 (got %d)", ENV.PASSWORD_RESET_TOKEN_MINUTES)
	}
	return nil
}

// LogMailer writes each email, link included, to the log as one line instead of
// sending it, so a developer (or the E2E test) can open the link. NewMailer only
// returns it in development.
type LogMailer struct{}

func (LogMailer) Send(_ context.Context, mail Mail) error {
	log.Infow("Email not sent (MAIL_PROVIDER=log)", "to", mail.To, "subject", mail.Subject, "text", mail.Text)
	return nil
}

// NoMailer is the sender of MAIL_PROVIDER=none, where the API runs without email:
// addresses count as verified at once and the routes that work through emailed
// links are not registered, so nothing should send. Send refuses, so a send that
// slipped through is logged as a failure instead of passing for delivered.
type NoMailer struct{}

func (NoMailer) Send(context.Context, Mail) error {
	return errors.New("MAIL_PROVIDER=none: no email is sent")
}
