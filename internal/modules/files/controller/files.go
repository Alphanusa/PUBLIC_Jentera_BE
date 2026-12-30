package controller

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/files"
	"github.com/alphanusa/public_jentera_be/core/permission"
	"github.com/alphanusa/public_jentera_be/internal/common/types"
	authmw "github.com/alphanusa/public_jentera_be/internal/modules/auth/middleware"
)

type (
	pathBody struct {
		Path string `json:"path" validate:"required,max=4096"`
	}
	pairBody struct {
		From      string `json:"from" validate:"required,max=4096"`
		To        string `json:"to" validate:"required,max=4096"`
		Overwrite bool   `json:"overwrite"`
	}
	chmodBody struct {
		Path string `json:"path" validate:"required,max=4096"`
		Mode string `json:"mode" validate:"required,max=4"`
	}
	deleteBody struct {
		Path      string `json:"path" validate:"required,max=4096"`
		Recursive bool   `json:"recursive"`
	}
	uploadBody struct {
		Path      string `json:"path" validate:"required,max=4096"`
		Size      int64  `json:"size" validate:"min=0"`
		Overwrite bool   `json:"overwrite"`
		Purpose   string `json:"purpose" validate:"max=5000"`
	}
)

// query copies a parameter: Fiber reuses its memory after the request.
func query(c fiber.Ctx, name string) string { return strings.Clone(c.Query(name)) }

// with is a handler for a route with an :id and a body.
func with[T any](message string, f func(ctx context.Context, id uuid.UUID, body T) (any, error)) fiber.Handler {
	return types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		var body T
		if err := c.Bind().Body(&body); err != nil {
			return "", nil, err
		}
		data, err := f(c.Context(), p.Id, body)
		return message, data, err
	})
}

// Register registers the routes for the files of servers. People may go anywhere that the
// OS user may, so no roots are set here.
func Register(api fiber.Router, svc *files.Service, auth *authmw.Auth) {
	router := api.Group("/servers/:id", auth.Require(permission.SessionControl))

	router.Get("/files", types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		list, err := svc.List(c.Context(), p.Id, nil, query(c, "path"))
		return "Isi folder", list, err
	}))
	router.Get("/files/stat", types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		file, err := svc.Stat(c.Context(), p.Id, nil, query(c, "path"))
		return "Keterangan file", file, err
	}))
	router.Get("/files/search", types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		list, err := svc.Search(c.Context(), p.Id, nil, query(c, "path"), query(c, "q"))
		return "Hasil pencarian", list, err
	}))
	router.Get("/files/content", func(c fiber.Ctx) error { return read(c, svc) })
	router.Put("/files/content", types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		match := strings.Trim(strings.TrimPrefix(c.Get(fiber.HeaderIfMatch), "W/"), `"`)
		file, version, err := svc.Write(c.Context(), p.Id, nil, query(c, "path"), c.Request().Body(), match, query(c, "purpose"))
		if err == nil {
			c.Set(fiber.HeaderETag, `"`+version+`"`)
		}
		return "File disimpan", file, err
	}))

	router.Post("/files/mkdir", with("Folder dibuat", func(ctx context.Context, id uuid.UUID, body pathBody) (any, error) {
		return svc.Mkdir(ctx, id, nil, body.Path)
	}))
	router.Post("/files/move", with("Dipindahkan", func(ctx context.Context, id uuid.UUID, body pairBody) (any, error) {
		return svc.Move(ctx, id, nil, body.From, body.To, body.Overwrite)
	}))
	router.Post("/files/copy", with("Disalin", func(ctx context.Context, id uuid.UUID, body pairBody) (any, error) {
		return svc.Copy(ctx, id, nil, body.From, body.To, body.Overwrite)
	}))
	router.Post("/files/chmod", with("Izin file diubah", func(ctx context.Context, id uuid.UUID, body chmodBody) (any, error) {
		return svc.Chmod(ctx, id, nil, body.Path, body.Mode)
	}))
	router.Post("/files/delete", with("Dihapus", func(ctx context.Context, id uuid.UUID, body deleteBody) (any, error) {
		return nil, svc.Delete(ctx, id, nil, body.Path, body.Recursive)
	}))
	start := with("Unggahan dimulai", func(ctx context.Context, id uuid.UUID, body uploadBody) (any, error) {
		return svc.StartUpload(ctx, id, nil, body.Path, body.Size, body.Overwrite, body.Purpose)
	})
	router.Post("/uploads", func(c fiber.Ctx) error {
		c.Status(fiber.StatusCreated)
		return start(c)
	})

	uploads := api.Group("/uploads/:id", auth.Require(permission.SessionControl))
	uploads.Get("/", types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		upload, err := svc.Upload(c.Context(), p.Id)
		return "Unggahan", upload, err
	}))
	uploads.Put("/", types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		offset, err := strconv.ParseInt(c.Query("offset"), 10, 64)
		if err != nil {
			return "", nil, core.NewError(fiber.StatusBadRequest, "validation_error", "offset harus angka")
		}
		upload, err := svc.Chunk(c.Context(), p.Id, offset, c.Request().Body())
		return "Potongan diterima", upload, err
	}))
	uploads.Delete("/", types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		return "Unggahan dibatalkan", nil, svc.CancelUpload(c.Context(), p.Id)
	}))
	uploads.Post("/complete", types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		file, err := svc.CompleteUpload(c.Context(), p.Id)
		return "File diunggah", file, err
	}))
}

// read sends a file, or the part that Range asks for.
func read(c fiber.Ctx, svc *files.Service) error {
	var params types.ParamId
	if err := c.Bind().URI(&params); err != nil {
		return err
	}
	r, err := svc.Open(c.Context(), params.Id, nil, query(c, "path"))
	if err != nil {
		return err
	}
	keep := false
	defer func() {
		if !keep {
			_ = r.Close()
		}
	}()
	disposition := "inline"
	if c.Query("download") == "true" {
		disposition = "attachment"
	}
	size := r.Info.Size
	c.Set(fiber.HeaderContentDisposition, mime.FormatMediaType(disposition, map[string]string{"filename": r.Info.Name}))
	// Never what the file says it is: this is the origin of Jentera itself.
	c.Set(fiber.HeaderContentType, fiber.MIMEOctetStream)
	c.Set(fiber.HeaderCacheControl, "no-store")
	c.Set(fiber.HeaderAcceptRanges, "bytes")

	start, length, ok := span(c.Get(fiber.HeaderRange), size)
	if !ok {
		c.Set(fiber.HeaderContentRange, fmt.Sprintf("bytes */%d", size))
		return fiber.ErrRequestedRangeNotSatisfiable
	}
	if start == 0 {
		svc.Opened(c.Context(), params.Id, r)
	}
	partial := length != size
	if partial {
		c.Status(fiber.StatusPartialContent)
		c.Set(fiber.HeaderContentRange, fmt.Sprintf("bytes %d-%d/%d", start, start+length-1, size))
	} else if size <= files.MaxEdit {
		data, version, err := r.All()
		if err != nil {
			return err
		}
		c.Set(fiber.HeaderETag, `"`+version+`"`)
		return c.Send(data)
	}
	if _, err := r.Seek(start, io.SeekStart); err != nil {
		return err
	}
	keep = true // fasthttp closes it once it was sent
	return c.SendStream(struct {
		io.Reader
		io.Closer
	}{bufio.NewReaderSize(patient{r, c.RequestCtx().Conn()}, readAhead), r}, int(length))
}

// span reads a Range header with one range. Others are ignored, as HTTP allows.
func span(header string, size int64) (start, length int64, ok bool) {
	from, to, found := strings.Cut(strings.TrimPrefix(header, "bytes="), "-")
	if !strings.HasPrefix(header, "bytes=") || !found || strings.Contains(to, ",") {
		return 0, size, true
	}
	end := size - 1
	var err, err2 error
	if from == "" { // the last bytes
		var n int64
		n, err = strconv.ParseInt(to, 10, 64)
		start = max(size-n, 0)
	} else {
		start, err = strconv.ParseInt(from, 10, 64)
		if to != "" {
			end, err2 = strconv.ParseInt(to, 10, 64)
			end = min(end, size-1)
		}
	}
	if errors.Join(err, err2) != nil {
		return 0, size, true
	}
	return start, end - start + 1, start >= 0 && start <= end
}

// patient gives every part of a large file its own time to be sent: the write timeout of
// the server is meant for whole answers.
type patient struct {
	io.Reader
	conn net.Conn
}

const (
	sendTimeout = time.Minute
	// readAhead is many SFTP packets, which are then asked for at the same time.
	readAhead = 512 << 10
)

func (p patient) Read(b []byte) (int, error) {
	_ = p.conn.SetWriteDeadline(time.Now().Add(sendTimeout))
	return p.Reader.Read(b)
}
