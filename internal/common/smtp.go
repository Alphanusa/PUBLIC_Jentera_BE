package common

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net"
	netmail "net/mail"
	"net/smtp"
	"net/textproto"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

// SMTPMailer sends emails through an SMTP server: Stalwart, Postfix, Amazon SES,
// Resend, or any other. It opens one connection per email.
type SMTPMailer struct {
	host     string
	addr     string // host:port
	mode     string // "tls", "starttls", or "none"
	username string
	password string
	from     *netmail.Address
	// rootCAs is the pool the server certificate is verified against; nil means the
	// system pool (SSL_CERT_FILE adds a private CA). Tests set their own.
	rootCAs *x509.CertPool
}

// smtpTLSMode resolves SMTP_TLS: empty picks implicit TLS on port 465 and
// STARTTLS on any other port; "tls", "starttls", and "none" force a mode.
func smtpTLSMode(setting, port string) (string, error) {
	switch setting {
	case "":
		if port == "465" {
			return "tls", nil
		}
		return "starttls", nil
	case "tls", "starttls", "none":
		return setting, nil
	}
	return "", fmt.Errorf("SMTP_TLS must be empty, tls, starttls, or none (got %q)", setting)
}

// NewSMTPMailer returns a sender for the SMTP server at host:port. tlsSetting is
// SMTP_TLS (see smtpTLSMode). username and password are both set to log in, or
// both empty for a server that relays without login. from is the sender
// ("Name <noreply@example.com>").
func NewSMTPMailer(host, port, tlsSetting, username, password, from string) (*SMTPMailer, error) {
	if host == "" || from == "" {
		return nil, errors.New("MAIL_PROVIDER=smtp needs SMTP_HOST and MAIL_FROM")
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return nil, fmt.Errorf("SMTP_PORT must be a port number (got %q)", port)
	}
	mode, err := smtpTLSMode(tlsSetting, port)
	if err != nil {
		return nil, err
	}
	if (username == "") != (password == "") {
		return nil, errors.New("SMTP_USERNAME and SMTP_PASSWORD must be set together, or both left empty")
	}
	sender, err := netmail.ParseAddress(from)
	if err != nil {
		return nil, fmt.Errorf("MAIL_FROM must be an email address such as \"App <noreply@example.com>\" (got %q)", from)
	}
	return &SMTPMailer{
		host: host, addr: net.JoinHostPort(host, port), mode: mode,
		username: username, password: password, from: sender,
	}, nil
}

// SendsPasswordInClear reports whether the mailer logs in over a connection
// without TLS to another machine (SMTP_TLS=none), so NewMailer can warn about it.
func (m *SMTPMailer) SendsPasswordInClear() bool {
	if m.mode != "none" || m.username == "" || m.host == "localhost" {
		return false
	}
	ip := net.ParseIP(m.host)
	return ip == nil || !ip.IsLoopback()
}

// Send delivers the email and gives up after mailSendTimeout, or sooner when ctx ends.
func (m *SMTPMailer) Send(ctx context.Context, mail Mail) error {
	if err := m.send(ctx, mail); err != nil {
		return fmt.Errorf("smtp: send %q: %w", mail.Subject, err)
	}
	return nil
}

func (m *SMTPMailer) send(ctx context.Context, mail Mail) error {
	to, err := netmail.ParseAddress(mail.To)
	if err != nil {
		return fmt.Errorf("recipient %q: %w", mail.To, err)
	}
	msg, err := m.message(to, mail)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, mailSendTimeout)
	defer cancel()

	var dialer net.Dialer
	raw, err := dialer.DialContext(ctx, "tcp", m.addr)
	if err != nil {
		return err
	}
	defer func() { _ = raw.Close() }()
	// The deadline bounds every read and write (and names the failure an i/o
	// timeout); closing the connection when ctx is cancelled earlier (shutdown)
	// interrupts a read that is waiting.
	if deadline, ok := ctx.Deadline(); ok {
		_ = raw.SetDeadline(deadline)
	}
	stop := context.AfterFunc(ctx, func() { _ = raw.Close() })
	defer stop()

	tlsConfig := &tls.Config{ServerName: m.host, RootCAs: m.rootCAs, MinVersion: tls.VersionTLS12}
	conn := raw
	if m.mode == "tls" {
		conn = tls.Client(raw, tlsConfig)
	}
	c, err := smtp.NewClient(conn, m.host)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	if m.mode == "starttls" {
		// Refuse rather than fall back: without STARTTLS the password and the
		// links would cross the network unencrypted.
		if ok, _ := c.Extension("STARTTLS"); !ok {
			return errors.New("the server does not offer STARTTLS (set SMTP_TLS=none to send without encryption)")
		}
		if err := c.StartTLS(tlsConfig); err != nil {
			return err
		}
	}
	if m.username != "" {
		if err := c.Auth(&smtpAuth{username: m.username, password: m.password}); err != nil {
			return err
		}
	}
	if err := c.Mail(m.from.Address); err != nil {
		return err
	}
	if err := c.Rcpt(to.Address); err != nil {
		return err
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(msg); err != nil {
		return err
	}
	// The server accepts the message when the data ends, so a failed QUIT after
	// that is not a failed send.
	if err := w.Close(); err != nil {
		return err
	}
	_ = c.Quit()
	return nil
}

// message builds the email: a multipart/alternative body with the text and HTML
// versions, both quoted-printable so no line is too long for SMTP.
func (m *SMTPMailer) message(to *netmail.Address, mail Mail) ([]byte, error) {
	if strings.ContainsAny(mail.Subject, "\r\n") {
		return nil, errors.New("the subject has a line break")
	}
	var body bytes.Buffer
	parts := multipart.NewWriter(&body)
	for _, part := range []struct{ contentType, content string }{
		{"text/plain; charset=utf-8", mail.Text},
		{"text/html; charset=utf-8", mail.HTML},
	} {
		w, err := parts.CreatePart(textproto.MIMEHeader{
			"Content-Type":              {part.contentType},
			"Content-Transfer-Encoding": {"quoted-printable"},
		})
		if err != nil {
			return nil, err
		}
		qp := quotedprintable.NewWriter(w)
		if _, err := qp.Write([]byte(part.content)); err != nil {
			return nil, err
		}
		if err := qp.Close(); err != nil {
			return nil, err
		}
	}
	if err := parts.Close(); err != nil {
		return nil, err
	}

	_, domain, _ := strings.Cut(m.from.Address, "@")
	var msg bytes.Buffer
	for _, h := range [][2]string{
		{"From", m.from.String()},
		{"To", to.String()},
		{"Subject", mime.QEncoding.Encode("utf-8", mail.Subject)},
		{"Date", time.Now().Format(time.RFC1123Z)},
		{"Message-ID", "<" + uuid.NewString() + "@" + domain + ">"},
		{"MIME-Version", "1.0"},
		{"Content-Type", mime.FormatMediaType("multipart/alternative", map[string]string{"boundary": parts.Boundary()})},
	} {
		msg.WriteString(h[0] + ": " + h[1] + "\r\n")
	}
	msg.WriteString("\r\n")
	msg.Write(body.Bytes())
	return msg.Bytes(), nil
}

// smtpAuth logs in with PLAIN, or with LOGIN when the server offers LOGIN but not
// PLAIN (Microsoft 365, for one), and refuses a server that offers neither, so the
// password is never sent in a form the server did not ask for. Unlike
// smtp.PlainAuth it also logs in without TLS, which only SMTP_TLS=none allows;
// NewMailer warns about that. Use a new one per connection: LOGIN keeps state.
type smtpAuth struct {
	username, password string
	login              bool
	step               int
}

func (a *smtpAuth) Start(server *smtp.ServerInfo) (string, []byte, error) {
	switch {
	case slices.Contains(server.Auth, "PLAIN"):
		return "PLAIN", []byte("\x00" + a.username + "\x00" + a.password), nil
	case slices.Contains(server.Auth, "LOGIN"):
		a.login = true
		return "LOGIN", nil, nil
	}
	return "", nil, fmt.Errorf("the server offers neither PLAIN nor LOGIN to log in (it offers %v)", server.Auth)
}

// Next answers LOGIN's two prompts (username, then password) in order; servers
// word the prompts differently, so their text is not checked.
func (a *smtpAuth) Next(_ []byte, more bool) ([]byte, error) {
	if !more {
		return nil, nil
	}
	a.step++
	switch {
	case a.login && a.step == 1:
		return []byte(a.username), nil
	case a.login && a.step == 2:
		return []byte(a.password), nil
	}
	return nil, errors.New("unexpected challenge from the server while logging in")
}
