// Package recording keeps what terminals showed, for as long as the people who run
// Jentera want. What was typed is not recorded, only what the terminal answered.
package recording

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/audit"
)

// MaxDays is the longest retention.
const MaxDays = 365

const (
	flushEvery = 5 * time.Second
	flushSize  = 64 << 10
	// maxSession is how much output of one session is recorded.
	// shortcut: counted in memory, a restart of Jentera starts over, sum it in the
	// database when that lets recordings grow too large.
	maxSession = 256 << 20
	batch      = 50
)

// Chunk is a part of a recording. Data is compressed and encrypted.
type Chunk struct {
	ID        uuid.UUID
	SessionID uuid.UUID
	CreatedAt time.Time
	Data      []byte
}

// Repository is the storage this package needs.
type Repository interface {
	Days(ctx context.Context) (int, error)
	SetDays(ctx context.Context, days int) error
	Add(ctx context.Context, chunk *Chunk) error
	// Next returns at most limit chunks of the session with an id after after, in order.
	Next(ctx context.Context, sessionID, after uuid.UUID, limit int) ([]Chunk, error)
	// Delete removes all chunks of the session and returns how many.
	Delete(ctx context.Context, sessionID uuid.UUID) (int64, error)
	DeleteBefore(ctx context.Context, cutoff time.Time) (int64, error)
}

// Service records terminals.
type Service struct {
	repo  Repository
	vault *core.Vault
	audit *audit.Service

	mu   sync.Mutex
	days int
}

func New(repo Repository, vault *core.Vault, audit *audit.Service) *Service {
	return &Service{repo: repo, vault: vault, audit: audit}
}

// Start reads the setting, and deletes what is too old until ctx ends.
func (s *Service) Start(ctx context.Context) error {
	days, err := s.repo.Days(ctx)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.days = days
	s.mu.Unlock()
	core.Background.Go("Deleting old recordings failed", func() {
		ticker := time.NewTicker(time.Hour)
		defer ticker.Stop()
		for {
			if err := s.cleanup(ctx, s.Days()); err != nil && ctx.Err() == nil {
				slog.Error("Deleting old recordings failed", "error", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	})
	return nil
}

func (s *Service) cleanup(ctx context.Context, days int) error {
	n, err := s.repo.DeleteBefore(ctx, time.Now().AddDate(0, 0, -days))
	if n > 0 {
		slog.Info("Deleted old recordings", "chunks", n)
	}
	return err
}

// Days is how long recordings are kept; 0 means that nothing is recorded.
func (s *Service) Days() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.days
}

// SetDays changes the retention for the person in ctx and applies it at once.
func (s *Service) SetDays(ctx context.Context, days int) error {
	if days < 0 || days > MaxDays {
		return core.NewError(http.StatusBadRequest, "validation_error", "Masa simpan harus 0 sampai 365 hari")
	}
	before := s.Days()
	if before == days {
		return nil
	}
	if err := s.repo.SetDays(ctx, days); err != nil {
		return err
	}
	s.mu.Lock()
	s.days = days
	s.mu.Unlock()
	s.audit.Record(ctx, audit.Entry{Action: "settings.update", Details: map[string]any{"field": "recording_days", "from": before, "to": days}})
	return s.cleanup(context.WithoutCancel(ctx), days)
}

// Recorder records one terminal. It never holds the terminal up and reports no errors.
type Recorder struct {
	svc       *Service
	sessionID uuid.UUID

	mu         sync.Mutex
	cols, rows int
	events     bytes.Buffer // JSON lines: [milliseconds since 1970, kind, text]
	rest       []byte       // a character that the terminal has only sent in part
	total      int
	timer      *time.Timer
	saving     sync.Mutex // keeps the chunks in order
}

// Recorder returns the recorder of a session. While recording is off it does nothing.
func (s *Service) Recorder(sessionID uuid.UUID, cols, rows int) *Recorder {
	return &Recorder{svc: s, sessionID: sessionID, cols: cols, rows: rows}
}

// On reports whether output is recorded now.
func (r *Recorder) On() bool { return r.svc.Days() > 0 }

func (r *Recorder) add(kind, text string) {
	if r.events.Len() == 0 {
		// Every chunk starts with the size, because the ones before may be deleted.
		r.line("r", fmt.Sprintf("%dx%d", r.cols, r.rows))
		if r.timer == nil {
			r.timer = time.AfterFunc(flushEvery, r.Flush)
		} else {
			r.timer.Reset(flushEvery)
		}
	}
	r.line(kind, text)
}

func (r *Recorder) line(kind, text string) {
	raw, _ := json.Marshal([]any{time.Now().UnixMilli(), kind, text})
	r.events.Write(append(raw, '\n'))
}

// Output records what the terminal sent.
func (r *Recorder) Output(p []byte) {
	if !r.On() {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.total > maxSession {
		return
	}
	if r.total += len(p); r.total > maxSession {
		r.add("o", "\r\n[Rekaman berhenti di sini: sesi ini terlalu panjang]\r\n")
		return
	}
	text := append(r.rest, p...)
	whole := complete(text)
	r.rest = append([]byte(nil), text[whole:]...)
	if whole > 0 {
		r.add("o", string(text[:whole]))
	}
	if r.events.Len() > flushSize {
		r.timer.Reset(0)
	}
}

// complete returns the length of p without a UTF-8 character that is cut off at its end.
func complete(p []byte) int {
	for back := 1; back <= 3 && back <= len(p); back++ {
		b := p[len(p)-back]
		if b < 0x80 {
			break
		}
		if b >= 0xc0 { // the first byte of a character
			if size := 2 + btoi(b >= 0xe0) + btoi(b >= 0xf0); size > back {
				return len(p) - back
			}
			break
		}
	}
	return len(p)
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

// Resize records a new size.
func (r *Recorder) Resize(cols, rows int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cols, r.rows = cols, rows
	if r.events.Len() > 0 {
		r.line("r", fmt.Sprintf("%dx%d", cols, rows))
	}
}

// Flush stores what is still in memory.
func (r *Recorder) Flush() {
	r.saving.Lock()
	defer r.saving.Unlock()
	r.mu.Lock()
	raw := bytes.Clone(r.events.Bytes())
	r.events.Reset()
	r.mu.Unlock()
	if len(raw) == 0 || !r.On() {
		return
	}
	var packed bytes.Buffer
	zip := gzip.NewWriter(&packed)
	_, _ = zip.Write(raw)
	_ = zip.Close()
	id := core.NewID()
	chunk := &Chunk{ID: id, SessionID: r.sessionID, CreatedAt: time.Now(), Data: r.svc.vault.Seal(label(id, r.sessionID), packed.Bytes())}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := r.svc.repo.Add(ctx, chunk); err != nil {
		slog.Error("Saving a recording failed", "session_id", r.sessionID, "error", err)
	}
}

func label(id, sessionID uuid.UUID) string {
	return "recording " + sessionID.String() + " " + id.String()
}

// Playback is a recording that can be written out.
type Playback struct {
	svc       *Service
	sessionID uuid.UUID
	first     []Chunk
}

// Open finds the recording of a session, or returns core.ErrNotFound.
func (s *Service) Open(ctx context.Context, session, server core.Ref) (*Playback, error) {
	first, err := s.repo.Next(ctx, session.ID, uuid.Nil, batch)
	if err != nil {
		return nil, err
	}
	if len(first) == 0 {
		return nil, core.ErrNotFound
	}
	s.audit.Record(ctx, audit.Entry{Action: "recording.read", Session: session, Server: server})
	return &Playback{s, session.ID, first}, nil
}

// WriteTo writes the recording as asciicast v2. flush is called after every part.
func (p *Playback) WriteTo(ctx context.Context, w io.Writer, flush func() error) error {
	var start int64
	for chunks := p.first; len(chunks) > 0; {
		for _, chunk := range chunks {
			events, err := p.svc.unpack(chunk)
			if err != nil {
				return err
			}
			for events.More() {
				var at int64
				var kind, text string
				if err := events.Decode(&[]any{&at, &kind, &text}); err != nil {
					return err
				}
				out := json.NewEncoder(w)
				if start == 0 {
					start = at
					var cols, rows int
					_, _ = fmt.Sscanf(text, "%dx%d", &cols, &rows)
					if err := out.Encode(map[string]any{"version": 2, "width": cols, "height": rows, "timestamp": at / 1000, "idle_time_limit": 2}); err != nil {
						return err
					}
					continue
				}
				if err := out.Encode([]any{float64(max(at-start, 0)) / 1000, kind, text}); err != nil {
					return err
				}
			}
			if err := flush(); err != nil {
				return err
			}
		}
		if len(chunks) < batch {
			return nil
		}
		var err error
		if chunks, err = p.svc.repo.Next(ctx, p.sessionID, chunks[len(chunks)-1].ID, batch); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) unpack(chunk Chunk) (*json.Decoder, error) {
	packed, err := s.vault.Open(label(chunk.ID, chunk.SessionID), chunk.Data)
	if err != nil {
		return nil, err
	}
	raw, err := gzip.NewReader(bytes.NewReader(packed))
	if err != nil {
		return nil, err
	}
	return json.NewDecoder(raw), nil
}

// Delete removes the recording of a session, which goes on being recorded if it runs.
func (s *Service) Delete(ctx context.Context, session, server core.Ref) error {
	n, err := s.repo.Delete(ctx, session.ID)
	if err != nil {
		return err
	}
	if n == 0 {
		return core.ErrNotFound
	}
	s.audit.Record(ctx, audit.Entry{Action: "recording.delete", Session: session, Server: server})
	return nil
}
