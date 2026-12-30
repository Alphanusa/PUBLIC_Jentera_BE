package common

import (
	"strings"
	"testing"
)

func TestNewMailer(t *testing.T) {
	saved := ENV
	t.Cleanup(func() { ENV = saved })
	ENV.EMAIL_VERIFY_TOKEN_HOURS, ENV.PASSWORD_RESET_TOKEN_MINUTES = 72, 60
	ENV.SMTP_HOST, ENV.SMTP_PORT, ENV.SMTP_TLS, ENV.SMTP_USERNAME, ENV.SMTP_PASSWORD = "smtp.example.com", "587", "", "", ""

	for _, tc := range []struct {
		name, appEnv, provider, from, frontend string
		want                                   string // "smtp", "log", "none", "error", or "error: <message start>"
	}{
		{"production none without FRONTEND_URL", "production", "none", "", "", "none"},
		{"development none", "development", "none", "", "http://localhost:5173", "none"},
		{"development log", "development", "log", "", "http://localhost:5173", "log"},
		{"production log", "production", "log", "", "https://app.example.com", "error"},
		{"production defaults", "production", "log", "", "", "error: MAIL_PROVIDER=log"},
		{"production smtp", "production", "smtp", "noreply@example.com", "https://app.example.com/portal/", "smtp"},
		{"smtp without from", "development", "smtp", "", "", "error: MAIL_PROVIDER=smtp needs"},
		{"resend, removed", "production", "resend", "noreply@example.com", "https://app.example.com", "error: MAIL_PROVIDER=resend was removed"},
		{"unknown provider", "development", "sendmail", "", "", "error"},
		{"without FRONTEND_URL", "development", "log", "", "", "error: FRONTEND_URL is not set"},
		{"relative FRONTEND_URL", "development", "log", "", "app.example.com", "error: FRONTEND_URL must be an absolute URL"},
		{"FRONTEND_URL with a query", "development", "log", "", "https://app.example.com/?a=b", "error: FRONTEND_URL must not have"},
		{"FRONTEND_URL with a fragment", "development", "log", "", "https://app.example.com/#", "error: FRONTEND_URL must not have"},
		{"http in production", "production", "smtp", "noreply@example.com", "http://app.example.com", "error: FRONTEND_URL must use https"},
	} {
		ENV.APP_ENV, ENV.MAIL_PROVIDER, ENV.MAIL_FROM, ENV.FRONTEND_URL = tc.appEnv, tc.provider, tc.from, tc.frontend
		m, err := NewMailer()
		got := "error"
		switch m.(type) {
		case *SMTPMailer:
			got = "smtp"
		case LogMailer:
			got = "log"
		case NoMailer:
			got = "none"
		}
		want, message, _ := strings.Cut(tc.want, ": ")
		if got != want || (got == "error") != (err != nil) || (err != nil && !strings.HasPrefix(err.Error(), message)) {
			t.Errorf("%s: got %s (err %v), want %s", tc.name, got, err, tc.want)
		}
	}

	ENV.APP_ENV, ENV.MAIL_PROVIDER, ENV.FRONTEND_URL = "development", "log", "http://localhost:5173"
	for name, set := range map[string]func(){
		"EMAIL_VERIFY_TOKEN_HOURS":     func() { ENV.EMAIL_VERIFY_TOKEN_HOURS, ENV.PASSWORD_RESET_TOKEN_MINUTES = 0, 60 },
		"PASSWORD_RESET_TOKEN_MINUTES": func() { ENV.EMAIL_VERIFY_TOKEN_HOURS, ENV.PASSWORD_RESET_TOKEN_MINUTES = 72, -1 },
	} {
		set()
		if _, err := NewMailer(); err == nil || !strings.HasPrefix(err.Error(), name+" must be more than 0") {
			t.Errorf("%s not positive: err %v, want a refusal naming it", name, err)
		}
	}
}

func TestNoMailerRefusesToSend(t *testing.T) {
	if err := (NoMailer{}).Send(t.Context(), Mail{To: "budi@example.com"}); err == nil {
		t.Error("NoMailer.Send returned nil, want an error")
	}
}
