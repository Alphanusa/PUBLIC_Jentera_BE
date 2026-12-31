package mcphub

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/alphanusa/public_jentera_be/core"
)

const (
	dialFor = 30 * time.Second
	// idleFor is how long a link stays open without a call.
	idleFor = 10 * time.Minute
	// maxAnswer is the longest answer of a server, in bytes.
	maxAnswer = 32 << 20
	maxTools  = 500
)

var (
	errLogin   = core.Conflict("mcp_login_needed", "MCP itu perlu login lagi di Jentera, di halaman Koneksi MCP. Pemiliknya sudah diberi tahu")
	errOwn     = core.NewError(http.StatusBadRequest, "mcp_is_jentera", "Jentera sendiri tidak bisa ditambahkan ke pusat MCP, supaya agent tidak memerintah agent lain")
	errAddress = core.NewError(http.StatusBadRequest, "bad_url", "Alamat MCP harus lengkap dan memakai https, seperti https://penpot.contoh.id/mcp/stream")
)

// transport connects to what a person may add: not to this machine itself, nor to an
// address that only it can reach. local allows this machine, for the Local workspace.
func transport(local bool) *http.Transport {
	dialer := &net.Dialer{Timeout: dialFor, Control: func(_, address string, _ syscall.RawConn) error {
		at, err := netip.ParseAddrPort(address)
		if err != nil {
			return err
		}
		if ip := at.Addr().Unmap(); !reachable(ip) && (!local || !ip.IsLoopback()) {
			return fmt.Errorf("%s is not allowed", ip)
		}
		return nil
	}}
	// No Proxy: a proxy would resolve the name itself, past the check above.
	return &http.Transport{DialContext: dialer.DialContext, TLSHandshakeTimeout: dialFor, IdleConnTimeout: idleFor, ForceAttemptHTTP2: true}
}

// The metadata service of AWS is in a private network, unlike that of others.
var awsMetadata = netip.MustParseAddr("fd00:ec2::254")

func reachable(ip netip.Addr) bool {
	return !ip.IsLoopback() && !ip.IsUnspecified() && !ip.IsLinkLocalUnicast() && !ip.IsMulticast() && ip != awsMetadata
}

// address checks what a person typed and splits off the query, which may be a key.
func (s *Service) address(text string) (plain, query string, err error) {
	u, err := url.Parse(strings.TrimSpace(text))
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" || len(text) > 2000 {
		return "", "", errAddress
	}
	host := u.Hostname()
	if u.Scheme != "https" && (u.Scheme != "http" || !s.Local || host != "localhost" && !strings.HasPrefix(host, "127.")) {
		return "", "", errAddress
	}
	query, u.RawQuery = u.RawQuery, ""
	plain = u.String()
	if s.URL != "" && (plain == s.URL || strings.HasPrefix(plain, s.URL+"/")) {
		return "", "", errOwn
	}
	return plain, query, nil
}

// signer adds the key of a server to the requests that go there, and to no others.
type signer struct {
	next  http.RoundTripper
	hub   *Service
	id    uuid.UUID
	host  string // with the scheme
	keys  *secret
	login bool // a person logs in now, so there is no token to add
	// refused is set when the server did not take the key.
	refused atomic.Bool
}

func (g *signer) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Scheme+"://"+r.URL.Host == g.host && !strings.HasPrefix(r.URL.Path, "/.well-known/") {
		r = r.Clone(r.Context())
		if g.keys.Query != "" {
			r.URL.RawQuery = strings.TrimPrefix(r.URL.RawQuery+"&"+g.keys.Query, "&")
		}
		if g.keys.Header != "" {
			r.Header.Set(g.keys.Header, g.keys.Key)
		}
		if g.keys.Login != nil && !g.login {
			token, err := g.hub.token(r.Context(), g.id)
			if err != nil {
				if errors.Is(err, errLogin) {
					g.refused.Store(true)
				}
				return nil, err
			}
			r.Header.Set("Authorization", "Bearer "+token)
		}
	}
	res, err := g.next.RoundTrip(r)
	if err != nil {
		return nil, err
	}
	if res.StatusCode == http.StatusUnauthorized {
		g.refused.Store(true)
	}
	if !strings.HasPrefix(res.Header.Get("Content-Type"), "text/event-stream") { // the SDK limits those
		res.Body = struct {
			io.Reader
			io.Closer
		}{io.LimitReader(res.Body, maxAnswer), res.Body}
	}
	return res, nil
}

// link is a connection to a server. Each chat and agent has its own, because a server may
// remember what was done in it.
type link struct {
	mu      sync.Mutex // held while it is opened
	session *sdk.ClientSession
	signer  *signer
	used    time.Time // under the lock of the service
}

type linkKey struct{ mcp, caller uuid.UUID }

// dial opens a link: with Streamable HTTP, or else with the older SSE. handler is for a
// person who logs in.
func (s *Service) dial(ctx context.Context, m *Record, handler auth.OAuthHandler) (*sdk.ClientSession, *signer, error) {
	keys, err := s.open(m)
	if err != nil {
		return nil, nil, err
	}
	u, err := url.Parse(m.URL)
	if err != nil {
		return nil, nil, err
	}
	g := &signer{next: s.transport, hub: s, id: m.ID, host: u.Scheme + "://" + u.Host, keys: keys, login: handler != nil}
	client := &http.Client{Transport: g, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	app := sdk.NewClient(&sdk.Implementation{Name: "jentera", Title: "Jentera", Version: s.Version}, &sdk.ClientOptions{Capabilities: &sdk.ClientCapabilities{}})
	session, err := app.Connect(ctx, &sdk.StreamableClientTransport{Endpoint: m.URL, HTTPClient: client, DisableStandaloneSSE: true, OAuthHandler: handler}, nil)
	if err != nil && !g.refused.Load() && ctx.Err() == nil {
		var second error
		if session, second = app.Connect(ctx, &sdk.SSEClientTransport{Endpoint: m.URL, HTTPClient: client}, nil); second == nil {
			err = nil
		}
	}
	if err != nil {
		if g.refused.Load() && handler == nil {
			err = errLogin
		}
		return nil, nil, err
	}
	if session.InitializeResult().ServerInfo.Name == "jentera" {
		_ = session.Close()
		return nil, nil, errOwn
	}
	return session, g, nil
}

// errNotSent is how the SDK marks a failure of its own as an answer of the server.
var errNotSent = &jsonrpc.Error{Code: -32005}

// linked returns the link of a caller to a server, open.
func (s *Service) linked(ctx context.Context, m *Record, caller uuid.UUID) (*link, error) {
	key := linkKey{m.ID, caller}
	s.mu.Lock()
	l := s.links[key]
	if l == nil {
		l = &link{}
		s.links[key] = l
	}
	l.used = time.Now()
	s.mu.Unlock()
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.session != nil {
		return l, nil
	}
	ctx, cancel := context.WithTimeout(ctx, dialFor)
	defer cancel()
	var err error
	l.session, l.signer, err = s.dial(ctx, m, nil)
	return l, err
}

// drop closes the links that match.
func (s *Service) drop(match func(linkKey, *link) bool) {
	var gone []*link
	s.mu.Lock()
	for key, l := range s.links {
		if match(key, l) {
			delete(s.links, key)
			gone = append(gone, l)
		}
	}
	s.mu.Unlock()
	for _, l := range gone {
		core.Background.Go("Closing a link to an MCP server failed", func() {
			l.mu.Lock()
			defer l.mu.Unlock()
			if l.session != nil {
				_ = l.session.Close()
			}
		})
	}
}

// send calls a tool of a server.
func (s *Service) send(ctx context.Context, m *Record, caller uuid.UUID, tool string, arguments any) (*sdk.CallToolResult, error) {
	for again := false; ; again = true {
		l, err := s.linked(ctx, m, caller)
		if err != nil {
			s.drop(func(_ linkKey, other *link) bool { return other == l })
			return nil, s.troubled(ctx, m, err)
		}
		l.signer.refused.Store(false)
		result, err := l.session.CallTool(ctx, &sdk.CallToolParams{Name: tool, Arguments: arguments})
		if err == nil {
			return result, nil
		}
		var answer *jsonrpc.Error
		if errors.As(err, &answer) && !errors.Is(err, errNotSent) && !errors.Is(err, sdk.ErrSessionMissing) && !errors.Is(err, sdk.ErrConnectionClosed) { // the server works
			return nil, core.NewError(http.StatusBadGateway, "mcp_error", "The MCP server refused the call: "+cut(answer.Message, 1000))
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		s.drop(func(_ linkKey, other *link) bool { return other == l })
		if errors.Is(err, sdk.ErrSessionMissing) && !again { // it did not do the call
			continue
		}
		if l.signer.refused.Load() {
			err = errLogin
		}
		return nil, s.troubled(ctx, m, err)
	}
}
