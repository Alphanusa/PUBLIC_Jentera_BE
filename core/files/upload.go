package files

import (
	"context"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/alphanusa/public_jentera_be/core"
)

const (
	// ChunkSize is the largest part of an upload.
	ChunkSize  = 1 << 20
	maxUpload  = 10 << 30
	uploadIdle = time.Hour
	maxUploads = 20 // per person
)

// upload is a large file on its way, in a temporary file beside its place.
// shortcut: kept in memory, a restart of Jentera loses them and leaves the temporary
// files, store them when people upload for hours.
type upload struct {
	id, serverID uuid.UUID
	owner        uuid.UUID
	path         string
	temporary    string
	size         int64
	overwrite    bool
	purpose      string

	mu       sync.Mutex // one chunk at a time
	received int64
	expires  time.Time
	timer    *time.Timer
	over     bool
}

// Upload is an upload as the API shows it.
type Upload struct {
	ID        uuid.UUID `json:"id"`
	Path      string    `json:"path"`
	Size      int64     `json:"size"`
	Received  int64     `json:"received"`
	ChunkSize int       `json:"chunk_size"`
	ExpiresAt time.Time `json:"expires_at"`
}

func (u *upload) view() *Upload {
	return &Upload{u.id, u.path, u.size, u.received, ChunkSize, u.expires}
}

// StartUpload prepares an upload of size bytes to p.
func (s *Service) StartUpload(ctx context.Context, id uuid.UUID, roots []string, p string, size int64, overwrite bool, purpose string) (*Upload, error) {
	if size > maxUpload {
		return nil, errTooLarge
	}
	owner := core.Actor(ctx).ID
	s.mu.Lock()
	n := 0
	for _, u := range s.uploads {
		if u.owner == owner {
			n++
		}
	}
	s.mu.Unlock()
	if n >= maxUploads {
		return nil, core.Conflict("too_many_uploads", "Unggahanmu yang belum selesai sudah terlalu banyak")
	}
	c, release, err := s.open(ctx, id)
	if err != nil {
		return nil, err
	}
	defer release()
	if p, err = c.resolve(p, roots); err != nil {
		return nil, known(err)
	}
	if _, err := c.replaceable(p, overwrite); err != nil {
		return nil, known(err)
	}
	u := &upload{id: core.NewID(), serverID: id, owner: owner, path: p, temporary: beside(p), size: size, overwrite: overwrite, purpose: purpose}
	if err := c.save(u.temporary, nil, os.O_CREATE|os.O_EXCL|os.O_WRONLY); err != nil {
		return nil, known(err)
	}
	u.expires = time.Now().Add(uploadIdle)
	u.timer = time.AfterFunc(uploadIdle, func() { s.discard(context.Background(), u) })
	s.mu.Lock()
	s.uploads[u.id] = u
	s.mu.Unlock()
	return u.view(), nil
}

// claim returns the upload of the person in ctx, locked.
func (s *Service) claim(ctx context.Context, id uuid.UUID) (*upload, error) {
	s.mu.Lock()
	u := s.uploads[id]
	s.mu.Unlock()
	if u == nil || u.owner != core.Actor(ctx).ID {
		return nil, core.ErrNotFound
	}
	u.mu.Lock()
	if u.over {
		u.mu.Unlock()
		return nil, core.ErrNotFound
	}
	return u, nil
}

// Upload says how far an upload is.
func (s *Service) Upload(ctx context.Context, id uuid.UUID) (*Upload, error) {
	u, err := s.claim(ctx, id)
	if err != nil {
		return nil, err
	}
	defer u.mu.Unlock()
	return u.view(), nil
}

// Chunk stores data, which must continue what was received.
func (s *Service) Chunk(ctx context.Context, id uuid.UUID, offset int64, data []byte) (*Upload, error) {
	u, err := s.claim(ctx, id)
	if err != nil {
		return nil, err
	}
	defer u.mu.Unlock()
	if len(data) > ChunkSize || offset+int64(len(data)) > u.size {
		return nil, errTooLarge
	}
	if offset != u.received {
		e := core.Conflict("upload_offset", "Potongan ini tidak menyambung")
		e.Data = u.view()
		return nil, e
	}
	c, release, err := s.open(ctx, u.serverID)
	if err != nil {
		return nil, err
	}
	defer release()
	file, err := c.OpenFile(u.temporary, os.O_WRONLY)
	if err != nil {
		return nil, known(err)
	}
	_, err = file.WriteAt(data, offset)
	if e := file.Close(); err == nil {
		err = e
	}
	if err != nil {
		return nil, known(err)
	}
	u.received += int64(len(data))
	u.expires = time.Now().Add(uploadIdle)
	u.timer.Reset(uploadIdle)
	return u.view(), nil
}

// CancelUpload throws an upload away.
func (s *Service) CancelUpload(ctx context.Context, id uuid.UUID) error {
	u, err := s.claim(ctx, id)
	if err != nil {
		return err
	}
	u.mu.Unlock()
	s.discard(ctx, u)
	return nil
}

func (s *Service) discard(ctx context.Context, u *upload) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.over {
		return
	}
	s.finished(u)
	c, release, err := s.open(ctx, u.serverID)
	if err == nil {
		defer release()
		err = c.Remove(u.temporary)
	}
	if err != nil {
		slog.Warn("Removing a temporary file failed", "server_id", u.serverID, "path", u.temporary, "error", err)
	}
}

func (s *Service) finished(u *upload) {
	u.over = true
	u.timer.Stop()
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.uploads, u.id)
}

// CompleteUpload puts a finished upload in its place.
func (s *Service) CompleteUpload(ctx context.Context, id uuid.UUID) (*File, error) {
	u, err := s.claim(ctx, id)
	if err != nil {
		return nil, err
	}
	defer u.mu.Unlock()
	if u.received != u.size {
		e := core.Conflict("upload_incomplete", "File ini belum lengkap diterima")
		e.Data = u.view()
		return nil, e
	}
	return s.change(ctx, u.serverID, "file.write", map[string]any{"size": u.size, "purpose": u.purpose}, func(c *client) (string, error) {
		old, err := c.replaceable(u.path, u.overwrite)
		if err != nil {
			return "", err // the upload stays, so that the person can free the name
		}
		if err := c.place(u.temporary, u.path, old); err != nil {
			s.finished(u) // place removed the file
			return "", err
		}
		s.finished(u)
		return u.path, nil
	})
}
