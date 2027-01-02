// Package local runs Jentera inside the desktop app as the Local workspace: the same
// modules and API as the server, for one user without a login, with SQLite in place of
// PostgreSQL. Nothing listens on the network; the app talks to it through a RoundTripper.
package local

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/middleware/recover"
	"github.com/gofiber/fiber/v3/middleware/requestid"
	"github.com/google/uuid"
	"github.com/valyala/fasthttp/fasthttputil"
	"gorm.io/gorm"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/mcp"
	"github.com/alphanusa/public_jentera_be/core/server"
	"github.com/alphanusa/public_jentera_be/internal/common"
	commonmw "github.com/alphanusa/public_jentera_be/internal/common/middleware"
	"github.com/alphanusa/public_jentera_be/internal/router"
	"github.com/alphanusa/public_jentera_be/internal/sqlite"
)

const (
	requestTimeout = 60 * time.Second
	stopTimeout    = 5 * time.Second
	maxSessions    = 20 // per server, as SESSION_MAX_PER_SERVER
	auditDays      = 365
	auditDetails   = 30 // days, as AUDIT_DETAIL_DAYS
)

// userID is the same everywhere, because the Local workspace has only one user.
var userID = uuid.MustParse("6c6f6b61-6c00-4000-8000-000000000001")

// Options are what the app decides.
type Options struct {
	// Dir holds the database and the install scripts, and belongs to this workspace only.
	Dir string
	// Key encrypts the SSH keys in the database. The app keeps it in the system's secret
	// storage; with another key the servers have to be registered again.
	Key string
	// Agent is the Jentera Agent release (see scripts/build-agent).
	Agent fs.FS
	// Name is what servers call this Jentera, such as "laptop-dewi".
	Name string
	// User is the name in the audit log and on terminals.
	User string
	// AppCommand is the command that AI apps on this computer run to reach ServeApp.
	AppCommand string
	// Asked hears of the page of the web app that asks the user about a new AI app.
	Asked func(path string)
	// Notify tells the user something that they may want to look at, on a page of the web
	// app. kind is a PushKind of the API. Requests for sudo are events only.
	Notify func(kind, title, body, path string)
}

// Jentera is a running Local workspace.
type Jentera struct {
	app       *fiber.App
	db        *gorm.DB
	listener  *fasthttputil.InmemoryListener
	transport *http.Transport
	tools     *mcp.Server
	stop      context.CancelFunc
}

// Start opens the workspace and connects to its servers.
func Start(options Options) (*Jentera, error) {
	if options.Asked == nil {
		options.Asked = func(string) {}
	}
	if options.Notify == nil {
		options.Notify = func(string, string, string, string) {}
	}
	agent, err := server.LoadAgentFiles(options.Agent)
	if err != nil {
		return nil, err
	}
	vault, err := core.NewVault(options.Key)
	if err != nil {
		return nil, err
	}
	scripts := filepath.Join(options.Dir, "pasang")
	// Scripts of an earlier run. Their commands are gone from the screen.
	if err := os.RemoveAll(scripts); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(scripts, 0o700); err != nil {
		return nil, err
	}
	lifetime, stop := context.WithCancel(context.Background())
	db, err := sqlite.Open(lifetime, filepath.Join(options.Dir, "jentera.db"))
	if err != nil {
		stop()
		return nil, err
	}

	app := fiber.New(fiber.Config{StructValidator: common.NewValidator(), ErrorHandler: common.AppErrorHandler})
	app.Use(recover.New(recover.Config{EnableStackTrace: true, StackTraceHandler: func(c fiber.Ctx, e any) {
		slog.Error("panic", "request_id", c.GetRespHeader(fiber.HeaderXRequestID), "panic", fmt.Sprint(e), "stack", string(debug.Stack()))
	}}))
	app.Use(requestid.New(), commonmw.RequestInfo(), commonmw.RequestTimeout(requestTimeout))
	modules, tools := router.RouterLocal(app, router.Deps{Lifetime: lifetime, DB: db, Vault: vault, Agent: agent}, router.Local{
		Name: serverName(options.Name), User: core.Ref{ID: userID, Name: options.User}, MaxSessions: maxSessions,
		Install:    installer{dir: scripts, windows: runtime.GOOS == "windows"}.command,
		AppCommand: options.AppCommand, Asked: options.Asked, Notify: options.Notify,
	})
	app.All("/*", func(fiber.Ctx) error { return fiber.ErrNotFound })

	j := &Jentera{tools: tools, app: app, db: db, listener: fasthttputil.NewInmemoryListener(), stop: stop}
	j.transport = &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) { return j.listener.Dial() },
		DisableCompression: true, IdleConnTimeout: time.Minute}

	modules.Audit.StartCleanup(lifetime, time.Hour, auditDays, auditDetails)
	if err := modules.Start(lifetime); err != nil {
		return nil, errors.Join(err, j.Close())
	}
	go func() {
		if err := app.Listener(j.listener, fiber.ListenConfig{DisableStartupMessage: true}); err != nil && lifetime.Err() == nil {
			slog.Error("The Local workspace stopped answering", "error", err)
		}
	}()
	return j, nil
}

// RoundTrip answers a request to the API, whatever its host is. An answer to a WebSocket
// request has the connection as its body, as with http.Transport.
func (j *Jentera) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Scheme != "http" {
		r = r.Clone(r.Context())
		r.URL.Scheme = "http"
	}
	return j.transport.RoundTrip(r)
}

// ServeApp speaks MCP with an AI app on this computer, as over stdio, until either side
// closes the stream.
func (j *Jentera) ServeApp(ctx context.Context, stream io.ReadWriteCloser) error {
	return j.tools.Serve(ctx, stream)
}

// Close ends the connections to the servers, whose persistent terminals keep running, and
// closes the database. A process can start only one Jentera.
func (j *Jentera) Close() error {
	j.stop()
	err := j.app.ShutdownWithTimeout(stopTimeout)
	_ = j.listener.Close()
	j.transport.CloseIdleConnections()
	if !core.Background.Wait(stopTimeout) {
		slog.Error("Work of the Local workspace still running, closing anyway")
	}
	pool, poolErr := j.db.DB()
	if poolErr == nil {
		poolErr = pool.Close()
	}
	return errors.Join(err, poolErr)
}

// serverName keeps the characters that install.sh accepts in the name of a Jentera.
func serverName(name string) string {
	var kept []rune
	for _, r := range name {
		letter := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9'
		if letter || len(kept) > 0 && (r == ' ' || r == '.' || r == '_' || r == '-') {
			kept = append(kept, r)
		}
		if len(kept) == 40 {
			break
		}
	}
	if len(kept) == 0 {
		return "Jentera Lokal"
	}
	return string(kept)
}
