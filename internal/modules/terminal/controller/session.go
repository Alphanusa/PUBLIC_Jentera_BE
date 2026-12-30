package controller

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"strconv"
	"sync"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/permission"
	"github.com/alphanusa/public_jentera_be/core/terminal"
	"github.com/alphanusa/public_jentera_be/internal/common"
	"github.com/alphanusa/public_jentera_be/internal/common/types"
	authmw "github.com/alphanusa/public_jentera_be/internal/modules/auth/middleware"
	repository "github.com/alphanusa/public_jentera_be/internal/modules/terminal/repository"

	"github.com/gofiber/contrib/v3/websocket"
	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
)

type listQuery struct {
	types.PaginationQuery
	ServerID     uuid.UUID `query:"server_id"`
	Active       *bool     `query:"active"`
	ProjectID    uuid.UUID `query:"project_id"`
	ChatID       uuid.UUID `query:"chat_id"`
	ConnectionID uuid.UUID `query:"connection_id"`
	Origin       string    `query:"origin" validate:"omitempty,oneof=manual ai pc"`
}

type postSession struct {
	ServerID         uuid.UUID `json:"server_id" validate:"required"`
	Name             string    `json:"name" validate:"required,max=100"`
	Purpose          string    `json:"purpose" validate:"max=5000"`
	WorkingDirectory string    `json:"working_directory" validate:"omitempty,startswith=/,max=4096"`
	Cols             int       `json:"cols" validate:"omitempty,min=2,max=500"`
	Rows             int       `json:"rows" validate:"omitempty,min=1,max=200"`
}

type postControl struct {
	Action string `json:"action" validate:"required,oneof=take release"`
	Note   string `json:"note" validate:"max=500"`
}

// Register registers the session routes. Terminals that browsers watch end with ctx.
func Register(ctx context.Context, api fiber.Router, svc *terminal.Service, repo *repository.Repository, auth *authmw.Auth) {
	router := api.Group("/sessions")
	read, control := auth.Require(permission.SessionRead), auth.Require(permission.SessionControl)

	router.Get("/", read, func(c fiber.Ctx) error {
		var query listQuery
		if err := c.Bind().Query(&query); err != nil {
			return err
		}
		page, err := repo.Page(c.Context(), terminal.Filter{ServerID: query.ServerID, Active: query.Active,
			ProjectID: query.ProjectID, ChatID: query.ChatID, ConnectionID: query.ConnectionID, Origin: query.Origin}, &query.PaginationQuery)
		if err != nil {
			return err
		}
		return c.JSON(types.Response{Message: "Daftar sesi", Data: svc.Views(c.Context(), page.Items), Meta: page.Meta})
	})

	router.Post("/", control, func(c fiber.Ctx) error {
		var body postSession
		if err := c.Bind().Body(&body); err != nil {
			return err
		}
		session, err := svc.Create(c.Context(), terminal.Input{ServerID: body.ServerID, Name: body.Name, Purpose: body.Purpose, WorkingDirectory: body.WorkingDirectory, Cols: body.Cols, Rows: body.Rows})
		if err != nil {
			return err
		}
		return c.Status(fiber.StatusCreated).JSON(types.Response{Message: "Terminal dibuka", Data: session})
	})

	router.Get("/:id", read, types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		session, err := svc.Get(c.Context(), p.Id)
		return "Detail sesi", session, err
	}))

	router.Post("/:id/control", control, types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		var body postControl
		if err := c.Bind().Body(&body); err != nil {
			return "", nil, err
		}
		if body.Action == "take" {
			session, err := svc.Take(c.Context(), p.Id, body.Note)
			return "Kendali diambil", session, err
		}
		session, err := svc.Release(c.Context(), p.Id, body.Note)
		return "Kendali dilepas", session, err
	}))

	router.Post("/:id/interrupt", control, types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		session, err := svc.Interrupt(c.Context(), p.Id)
		return "Ctrl+C dikirim", session, err
	}))

	router.Post("/:id/terminate", control, types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		session, err := svc.Terminate(c.Context(), p.Id)
		return "Terminal diakhiri", session, err
	}))

	// The upgrade runs after this handler returned, so the terminal travels in Locals.
	socket := auth.Socket(ctx, []string{permission.SessionRead}, watch)
	router.Get("/:id/terminal", read, func(c fiber.Ctx) error {
		var params types.ParamId
		if err := c.Bind().URI(&params); err != nil {
			return err
		}
		t, err := svc.Terminal(c.Context(), params.Id)
		if err != nil {
			return err
		}
		after, err := strconv.ParseUint(c.Query("after", "0"), 10, 64)
		if err != nil {
			return &common.ValidationError{Errors: []types.FieldError{{Field: "after", Rule: "number"}}}
		}
		c.Locals(authmw.SocketValue{}, view{t, c.Query("stream"), after})
		return socket(c)
	})
}

// view is a terminal and what the browser already has of it.
type view struct {
	terminal *terminal.Terminal
	stream   string
	after    uint64
}

type message struct {
	Type    string            `json:"type"`
	Stream  string            `json:"stream,omitempty"`
	Offset  *uint64           `json:"offset,omitempty"`
	End     *uint64           `json:"end,omitempty"`
	Reset   *bool             `json:"reset,omitempty"`
	Session *terminal.Session `json:"session,omitempty"`
	Code    string            `json:"code,omitempty"`
	Message string            `json:"message,omitempty"`
}

// watch serves one browser; the messages are in docs/websocket.md.
func watch(s *authmw.Socket, value any) {
	v := value.(view)
	ctx, cancel := context.WithCancel(s.Context)
	var sending sync.WaitGroup
	defer sending.Wait()
	defer cancel()
	sending.Go(func() { send(ctx, s, v) })

	for {
		kind, data, err := s.ReadMessage()
		if err != nil {
			return
		}
		err = receive(s, v.terminal, kind, data)
		var known *core.APIError
		if errors.As(err, &known) {
			err = s.SendJSON(message{Type: "error", Code: known.Code, Message: known.Message})
		}
		if err != nil {
			return
		}
	}
}

func send(ctx context.Context, s *authmw.Socket, v view) {
	session, revision := v.terminal.Snapshot()
	offset, end, continues := v.terminal.Position(v.stream, v.after)
	reset := !continues
	if s.SendJSON(message{Type: "hello", Stream: v.terminal.Stream, Offset: &offset, End: &end, Reset: &reset, Session: session}) != nil {
		return
	}
	for {
		update, now, err := v.terminal.Next(ctx, offset, revision)
		if errors.Is(err, terminal.ErrGone) {
			s.End(authmw.CloseGone, "session deleted")
		}
		if err != nil {
			return
		}
		revision = now
		switch {
		case update.Session != nil:
			err = s.SendJSON(message{Type: "session", Session: update.Session})
		case update.Lost:
			offset = update.Offset
			err = s.SendJSON(message{Type: "reset", Offset: &update.Offset, End: &update.End})
		default:
			offset += uint64(len(update.Output))
			err = s.Send(websocket.BinaryMessage, append(binary.BigEndian.AppendUint64(make([]byte, 0, 8+len(update.Output)), update.Offset), update.Output...))
		}
		if err != nil {
			return
		}
	}
}

var (
	errBadMessage   = core.NewError(fiber.StatusBadRequest, "bad_message", "Pesan tidak dikenal")
	errNotInControl = core.Conflict("not_in_control", "Kamu tidak sedang memegang kendali")
)

func receive(s *authmw.Socket, t *terminal.Terminal, kind int, data []byte) error {
	id := s.Identity()
	if kind == websocket.BinaryMessage {
		if !id.Permissions.Has(permission.SessionControl) {
			return errNotInControl
		}
		return t.Input(id.User, data)
	}
	var resize struct {
		Type       string
		Cols, Rows int
	}
	if json.Unmarshal(data, &resize) != nil || resize.Type != "resize" || resize.Cols < 2 || resize.Cols > 500 || resize.Rows < 1 || resize.Rows > 200 {
		return errBadMessage
	}
	if !id.Permissions.Has(permission.SessionControl) {
		return errNotInControl
	}
	return t.Resize(s.Context, id.User, resize.Cols, resize.Rows)
}
