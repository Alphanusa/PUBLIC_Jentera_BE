package files

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/pkg/sftp"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/server"
)

// idle is how long an unused SFTP connection stays open.
const idle = 2 * time.Minute

// client is one SFTP connection to a server, shared by everything that needs it.
type client struct {
	*sftp.Client
	conn  *server.Conn
	users int
	timer *time.Timer // closes it when users is 0
}

// open returns the server's SFTP connection. Call release when done.
func (s *Service) open(ctx context.Context, id uuid.UUID) (c *client, release func(), err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c = s.clients[id]
	if c == nil {
		s.mu.Unlock()
		c, err = s.dial(ctx, id)
		s.mu.Lock()
		if err != nil {
			return nil, nil, err
		}
		if other := s.clients[id]; other != nil { // somebody was faster
			go c.close()
			c = other
		} else {
			s.clients[id] = c
			go s.forget(id, c)
		}
	}
	c.users++
	if c.timer != nil {
		c.timer.Stop()
		c.timer = nil
	}
	return c, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if c.users--; c.users == 0 {
			c.timer = time.AfterFunc(idle, c.close)
		}
	}, nil
}

func (s *Service) dial(ctx context.Context, id uuid.UUID) (*client, error) {
	conn, err := s.servers.Dial(ctx, id)
	if err != nil {
		return nil, err
	}
	c, err := sftp.NewClient(conn.Client, sftp.UseConcurrentWrites(true))
	if err != nil {
		_ = conn.Close()
		slog.Warn("Opening SFTP failed", "server_id", id, "error", err)
		return nil, core.NewError(http.StatusBadGateway, "file_failed", "Server ini tidak menyediakan SFTP")
	}
	return &client{Client: c, conn: conn}, nil
}

func (c *client) close() {
	_ = c.Client.Close()
	_ = c.conn.Close()
}

// forget drops a connection that ended, so that the next one opens a new one.
func (s *Service) forget(id uuid.UUID, c *client) {
	_ = c.Wait()
	c.close()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.clients[id] == c {
		delete(s.clients, id)
	}
}

func (c *client) windows() bool { return c.conn.Platform == server.PlatformWindows }

var (
	errNotFound   = core.NewError(http.StatusNotFound, "file_not_found", "File atau folder itu tidak ada")
	errPermission = core.Conflict("file_permission_denied", "Tidak punya izin untuk file atau folder ini")
	errExists     = core.Conflict("file_exists", "Sudah ada file atau folder dengan nama itu")
	errChanged    = core.Conflict("file_changed", "File ini sudah berubah sejak dibuka")
	errNotFile    = core.Conflict("not_a_file", "Ini bukan file biasa")
	errNotFolder  = core.Conflict("not_a_directory", "Ini bukan folder")
	errNotEmpty   = core.Conflict("directory_not_empty", "Folder ini masih berisi")
	errTooLarge   = core.NewError(http.StatusRequestEntityTooLarge, "file_too_large", "File terlalu besar")
	errBadPath    = core.NewError(http.StatusBadRequest, "validation_error", "Path harus lengkap, diawali /")
)

// known turns what SFTP says into an answer for people.
func known(err error) error {
	var already *core.APIError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &already):
		return err
	case errors.Is(err, os.ErrNotExist):
		return errNotFound
	case errors.Is(err, os.ErrPermission):
		return errPermission
	case errors.Is(err, os.ErrExist):
		return errExists
	case errors.Is(err, sftp.ErrSSHFxConnectionLost):
		return core.Conflict("server_not_connected", "Koneksi ke server terputus")
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return err
	}
	slog.Warn("A file operation failed", "error", err)
	return core.NewError(http.StatusBadGateway, "file_failed", "Server menolak atau gagal mengerjakannya")
}

// clean checks a path from outside.
func (c *client) clean(p string) (string, error) {
	if c.windows() {
		p = strings.ReplaceAll(p, `\`, "/")
	}
	if !strings.HasPrefix(p, "/") || strings.ContainsRune(p, 0) || len(p) > 4096 {
		return "", errBadPath
	}
	return path.Clean(p), nil
}

// resolve returns where p really is and checks it against roots, so that a symlink cannot
// lead out of them. "" is the home folder. p itself may be missing, its folder may not.
func (c *client) resolve(p string, roots []string) (string, error) {
	if p == "" {
		home, err := c.RealPath(".")
		if err != nil {
			return "", err
		}
		p = home
	}
	p, err := c.clean(p)
	if err != nil {
		return "", err
	}
	if p, err = c.real(p); err != nil {
		return "", err
	}
	return p, c.within(p, roots)
}

// entry is resolve for what p names itself: a symlink is not followed.
func (c *client) entry(p string, roots []string) (string, error) {
	p, err := c.clean(p)
	if err != nil {
		return "", err
	}
	if p == "/" {
		return p, c.within(p, roots)
	}
	folder, err := c.real(path.Dir(p))
	if err != nil {
		return "", err
	}
	p = path.Join(folder, path.Base(p))
	return p, c.within(p, roots)
}

// real resolves symlinks one by one: not every SFTP server's realpath does.
func (c *client) real(p string) (string, error) {
	done, rest := "/", strings.Split(strings.Trim(p, "/"), "/")
	for links := 0; len(rest) > 0; {
		name := rest[0]
		rest = rest[1:]
		switch name {
		case "", ".":
			continue
		case "..":
			done = path.Dir(done)
			continue
		}
		next := path.Join(done, name)
		info, err := c.Lstat(next)
		if errors.Is(err, os.ErrNotExist) && len(rest) == 0 {
			return next, nil
		}
		if err != nil {
			return "", err
		}
		if info.Mode()&os.ModeSymlink == 0 {
			done = next
			continue
		}
		if links++; links > 40 {
			return "", errNotFound
		}
		target, err := c.ReadLink(next)
		if err != nil {
			return "", err
		}
		if c.windows() {
			target = strings.ReplaceAll(target, `\`, "/")
			if len(target) > 1 && target[1] == ':' {
				target = "/" + target
			}
		}
		if strings.HasPrefix(target, "/") {
			done = "/"
		}
		rest = append(strings.Split(strings.Trim(target, "/"), "/"), rest...)
	}
	return done, nil
}

// within refuses p unless one of roots holds it. No roots means no limit.
func (c *client) within(p string, roots []string) error {
	if len(roots) == 0 {
		return nil
	}
	if c.windows() {
		p = strings.ToLower(p)
	}
	for _, root := range roots {
		root, err := c.clean(root)
		if err != nil {
			continue
		}
		if root, err = c.real(root); err != nil {
			continue
		}
		if c.windows() {
			root = strings.ToLower(root)
		}
		if p == root || strings.HasPrefix(p, strings.TrimSuffix(root, "/")+"/") {
			return nil
		}
	}
	return core.Conflict("file_permission_denied", "Path ini di luar folder yang diizinkan")
}
