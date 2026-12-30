package oauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/connection"
)

// client is an AI app as far as OAuth is concerned.
type client struct {
	id           string
	app          connection.App
	redirectURIs []string
}

var (
	errUnknownApp     = errors.New("unknown_app")
	errAppUnreachable = errors.New("app_unreachable")
)

const (
	documentTimeout = 8 * time.Second
	documentSize    = 64 << 10
)

// notPublic are address ranges that netip does not call private but that still lead
// into someone's own network, or hide another address.
var notPublic = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"), netip.MustParsePrefix("240.0.0.0/4"), netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"), netip.MustParsePrefix("2002::/16"), netip.MustParsePrefix("2001::/32"),
}

func public(ip netip.Addr) bool {
	ip = ip.Unmap()
	return ip.IsGlobalUnicast() && !ip.IsPrivate() && !slices.ContainsFunc(notPublic, func(p netip.Prefix) bool { return p.Contains(ip) })
}

// NewDocumentClient returns the HTTP client that reads the description of an app from
// an address that anyone can send. It connects to public addresses only, checked after
// the name was resolved, and follows no redirect.
func NewDocumentClient() *http.Client {
	dialer := &net.Dialer{Timeout: documentTimeout, Control: func(_, address string, _ syscall.RawConn) error {
		ip, err := netip.ParseAddrPort(address)
		if err != nil {
			return err
		}
		if !public(ip.Addr()) {
			return fmt.Errorf("%s is not a public address", ip.Addr())
		}
		return nil
	}}
	return &http.Client{
		Timeout: documentTimeout,
		// No Proxy: a proxy would resolve the name itself, past the check above.
		Transport:     &http.Transport{DialContext: dialer.DialContext, TLSHandshakeTimeout: documentTimeout, DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// client returns the app with this client_id: an address of its description, or the id
// it got when it registered itself.
func (s *Service) client(ctx context.Context, id string) (*client, error) {
	if !strings.HasPrefix(id, "https://") {
		row, err := s.repo.findClient(ctx, id)
		if errors.Is(err, core.ErrNotFound) {
			return nil, errUnknownApp
		}
		if err != nil {
			return nil, err
		}
		return &client{row.ID, connection.App{Name: row.Name}, row.RedirectURIs}, nil
	}
	u, err := url.Parse(id)
	if err != nil || len(id) > 500 || u.User != nil || u.Fragment != "" || u.Path == "" || u.Path == "/" || strings.Contains(u.Path, "/.") {
		return nil, errUnknownApp
	}
	ctx, cancel := context.WithTimeout(ctx, documentTimeout)
	defer cancel()
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, id, nil)
	if err != nil {
		return nil, errUnknownApp
	}
	r.Header.Set("Accept", "application/json")
	res, err := s.documents.Do(r)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errAppUnreachable, err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: status %d", errAppUnreachable, res.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, documentSize+1))
	if err != nil || len(raw) > documentSize {
		return nil, fmt.Errorf("%w: unreadable or too large", errAppUnreachable)
	}
	var document struct {
		ClientID     string   `json:"client_id"`
		ClientName   string   `json:"client_name"`
		RedirectURIs []string `json:"redirect_uris"`
	}
	if err := json.Unmarshal(raw, &document); err != nil || document.ClientID != id {
		return nil, errUnknownApp
	}
	c := &client{id: id, app: connection.App{Name: appName(document.ClientName), Host: u.Host}, redirectURIs: document.RedirectURIs}
	if c.app.Name == "" {
		c.app.Name = u.Host
	}
	return c, nil
}

// appName is a name that an app gave itself, made safe to show in one line.
func appName(name string) string {
	name = strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, strings.TrimSpace(name))
	if runes := []rune(name); len(runes) > 100 {
		name = string(runes[:100])
	}
	return name
}

var loopback = []string{"localhost", "127.0.0.1", "::1"}

// callback parses an address that browsers may be sent back to: https anywhere, or
// http on the user's own computer.
func callback(raw string) (u *url.URL, local bool, ok bool) {
	u, err := url.Parse(raw)
	if err != nil || len(raw) > 2000 || u.Host == "" || u.User != nil || u.Fragment != "" {
		return nil, false, false
	}
	local = slices.Contains(loopback, u.Hostname())
	return u, local, u.Scheme == "https" || u.Scheme == "http" && local
}

// allows reports whether the app listed this callback. On the user's own computer the
// port may differ, because a program there takes a free one (RFC 8252).
func (c *client) allows(redirectURI string) bool {
	asked, local, ok := callback(redirectURI)
	if !ok {
		return false
	}
	return slices.ContainsFunc(c.redirectURIs, func(listed string) bool {
		if listed == redirectURI {
			return true
		}
		u, listedLocal, ok := callback(listed)
		return ok && local && listedLocal && u.Scheme == asked.Scheme && u.Hostname() == asked.Hostname() && u.EscapedPath() == asked.EscapedPath() && u.RawQuery == asked.RawQuery
	})
}
