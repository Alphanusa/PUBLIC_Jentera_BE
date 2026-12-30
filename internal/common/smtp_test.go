package common

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/http/httptest"
	netmail "net/mail"
	"net/textproto"
	"slices"
	"strings"
	"testing"
	"time"
)

// fakeSMTP is a small SMTP server for tests. Each connection is one session; when
// it ends, the session is sent on sessions.
type fakeSMTP struct {
	host, port    string
	certs         *tls.Config    // the server's certificate
	roots         *x509.CertPool // a pool that trusts it
	implicitTLS   bool           // TLS from the first byte, as on port 465
	offerSTARTTLS bool
	auth          string // the AUTH mechanisms offered, such as "PLAIN LOGIN"
	silent        bool   // accept the connection but never greet
	sessions      chan fakeSession
}

type fakeSession struct {
	cmds       []string // the verbs the client sent, in order
	tls        bool     // whether the connection was encrypted when the message came
	mech       string
	user, pass string
	from, to   string
	data       string
}

func startFakeSMTP(t *testing.T, configure func(*fakeSMTP)) *fakeSMTP {
	t.Helper()
	// httptest's certificate is valid for 127.0.0.1, which the client dials.
	https := httptest.NewUnstartedServer(nil)
	https.StartTLS()
	roots := x509.NewCertPool()
	roots.AddCert(https.Certificate())
	certs := &tls.Config{Certificates: https.TLS.Certificates}
	https.Close()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	host, port, _ := net.SplitHostPort(ln.Addr().String())
	f := &fakeSMTP{host: host, port: port, certs: certs, roots: roots, sessions: make(chan fakeSession, 4)}
	configure(f)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go f.serve(conn)
		}
	}()
	return f
}

func (f *fakeSMTP) serve(conn net.Conn) {
	var s fakeSession
	defer func() { _ = conn.Close(); f.sessions <- s }()
	if f.silent {
		_, _ = io.Copy(io.Discard, conn)
		return
	}
	if f.implicitTLS {
		conn = tls.Server(conn, f.certs)
		s.tls = true
	}
	tp := textproto.NewConn(conn)
	_ = tp.PrintfLine("220 fake ESMTP")
	for {
		line, err := tp.ReadLine()
		if err != nil {
			return
		}
		verb, arg, _ := strings.Cut(line, " ")
		s.cmds = append(s.cmds, verb)
		switch verb {
		case "EHLO":
			lines := []string{"fake"}
			if f.offerSTARTTLS && !s.tls {
				lines = append(lines, "STARTTLS")
			}
			if f.auth != "" {
				lines = append(lines, "AUTH "+f.auth)
			}
			for i, l := range lines {
				sep := "-"
				if i == len(lines)-1 {
					sep = " "
				}
				_ = tp.PrintfLine("250%s%s", sep, l)
			}
		case "STARTTLS":
			_ = tp.PrintfLine("220 go ahead")
			tc := tls.Server(conn, f.certs)
			if tc.Handshake() != nil {
				return
			}
			conn, tp, s.tls = tc, textproto.NewConn(tc), true
		case "AUTH":
			mech, initial, _ := strings.Cut(arg, " ")
			s.mech = mech
			if mech == "LOGIN" {
				_ = tp.PrintfLine("334 VXNlcm5hbWU6")
				user, _ := tp.ReadLine()
				_ = tp.PrintfLine("334 UGFzc3dvcmQ6")
				pass, _ := tp.ReadLine()
				u, _ := base64.StdEncoding.DecodeString(user)
				p, _ := base64.StdEncoding.DecodeString(pass)
				s.user, s.pass = string(u), string(p)
			} else {
				b, _ := base64.StdEncoding.DecodeString(initial)
				if fields := strings.Split(string(b), "\x00"); len(fields) == 3 {
					s.user, s.pass = fields[1], fields[2]
				}
			}
			_ = tp.PrintfLine("235 ok")
		case "MAIL":
			s.from = strings.TrimSuffix(strings.TrimPrefix(arg, "FROM:<"), ">")
			_ = tp.PrintfLine("250 ok")
		case "RCPT":
			s.to = strings.TrimSuffix(strings.TrimPrefix(arg, "TO:<"), ">")
			_ = tp.PrintfLine("250 ok")
		case "DATA":
			_ = tp.PrintfLine("354 go ahead")
			data, _ := tp.ReadDotBytes()
			s.data = string(data)
			_ = tp.PrintfLine("250 queued")
		case "QUIT":
			_ = tp.PrintfLine("221 bye")
			return
		default:
			_ = tp.PrintfLine("502 not implemented")
		}
	}
}

func (f *fakeSMTP) mailer(t *testing.T, tlsSetting, username, password string) *SMTPMailer {
	t.Helper()
	m, err := NewSMTPMailer(f.host, f.port, tlsSetting, username, password, "App <noreply@example.com>")
	if err != nil {
		t.Fatal(err)
	}
	m.rootCAs = f.roots
	return m
}

func (f *fakeSMTP) session(t *testing.T) fakeSession {
	t.Helper()
	select {
	case s := <-f.sessions:
		return s
	case <-time.After(5 * time.Second):
		t.Fatal("the fake SMTP server saw no session")
		return fakeSession{}
	}
}

var testMail = Mail{
	To:      "Budi <budi@example.com>",
	Subject: "Verifikasi email — Template",
	// The lines that start with "." check dot-stuffing: SMTP ends the data at a line
	// holding only ".", so the client must double a leading dot.
	Text: "Hello Budi,\n\nOpen https://app.example.com/verify-email?token=abc=def\n.\n..and more\n",
	HTML: `<p>Hello Budi,</p><p><a href="https://app.example.com/verify-email?token=abc=def">Verify</a></p>` + strings.Repeat("<p>long line</p>", 100) + "\n.\n",
}

// checkMessage parses the delivered message and checks its headers and both parts.
func checkMessage(t *testing.T, data string) {
	t.Helper()
	for line := range strings.SplitSeq(data, "\n") {
		if len(line) > 998 {
			t.Fatalf("line of %d bytes; SMTP allows 998", len(line))
		}
	}
	msg, err := netmail.ReadMessage(strings.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	subject, _ := new(mime.WordDecoder).DecodeHeader(msg.Header.Get("Subject"))
	if from, to := msg.Header.Get("From"), msg.Header.Get("To"); from != `"App" <noreply@example.com>` || to != `"Budi" <budi@example.com>` || subject != testMail.Subject {
		t.Errorf("headers: From %q, To %q, Subject %q", from, to, subject)
	}
	if msg.Header.Get("Date") == "" || !strings.HasSuffix(msg.Header.Get("Message-ID"), "@example.com>") {
		t.Errorf("Date %q, Message-ID %q", msg.Header.Get("Date"), msg.Header.Get("Message-ID"))
	}
	mediaType, params, err := mime.ParseMediaType(msg.Header.Get("Content-Type"))
	if err != nil || mediaType != "multipart/alternative" {
		t.Fatalf("Content-Type %q: %v", msg.Header.Get("Content-Type"), err)
	}
	parts := multipart.NewReader(msg.Body, params["boundary"])
	for _, want := range []struct{ contentType, body string }{
		{"text/plain; charset=utf-8", testMail.Text},
		{"text/html; charset=utf-8", testMail.HTML},
	} {
		part, err := parts.NextPart() // decodes quoted-printable
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(part)
		if got := strings.ReplaceAll(string(body), "\r\n", "\n"); part.Header.Get("Content-Type") != want.contentType || got != want.body {
			t.Errorf("part %s: got %q", want.contentType, got)
		}
	}
}

func TestSMTPMailerSTARTTLS(t *testing.T) {
	f := startFakeSMTP(t, func(f *fakeSMTP) { f.offerSTARTTLS, f.auth = true, "PLAIN LOGIN" })
	if err := f.mailer(t, "", "app", "secret").Send(t.Context(), testMail); err != nil {
		t.Fatal(err)
	}
	s := f.session(t)
	if !s.tls || s.mech != "PLAIN" || s.user != "app" || s.pass != "secret" || s.from != "noreply@example.com" || s.to != "budi@example.com" {
		t.Errorf("session: tls %v, mech %s, user %s, pass %s, from %s, to %s", s.tls, s.mech, s.user, s.pass, s.from, s.to)
	}
	if i := slices.Index(s.cmds, "STARTTLS"); i < 0 || i > slices.Index(s.cmds, "AUTH") {
		t.Errorf("STARTTLS must come before AUTH: %v", s.cmds)
	}
	checkMessage(t, s.data)
}

func TestSMTPMailerImplicitTLSAndLOGIN(t *testing.T) {
	f := startFakeSMTP(t, func(f *fakeSMTP) { f.implicitTLS, f.auth = true, "LOGIN" })
	if err := f.mailer(t, "tls", "app", "secret").Send(t.Context(), testMail); err != nil {
		t.Fatal(err)
	}
	s := f.session(t)
	if !s.tls || s.mech != "LOGIN" || s.user != "app" || s.pass != "secret" {
		t.Errorf("session: tls %v, mech %s, user %s, pass %s", s.tls, s.mech, s.user, s.pass)
	}
	checkMessage(t, s.data)
}

func TestSMTPMailerWithoutTLS(t *testing.T) {
	f := startFakeSMTP(t, func(f *fakeSMTP) { f.auth = "PLAIN" })
	if err := f.mailer(t, "none", "app", "secret").Send(t.Context(), testMail); err != nil {
		t.Fatal(err)
	}
	if s := f.session(t); s.tls || s.user != "app" || s.data == "" {
		t.Errorf("session: tls %v, user %s, data %d bytes", s.tls, s.user, len(s.data))
	}
	// Without a username the mailer does not log in.
	if err := f.mailer(t, "none", "", "").Send(t.Context(), testMail); err != nil {
		t.Fatal(err)
	}
	if s := f.session(t); slices.Contains(s.cmds, "AUTH") || s.data == "" {
		t.Errorf("relay without login: commands %v", s.cmds)
	}
}

func TestSMTPMailerRefusesUnknownLogin(t *testing.T) {
	f := startFakeSMTP(t, func(f *fakeSMTP) { f.offerSTARTTLS, f.auth = true, "CRAM-MD5 XOAUTH2" })
	err := f.mailer(t, "", "app", "secret").Send(t.Context(), testMail)
	if err == nil || !strings.Contains(err.Error(), "neither PLAIN nor LOGIN") {
		t.Fatalf("want a refusal naming PLAIN and LOGIN, got %v", err)
	}
	if s := f.session(t); slices.Contains(s.cmds, "AUTH") || slices.Contains(s.cmds, "MAIL") {
		t.Errorf("sent %v to a server that offers neither mechanism", s.cmds)
	}
}

func TestSMTPMailerRefusesUnencrypted(t *testing.T) {
	f := startFakeSMTP(t, func(f *fakeSMTP) { f.auth = "PLAIN" }) // no STARTTLS
	err := f.mailer(t, "starttls", "app", "secret").Send(t.Context(), testMail)
	if err == nil || !strings.Contains(err.Error(), "does not offer STARTTLS") {
		t.Fatalf("want a refusal naming STARTTLS, got %v", err)
	}
	if s := f.session(t); slices.Contains(s.cmds, "AUTH") || slices.Contains(s.cmds, "MAIL") {
		t.Errorf("sent %v without encryption", s.cmds)
	}
}

func TestSMTPMailerVerifiesCertificate(t *testing.T) {
	f := startFakeSMTP(t, func(f *fakeSMTP) { f.offerSTARTTLS, f.auth = true, "PLAIN" })
	m := f.mailer(t, "starttls", "app", "secret")
	m.rootCAs = x509.NewCertPool() // trusts nothing
	if err := m.Send(t.Context(), testMail); err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Fatalf("want a certificate error, got %v", err)
	}
	if s := f.session(t); slices.Contains(s.cmds, "AUTH") {
		t.Errorf("logged in over an unverified connection: %v", s.cmds)
	}
}

func TestSMTPMailerGivesUp(t *testing.T) {
	f := startFakeSMTP(t, func(f *fakeSMTP) { f.silent = true })
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	if err := f.mailer(t, "", "", "").Send(ctx, testMail); err == nil {
		t.Fatal("want an error from a server that never answers")
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("gave up after %s, want about 200ms", elapsed)
	}
}

// A cancelled context (shutdown) interrupts the send long before its deadline,
// also while the TLS handshake waits for a server that never answers.
func TestSMTPMailerStopsWhenCancelled(t *testing.T) {
	f := startFakeSMTP(t, func(f *fakeSMTP) { f.silent = true })
	for _, mode := range []string{"starttls", "tls"} {
		ctx, cancel := context.WithCancel(t.Context())
		time.AfterFunc(100*time.Millisecond, cancel)
		start := time.Now()
		if err := f.mailer(t, mode, "", "").Send(ctx, testMail); err == nil {
			t.Fatalf("%s: want an error after the cancel", mode)
		}
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Errorf("%s: stopped after %s, want about 100ms", mode, elapsed)
		}
		f.session(t)
	}
}

func TestSMTPMailerRefusesBadHeaders(t *testing.T) {
	m, err := NewSMTPMailer("127.0.0.1", "1", "", "", "", "noreply@example.com")
	if err != nil {
		t.Fatal(err)
	}
	// Both are refused before the mailer dials, so nothing listens on the port.
	for want, mail := range map[string]Mail{
		"the subject has a line break": {To: "budi@example.com", Subject: "Hi\r\nBcc: eve@example.com"},
		"recipient":                    {To: "budi@example.com\r\nBcc: eve@example.com", Subject: "Hi"},
	} {
		if err := m.Send(t.Context(), mail); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("got %v, want a refusal naming %q", err, want)
		}
	}
}

func TestNewSMTPMailer(t *testing.T) {
	for _, tc := range []struct {
		name, host, port, tls, user, pass, from string
		want                                    string // the mode, or "error: <message start>"
	}{
		{"465 is implicit TLS", "smtp.example.com", "465", "", "u", "p", "noreply@example.com", "tls"},
		{"587 is STARTTLS", "smtp.example.com", "587", "", "u", "p", "noreply@example.com", "starttls"},
		{"25 is STARTTLS", "smtp.example.com", "25", "", "", "", "noreply@example.com", "starttls"},
		{"forced TLS", "smtp.example.com", "2465", "tls", "u", "p", "noreply@example.com", "tls"},
		{"none", "stalwart", "587", "none", "", "", "App <noreply@example.com>", "none"},
		{"unknown SMTP_TLS", "smtp.example.com", "587", "ssl", "", "", "noreply@example.com", "error: SMTP_TLS must be"},
		{"without host", "", "587", "", "", "", "noreply@example.com", "error: MAIL_PROVIDER=smtp needs"},
		{"without MAIL_FROM", "smtp.example.com", "587", "", "", "", "", "error: MAIL_PROVIDER=smtp needs"},
		{"bad MAIL_FROM", "smtp.example.com", "587", "", "", "", "noreply", "error: MAIL_FROM must be"},
		{"bad port", "smtp.example.com", "smtp", "", "", "", "noreply@example.com", "error: SMTP_PORT must be"},
		{"username without password", "smtp.example.com", "587", "", "u", "", "noreply@example.com", "error: SMTP_USERNAME and SMTP_PASSWORD"},
	} {
		m, err := NewSMTPMailer(tc.host, tc.port, tc.tls, tc.user, tc.pass, tc.from)
		var got string
		if err != nil {
			got = "error: " + err.Error()
		} else {
			got = m.mode
		}
		if !strings.HasPrefix(got, tc.want) {
			t.Errorf("%s: got %s, want %s", tc.name, got, tc.want)
		}
	}
}

func TestSMTPMailerSendsPasswordInClear(t *testing.T) {
	for _, tc := range []struct {
		host, tls, user string
		want            bool
	}{
		{"stalwart", "none", "app", true},
		{"10.0.0.5", "none", "app", true},
		{"localhost", "none", "app", false},
		{"127.0.0.1", "none", "app", false},
		{"stalwart", "none", "", false},
		{"stalwart", "", "app", false},
	} {
		pass := ""
		if tc.user != "" {
			pass = "secret"
		}
		m, err := NewSMTPMailer(tc.host, "587", tc.tls, tc.user, pass, "noreply@example.com")
		if err != nil {
			t.Fatal(err)
		}
		if got := m.SendsPasswordInClear(); got != tc.want {
			t.Errorf("%s with SMTP_TLS=%q and user %q: got %v, want %v", tc.host, tc.tls, tc.user, got, tc.want)
		}
	}
}

func TestNewMailerSMTP(t *testing.T) {
	saved := ENV
	t.Cleanup(func() { ENV = saved })
	ENV.APP_ENV, ENV.MAIL_PROVIDER, ENV.FRONTEND_URL = "production", "smtp", "https://app.example.com"
	ENV.EMAIL_VERIFY_TOKEN_HOURS, ENV.PASSWORD_RESET_TOKEN_MINUTES = 72, 60
	ENV.SMTP_HOST, ENV.SMTP_PORT, ENV.SMTP_TLS = "mail.example.com", "587", ""
	ENV.SMTP_USERNAME, ENV.SMTP_PASSWORD, ENV.MAIL_FROM = "noreply@example.com", "secret", "App <noreply@example.com>"
	if m, err := NewMailer(); err != nil {
		t.Fatalf("valid settings: %v", err)
	} else if _, ok := m.(*SMTPMailer); !ok {
		t.Fatalf("got %T, want *SMTPMailer", m)
	}
	ENV.SMTP_HOST = ""
	if _, err := NewMailer(); err == nil || !strings.HasPrefix(err.Error(), "MAIL_PROVIDER=smtp needs") {
		t.Errorf("without SMTP_HOST: err %v", err)
	}
	ENV.SMTP_HOST, ENV.FRONTEND_URL = "mail.example.com", "http://app.example.com"
	if _, err := NewMailer(); err == nil || !strings.HasPrefix(err.Error(), "FRONTEND_URL must use https") {
		t.Errorf("http FRONTEND_URL in production: err %v", err)
	}
}
