// Package files works with the files of servers over SFTP, as the OS user that Jentera
// signs in with.
//
// Every operation takes roots, the folders that the caller may use; none means all. They
// keep an AI to its project, but are no wall: whoever can also run commands there is that
// same OS user.
package files

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/pkg/sftp"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/audit"
	"github.com/alphanusa/public_jentera_be/core/server"
)

const (
	// MaxEdit is the largest file that has a version and that Write takes.
	MaxEdit = 2 << 20

	maxList     = 5000
	maxFound    = 200
	searchTime  = 10 * time.Second
	parallel    = 16
	longestWork = 100 * time.Second
)

// Servers opens SSH connections; server.Service satisfies it.
type Servers interface {
	Name(ctx context.Context, id uuid.UUID) (string, error)
	Dial(ctx context.Context, id uuid.UUID) (*server.Conn, error)
}

// Service works with files on any server.
type Service struct {
	servers Servers
	audit   *audit.Service

	mu      sync.Mutex
	clients map[uuid.UUID]*client
	uploads map[uuid.UUID]*upload
}

func New(servers Servers, audit *audit.Service) *Service {
	return &Service{servers: servers, audit: audit, clients: map[uuid.UUID]*client{}, uploads: map[uuid.UUID]*upload{}}
}

// File describes a file or folder.
type File struct {
	Name       string    `json:"name"`
	Path       string    `json:"path"`
	Type       string    `json:"type"`
	Size       int64     `json:"size"`
	Mode       string    `json:"mode"`
	ModifiedAt time.Time `json:"modified_at"`
	Target     *string   `json:"target"`
	TargetType *string   `json:"target_type"`
}

const (
	typeFile      = "file"
	typeDirectory = "directory"
	typeSymlink   = "symlink"
	typeOther     = "other"
)

func typeOf(mode os.FileMode) string {
	switch {
	case mode.IsRegular():
		return typeFile
	case mode.IsDir():
		return typeDirectory
	case mode&os.ModeSymlink != 0:
		return typeSymlink
	}
	return typeOther
}

// describe looks up the target too when p is a symlink.
func (c *client) describe(p string, info os.FileInfo) File {
	mode := uint32(info.Mode().Perm())
	if stat, ok := info.Sys().(*sftp.FileStat); ok {
		mode = stat.Mode & 0o7777
	}
	f := File{Name: path.Base(p), Path: p, Type: typeOf(info.Mode()), Size: info.Size(), Mode: "0" + strconv.FormatUint(uint64(mode), 8), ModifiedAt: info.ModTime()}
	if f.Type == typeSymlink {
		if target, err := c.ReadLink(p); err == nil {
			f.Target = &target
		}
		if info, err := c.Client.Stat(p); err == nil {
			kind := typeOf(info.Mode())
			f.TargetType = &kind
		}
	}
	return f
}

func (c *client) lookup(p string) (*File, error) {
	info, err := c.Lstat(p)
	if err != nil {
		return nil, err
	}
	f := c.describe(p, info)
	return &f, nil
}

// List is what a folder holds, or what a search found.
type List struct {
	Path      string `json:"path"`
	Entries   []File `json:"entries"`
	Truncated bool   `json:"truncated"`
}

// List returns what is in the folder at p, "" for the home folder.
func (s *Service) List(ctx context.Context, id uuid.UUID, roots []string, p string) (*List, error) {
	c, release, err := s.open(ctx, id)
	if err != nil {
		return nil, err
	}
	defer release()
	if p, err = c.resolve(p, roots); err != nil {
		return nil, known(err)
	}
	if err := c.folder(p); err != nil {
		return nil, known(err)
	}
	infos, err := c.ReadDirContext(ctx, p)
	if err != nil {
		return nil, known(err)
	}
	order := func(aFolder, bFolder bool, a, b string) int {
		if aFolder != bFolder {
			if aFolder {
				return -1
			}
			return 1
		}
		if n := strings.Compare(strings.ToLower(a), strings.ToLower(b)); n != 0 {
			return n
		}
		return strings.Compare(a, b)
	}
	slices.SortFunc(infos, func(a, b os.FileInfo) int { return order(a.IsDir(), b.IsDir(), a.Name(), b.Name()) })
	list := &List{Path: p, Truncated: len(infos) > maxList}
	infos = infos[:min(len(infos), maxList)]
	list.Entries = make([]File, len(infos))
	each(len(infos), func(i int) { list.Entries[i] = c.describe(path.Join(p, infos[i].Name()), infos[i]) })
	slices.SortStableFunc(list.Entries, func(a, b File) int { return order(a.folder(), b.folder(), a.Name, b.Name) })
	return list, nil
}

func (f File) folder() bool {
	return f.Type == typeDirectory || f.TargetType != nil && *f.TargetType == typeDirectory
}

func (c *client) folder(p string) error {
	info, err := c.Client.Stat(p)
	if err == nil && !info.IsDir() {
		err = errNotFolder
	}
	return err
}

// each calls f for 0 to n-1, some at the same time.
func each(n int, f func(i int)) {
	var wg sync.WaitGroup
	slots := make(chan struct{}, parallel)
	for i := range n {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			f(i)
		})
	}
	wg.Wait()
}

// Stat describes what is at p. A symlink is not followed.
func (s *Service) Stat(ctx context.Context, id uuid.UUID, roots []string, p string) (*File, error) {
	c, release, err := s.open(ctx, id)
	if err != nil {
		return nil, err
	}
	defer release()
	if p, err = c.entry(p, roots); err != nil {
		return nil, known(err)
	}
	f, err := c.lookup(p)
	return f, known(err)
}

// Search finds names that contain q in the folder at p and below, without following
// symlinks.
func (s *Service) Search(ctx context.Context, id uuid.UUID, roots []string, p, q string) (*List, error) {
	c, release, err := s.open(ctx, id)
	if err != nil {
		return nil, err
	}
	defer release()
	if p, err = c.resolve(p, roots); err != nil {
		return nil, known(err)
	}
	if err := c.folder(p); err != nil {
		return nil, known(err)
	}
	list, end := &List{Path: p, Entries: []File{}}, time.Now().Add(searchTime)
	q = strings.ToLower(q)
	var mu sync.Mutex
	// One level of folders after the other.
	for level := []string{p}; len(level) > 0 && !list.Truncated; {
		var next []string
		each(len(level), func(i int) {
			mu.Lock()
			stop := list.Truncated || time.Now().After(end) || ctx.Err() != nil
			list.Truncated = stop
			mu.Unlock()
			if stop {
				return
			}
			infos, err := c.ReadDirContext(ctx, level[i])
			if err != nil {
				return // not readable, or gone meanwhile
			}
			for _, info := range infos {
				found := path.Join(level[i], info.Name())
				var match *File
				if strings.Contains(strings.ToLower(info.Name()), q) {
					f := c.describe(found, info)
					match = &f
				}
				mu.Lock()
				if match != nil {
					if len(list.Entries) < maxFound {
						list.Entries = append(list.Entries, *match)
					} else {
						list.Truncated = true
					}
				}
				if info.IsDir() {
					next = append(next, found)
				}
				mu.Unlock()
			}
		})
		level = next
	}
	slices.SortFunc(list.Entries, func(a, b File) int { return strings.Compare(a.Path, b.Path) })
	return list, nil
}

// Reader is an open file. Close it.
type Reader struct {
	*sftp.File
	Info    File
	release func()
}

func (r *Reader) Close() error {
	defer r.release()
	return r.File.Close()
}

// Open opens the file at p to read it in any size.
func (s *Service) Open(ctx context.Context, id uuid.UUID, roots []string, p string) (*Reader, error) {
	c, release, err := s.open(ctx, id)
	if err != nil {
		return nil, err
	}
	r, err := c.openFile(p, roots)
	if err != nil {
		release()
		return nil, known(err)
	}
	r.release = release
	return r, nil
}

func (c *client) openFile(p string, roots []string) (*Reader, error) {
	p, err := c.resolve(p, roots)
	if err != nil {
		return nil, err
	}
	info, err := c.lookup(p)
	if err != nil {
		return nil, err
	}
	if info.Type != typeFile { // opening a FIFO would wait forever
		return nil, errNotFile
	}
	file, err := c.Client.Open(p)
	if err != nil {
		return nil, err
	}
	return &Reader{File: file, Info: *info}, nil
}

// Opened writes in the audit log that the person in ctx read a file.
func (s *Service) Opened(ctx context.Context, id uuid.UUID, r *Reader) {
	s.record(ctx, id, "file.read", map[string]any{"path": r.Info.Path, "size": r.Info.Size})
}

// Content is a part of a file.
type Content struct {
	File File   `json:"file"`
	Data []byte `json:"data"`
	// Version changes with the content; Write takes it. "" for files over MaxEdit.
	Version string `json:"version"`
}

// Read returns at most limit bytes of the file at p from offset.
func (s *Service) Read(ctx context.Context, id uuid.UUID, roots []string, p string, offset int64, limit int) (*Content, error) {
	r, err := s.Open(ctx, id, roots, p)
	if err != nil {
		return nil, err
	}
	defer func() { _ = r.Close() }()
	content := &Content{File: r.Info}
	if r.Info.Size <= MaxEdit {
		all, version, err := r.All()
		if err != nil {
			return nil, err
		}
		content.Version = version
		start := min(max(offset, 0), int64(len(all)))
		content.Data = all[start:min(start+int64(max(limit, 0)), int64(len(all)))]
	} else {
		content.Data = make([]byte, max(min(limit, MaxEdit), 0))
		n, err := r.ReadAt(content.Data, max(offset, 0))
		if err != nil && err != io.EOF { //nolint:errorlint // as io.ReaderAt says
			return nil, known(err)
		}
		content.Data = content.Data[:n]
	}
	s.Opened(ctx, id, r)
	return content, nil
}

// All reads a file of at most MaxEdit and returns its version too.
func (r *Reader) All() (data []byte, version string, err error) {
	data, err = io.ReadAll(io.LimitReader(r, MaxEdit+1))
	if err == nil && len(data) > MaxEdit {
		err = errTooLarge // it grew
	}
	return data, versionOf(data), known(err)
}

func versionOf(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func (s *Service) record(ctx context.Context, id uuid.UUID, action string, details map[string]any) {
	ctx = context.WithoutCancel(ctx)
	name, _ := s.servers.Name(ctx, id)
	if details["purpose"] == "" {
		delete(details, "purpose")
	}
	s.audit.Record(ctx, audit.Entry{Action: action, Server: core.Ref{ID: id, Name: name}, Details: details})
}
