package controller

import (
	"context"
	"errors"
	"io"
	"sync/atomic"
	"time"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/server"
	"github.com/alphanusa/public_jentera_be/internal/common"
	commonmw "github.com/alphanusa/public_jentera_be/internal/common/middleware"
	"github.com/alphanusa/public_jentera_be/internal/common/types"

	fastws "github.com/fasthttp/websocket"
	"github.com/gofiber/contrib/v3/websocket"
	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/log"
	"github.com/google/uuid"
)

const (
	agentMessage = 64 << 10
	agentPing    = 30 * time.Second
	agentWrite   = 30 * time.Second
)

// agentCloses are the close codes of docs/agent-windows.md.
var agentCloses = []struct {
	why  error
	code int
}{{server.ErrAgentKey, 4401}, {server.ErrAgentDisabled, 4403}, {server.ErrAgentGone, 4404}, {server.ErrAgentReplaced, 4409}, {context.Canceled, websocket.CloseGoingAway}}

// RegisterAgent registers the connection that the agents of PCs open. They have no login:
// they prove the key of their PC inside. It ends with ctx.
func RegisterAgent(ctx context.Context, api fiber.Router, svc *server.Service, cache common.CacheProvider) {
	limit := commonmw.RateLimiter(commonmw.RateLimiterConfig{Cache: cache, Max: 120, Window: time.Minute,
		KeyGenerator: func(c fiber.Ctx) string { return "agent:" + c.IP() }})
	upgrade := websocket.New(func(wrapped *websocket.Conn) {
		conn := wrapped.Conn
		defer func() { _ = conn.Close() }()
		id, _ := wrapped.Locals(agentKey{}).(uuid.UUID)
		info, _ := wrapped.Locals(infoKey{}).(core.RequestInfo)
		conn.SetReadLimit(agentMessage)
		stream := &agentStream{Conn: conn}
		done := make(chan struct{})
		defer close(done)
		go func() {
			ticker := time.NewTicker(agentPing)
			defer ticker.Stop()
			for {
				select {
				case <-done:
					return
				case <-ticker.C:
					_ = conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(10*time.Second))
				}
			}
		}()
		err := svc.ServeAgent(core.WithRequestInfo(ctx, info), id, stream)
		code := websocket.CloseNormalClosure
		for _, c := range agentCloses {
			if errors.Is(err, c.why) {
				code = c.code
			}
		}
		if err != nil && code == websocket.CloseNormalClosure {
			log.Infow("Connection of a PC failed", "server_id", id, "error", err)
		}
		_ = conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(code, ""), time.Now().Add(time.Second))
	}, websocket.Config{ReadBufferSize: 32 << 10, WriteBufferSize: 32 << 10})

	api.Get("/agent/connect", limit, func(c fiber.Ctx) error {
		id, err := uuid.Parse(c.Query("server_id"))
		if err != nil {
			return &common.ValidationError{Errors: []types.FieldError{{Field: "server_id", Rule: "uuid"}}}
		}
		err = svc.AgentAllowed(c.Context(), id)
		if errors.Is(err, server.ErrAgentGone) {
			return core.NewError(fiber.StatusNotFound, "server_not_found", "Server ini sudah dihapus dari Jentera")
		}
		if err != nil && !errors.Is(err, server.ErrAgentDisabled) { // that one is a close code
			return err
		}
		c.Locals(agentKey{}, id)
		c.Locals(infoKey{}, core.RequestInfoFrom(c.Context()))
		return upgrade(c)
	})
}

type (
	agentKey struct{}
	infoKey  struct{}
)

// agentStream makes one stream of bytes, a net.Conn, of the binary messages.
type agentStream struct {
	*fastws.Conn
	reader io.Reader // the message that is being read
	closed atomic.Bool
}

func (s *agentStream) Read(p []byte) (int, error) {
	for {
		if s.reader == nil {
			kind, reader, err := s.NextReader()
			if err != nil {
				return 0, err
			}
			if kind != websocket.BinaryMessage {
				continue
			}
			s.reader = reader
		}
		n, err := s.reader.Read(p)
		if errors.Is(err, io.EOF) {
			s.reader, err = nil, nil
			if n == 0 {
				continue
			}
		}
		return n, err
	}
}

// Write is called by one goroutine at a time.
func (s *agentStream) Write(p []byte) (int, error) {
	for sent := 0; sent < len(p); {
		if s.closed.Load() {
			return sent, io.ErrClosedPipe
		}
		part := p[sent:min(len(p), sent+agentMessage)]
		_ = s.SetWriteDeadline(time.Now().Add(agentWrite))
		if err := s.WriteMessage(websocket.BinaryMessage, part); err != nil {
			return sent, err
		}
		sent += len(part)
	}
	return len(p), nil
}

// SetDeadline is for reading only: every write has a deadline of its own.
func (s *agentStream) SetDeadline(t time.Time) error { return s.SetReadDeadline(t) }

// Close ends the stream but not the WebSocket, which still has to say why. It ends a
// blocked read at once, but gives a write a second: after one that failed, the WebSocket
// sends nothing anymore.
func (s *agentStream) Close() error {
	s.closed.Store(true)
	_ = s.SetReadDeadline(time.Unix(1, 0))
	return s.NetConn().SetWriteDeadline(time.Now().Add(time.Second))
}
