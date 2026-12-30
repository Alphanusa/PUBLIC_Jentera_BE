package middleware

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/internal/modules/auth/service"

	fastws "github.com/fasthttp/websocket"
	"github.com/gofiber/contrib/v3/websocket"
	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/log"
)

const (
	pingEvery    = 30 * time.Second
	pongWait     = 75 * time.Second
	writeTimeout = 10 * time.Second
	// MaxMessage is the largest message a browser may send.
	MaxMessage = 64 << 10
)

// Socket is an open WebSocket of a logged-in user. Its writes may come from several
// goroutines; reads must come from one.
type Socket struct {
	// Not Fiber's own Conn: that one is reused once the handler returns, while watch
	// may still hold it.
	*fastws.Conn
	// Context ends when the browser leaves, the login ends, or Jentera stops. It
	// carries the user and request for the audit log.
	Context  context.Context
	cancel   context.CancelFunc
	mu       sync.Mutex
	identity atomic.Pointer[service.Identity]
}

// Identity is the user with permissions at most `recheck` old.
func (s *Socket) Identity() service.Identity { return *s.identity.Load() }

// Send writes one message. An error ends the socket.
func (s *Socket) Send(kind int, data []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = s.SetWriteDeadline(time.Now().Add(writeTimeout))
	err := s.WriteMessage(kind, data)
	if err != nil {
		s.cancel()
	}
	return err
}

// SendJSON writes v as a text message.
func (s *Socket) SendJSON(v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return s.Send(websocket.TextMessage, raw)
}

// End closes the socket with a code from docs/websocket.md.
func (s *Socket) End(code int, reason string) {
	_ = s.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(code, reason), time.Now().Add(time.Second))
	s.cancel()
}

// Socket upgrades a request that a Require middleware let through. The socket lives
// until handle returns, ctx ends, or the user loses their login or every one of
// permissions.
func (a *Auth) Socket(ctx context.Context, permissions []string, handle func(s *Socket, value any)) fiber.Handler {
	upgrade := websocket.New(func(wrapped *websocket.Conn) {
		conn := wrapped.Conn
		defer func() { _ = conn.Close() }()
		id, _ := wrapped.Locals(identityKey{}).(service.Identity)
		info, _ := wrapped.Locals(requestKey{}).(core.RequestInfo)
		s := &Socket{Conn: conn}
		s.identity.Store(&id)
		s.Context, s.cancel = context.WithCancel(core.WithRequestInfo(core.WithActor(ctx, id.User), info))
		defer s.cancel()
		// A cancelled context must also end a blocked read.
		stop := context.AfterFunc(s.Context, func() {
			if ctx.Err() != nil {
				s.End(websocket.CloseGoingAway, "")
			}
			_ = conn.Close()
		})
		defer stop()

		conn.SetReadLimit(MaxMessage)
		_ = conn.SetReadDeadline(time.Now().Add(pongWait))
		conn.SetPongHandler(func(string) error { return conn.SetReadDeadline(time.Now().Add(pongWait)) })
		token, _ := wrapped.Locals(tokenKey{}).(string)
		go a.watch(s, token, permissions)
		handle(s, wrapped.Locals(SocketValue{}))
	}, websocket.Config{ReadBufferSize: 4 << 10, WriteBufferSize: 32 << 10})
	return func(c fiber.Ctx) error {
		c.Locals(tokenKey{}, strings.Clone(Token(c)))
		c.Locals(requestKey{}, core.RequestInfoFrom(c.Context()))
		return upgrade(c)
	}
}

// SocketValue is the Locals key of the value that handle gets: what the route found
// before the upgrade.
type SocketValue struct{}

type (
	requestKey struct{}
	tokenKey   struct{}
)

func (a *Auth) watch(s *Socket, token string, permissions []string) {
	check, ping := time.NewTicker(recheck), time.NewTicker(pingEvery)
	defer check.Stop()
	defer ping.Stop()
	for {
		select {
		case <-s.Context.Done():
			return
		case <-ping.C:
			if s.WriteControl(websocket.PingMessage, nil, time.Now().Add(writeTimeout)) != nil {
				s.cancel()
			}
		case <-check.C:
			ctx, cancel := context.WithTimeout(s.Context, 5*time.Second)
			id, err := a.svc.Identify(ctx, token)
			cancel()
			switch {
			case core.ErrorCode(err) == "unauthenticated":
				s.End(CloseLoggedOut, "logged out")
			case err != nil:
				// The database is slow or down: that is no reason to log out.
				log.Warnw("Checking the login of a WebSocket failed", "error", err)
			case !slices.ContainsFunc(permissions, id.Permissions.Has):
				s.End(CloseForbidden, "forbidden")
			default:
				s.identity.Store(&id)
			}
		}
	}
}
