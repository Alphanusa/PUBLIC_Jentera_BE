package files

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path"
	"strconv"
	"strings"

	"log/slog"

	"github.com/google/uuid"
	"github.com/pkg/sftp"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/server"
)

// Any is the version for Write that replaces whatever is there.
const Any = "*"

// Write saves data as the file at p. match is the version that is replaced: "" when there
// must be no such file yet. purpose says what the file is for, in the audit log.
func (s *Service) Write(ctx context.Context, id uuid.UUID, roots []string, p string, data []byte, match, purpose string) (*File, string, error) {
	if len(data) > MaxEdit {
		return nil, "", errTooLarge
	}
	c, release, err := s.open(ctx, id)
	if err != nil {
		return nil, "", err
	}
	defer release()
	if p, err = c.resolve(p, roots); err != nil {
		return nil, "", known(err)
	}
	old, err := c.replaceable(p, match != "")
	if err != nil {
		return nil, "", known(err)
	}
	if match != "" && match != Any {
		if err := c.check(old, p, match); err != nil {
			return nil, "", known(err)
		}
	}
	if err := c.write(p, data, old); err != nil {
		return nil, "", known(err)
	}
	s.record(ctx, id, "file.write", map[string]any{"path": p, "size": len(data), "purpose": purpose})
	f, err := c.lookup(p)
	return f, versionOf(data), known(err)
}

// replaceable returns what is at p, nil for nothing, or why a file cannot go there.
func (c *client) replaceable(p string, overwrite bool) (os.FileInfo, error) {
	old, err := c.Lstat(p)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil, nil //nolint:nilnil // nothing there
	case err != nil:
		return nil, err
	case !overwrite:
		return nil, errExists
	case !old.Mode().IsRegular():
		return nil, errNotFile
	}
	return old, nil
}

func (c *client) check(old os.FileInfo, p, version string) error {
	if old == nil || old.Size() > MaxEdit {
		return errChanged
	}
	r, err := c.openFile(p, nil)
	if err != nil {
		return err
	}
	defer func() { _ = r.File.Close() }()
	_, now, err := r.All()
	if err == nil && now != version {
		err = errChanged
	}
	return err
}

func beside(p string) string {
	return path.Join(path.Dir(p), ".jentera-"+core.RandomToken()[:12]+".tmp")
}

// write puts data beside p first, so that nobody ever sees half a file.
func (c *client) write(p string, data []byte, old os.FileInfo) error {
	temporary := beside(p)
	if err := c.save(temporary, data, os.O_CREATE|os.O_EXCL|os.O_WRONLY); err != nil {
		return err
	}
	if old != nil && !c.sameOwner(temporary, old) {
		// Only the owner's file can stay the owner's, so this one is written over.
		_ = c.Remove(temporary)
		return c.save(p, data, os.O_TRUNC|os.O_WRONLY)
	}
	return c.place(temporary, p, old)
}

func (c *client) save(p string, data []byte, flags int) error {
	file, err := c.OpenFile(p, flags)
	if err != nil {
		return err
	}
	_, err = file.ReadFrom(bytes.NewReader(data))
	if e := file.Close(); err == nil {
		err = e
	}
	if err != nil && flags&os.O_CREATE != 0 {
		_ = c.Remove(p)
	}
	return err
}

func (c *client) sameOwner(p string, old os.FileInfo) bool {
	info, err := c.Lstat(p)
	if err != nil {
		return true // the rename will tell
	}
	a, okA := info.Sys().(*sftp.FileStat)
	b, okB := old.Sys().(*sftp.FileStat)
	return !okA || !okB || a.UID == b.UID && a.GID == b.GID
}

// place renames a finished file to p, with the mode of old, which it replaces.
func (c *client) place(temporary, p string, old os.FileInfo) (err error) {
	if old != nil && !c.windows() {
		err = c.Chmod(temporary, old.Mode())
	}
	if err == nil {
		err = c.rename(temporary, p, old != nil)
	}
	if err != nil {
		_ = c.Remove(temporary)
	}
	return err
}

func (c *client) rename(from, to string, overwrite bool) error {
	if overwrite {
		return c.PosixRename(from, to)
	}
	return c.Rename(from, to)
}

// Mkdir makes a folder.
func (s *Service) Mkdir(ctx context.Context, id uuid.UUID, roots []string, p string) (*File, error) {
	return s.change(ctx, id, "file.mkdir", nil, func(c *client) (string, error) {
		p, err := c.resolve(p, roots)
		if err != nil {
			return "", err
		}
		if _, err := c.replaceable(p, false); err != nil {
			return "", err
		}
		return p, c.Mkdir(p)
	})
}

// change runs f and answers with what is then at the path that it returns.
func (s *Service) change(ctx context.Context, id uuid.UUID, action string, details map[string]any, f func(*client) (string, error)) (*File, error) {
	c, release, err := s.open(ctx, id)
	if err != nil {
		return nil, err
	}
	defer release()
	p, err := f(c)
	if err != nil {
		return nil, known(err)
	}
	if details == nil {
		details = map[string]any{}
	}
	details["path"] = p
	s.record(ctx, id, action, details)
	file, err := c.lookup(p)
	return file, known(err)
}

// pair checks both ends of a move or copy. Only a file can be overwritten.
func (c *client) pair(roots []string, from, to string, overwrite bool) (string, string, error) {
	from, err := c.entry(from, roots)
	if err != nil {
		return "", "", err
	}
	if _, err := c.Lstat(from); err != nil {
		return "", "", err
	}
	if to, err = c.entry(to, roots); err != nil {
		return "", "", err
	}
	old, err := c.Lstat(to)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return "", "", err
	case !overwrite || old.IsDir():
		return "", "", errExists
	}
	if strings.HasPrefix(to+"/", from+"/") {
		return "", "", core.NewError(400, "validation_error", "Tujuannya tidak boleh di dalam folder itu sendiri")
	}
	return from, to, nil
}

// Move renames a file or folder.
func (s *Service) Move(ctx context.Context, id uuid.UUID, roots []string, from, to string, overwrite bool) (*File, error) {
	details := map[string]any{}
	return s.change(ctx, id, "file.move", details, func(c *client) (string, error) {
		from, to, err := c.pair(roots, from, to, overwrite)
		if err == nil && c.keep(from, roots) {
			err = errPermission
		}
		if err != nil {
			return "", err
		}
		details["from"] = from
		return to, c.rename(from, to, overwrite)
	})
}

// Copy copies a file, or a folder with everything in it. Symlinks stay symlinks.
func (s *Service) Copy(ctx context.Context, id uuid.UUID, roots []string, from, to string, overwrite bool) (*File, error) {
	details := map[string]any{}
	return s.change(ctx, id, "file.copy", details, func(c *client) (string, error) {
		from, to, err := c.pair(roots, from, to, overwrite)
		if err != nil {
			return "", err
		}
		details["from"] = from
		if c.windows() {
			return to, c.run(ctx, server.ExecInput{Script: "$ErrorActionPreference = 'Stop'; Copy-Item -LiteralPath $env:JENTERA_FROM -Destination $env:JENTERA_TO -Recurse -Force",
				Env: map[string]string{"JENTERA_FROM": windowsPath(from), "JENTERA_TO": windowsPath(to)}})
		}
		return to, c.run(ctx, server.ExecInput{Argv: []string{"cp", "-a", "-T", "--", from, to}, Env: map[string]string{"LC_ALL": "C"}})
	})
}

func windowsPath(p string) string {
	return strings.ReplaceAll(strings.TrimPrefix(p, "/"), "/", `\`)
}

// run does on the server what would take SFTP a round trip for every file. It goes on
// when the person leaves, because half a copy helps nobody.
func (c *client) run(ctx context.Context, in server.ExecInput) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), longestWork)
	defer cancel()
	var problem limited
	code, err := c.conn.Exec(ctx, in, io.Discard, &problem)
	if err != nil || code == 0 {
		return err
	}
	text := problem.String()
	slog.Warn("A file command failed", "code", code, "output", text)
	if strings.Contains(text, "Permission denied") || strings.Contains(text, "PermissionDenied") {
		return errPermission
	}
	return errors.New("exit code " + strconv.Itoa(code))
}

// limited keeps the first 4 KiB.
type limited struct{ bytes.Buffer }

func (l *limited) Write(p []byte) (int, error) {
	if room := 4<<10 - l.Len(); room > 0 {
		l.Buffer.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

// Chmod changes the permission bits of a file on Linux.
func (s *Service) Chmod(ctx context.Context, id uuid.UUID, roots []string, p, mode string) (*File, error) {
	return s.change(ctx, id, "file.chmod", map[string]any{"mode": mode}, func(c *client) (string, error) {
		if c.windows() {
			return "", core.Conflict("unsupported", "Windows tidak memakai mode file seperti ini")
		}
		bits, err := strconv.ParseUint(mode, 8, 32)
		if err != nil || bits > 0o777 {
			return "", core.NewError(400, "validation_error", "Mode harus seperti 0644")
		}
		p, err := c.resolve(p, roots)
		if err != nil {
			return "", err
		}
		return p, c.Chmod(p, os.FileMode(bits))
	})
}

// keep says that p must not be moved or deleted: a whole disk, the home folder, or a root.
func (c *client) keep(p string, roots []string) bool {
	home, err := c.RealPath(".")
	if err != nil || p == "/" || c.windows() && strings.Count(p, "/") < 2 {
		return true
	}
	for _, root := range append([]string{home}, roots...) {
		if strings.HasPrefix(strings.ToLower(path.Clean(root))+"/", strings.ToLower(p)+"/") {
			return true
		}
	}
	return false
}

// Delete removes a file, a symlink but not its target, or a folder. A folder that holds
// something needs recursive.
func (s *Service) Delete(ctx context.Context, id uuid.UUID, roots []string, p string, recursive bool) error {
	c, release, err := s.open(ctx, id)
	if err != nil {
		return err
	}
	defer release()
	if p, err = c.entry(p, roots); err != nil {
		return known(err)
	}
	if c.keep(p, roots) {
		return core.Conflict("file_permission_denied", "Folder ini tidak bisa dihapus dari Jentera")
	}
	if err := c.remove(ctx, p, recursive); err != nil {
		return known(err)
	}
	s.record(ctx, id, "file.delete", map[string]any{"path": p, "recursive": recursive})
	return nil
}

func (c *client) remove(ctx context.Context, p string, recursive bool) error {
	info, err := c.Lstat(p)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return c.Remove(p)
	}
	inside, err := c.ReadDirContext(ctx, p)
	if err != nil {
		return err
	}
	switch {
	case len(inside) == 0:
		return c.RemoveDirectory(p)
	case !recursive:
		return errNotEmpty
	case !c.windows():
		return c.run(ctx, server.ExecInput{Argv: []string{"rm", "-rf", "--", p}, Env: map[string]string{"LC_ALL": "C"}})
	}
	// ReadDir does not follow links, so nothing outside p is touched.
	for _, info := range inside {
		if err := c.remove(ctx, path.Join(p, info.Name()), true); err != nil {
			return err
		}
	}
	return c.RemoveDirectory(p)
}
