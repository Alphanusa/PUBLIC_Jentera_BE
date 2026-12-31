package oauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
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

// NewDocumentClient returns the HTTP client that reads the description of an app from
// an address that anyone can send.
func NewDocumentClient() *http.Client { return core.PublicClient(documentTimeout, false) }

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
