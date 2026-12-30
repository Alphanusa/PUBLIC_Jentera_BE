package terminal

import (
	"context"
	"errors"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/alphanusa/public_jentera_be/core/server"
)

// Record returns the row of the session as it is now.
func (t *Terminal) Record() Record {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.row
}

// Output returns at most limit bytes of output from offset, and where the output starts
// and ends. When the part at offset is gone it starts at the first one that is left.
func (t *Terminal) Output(offset uint64, limit int) (p []byte, from, end uint64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	from = min(max(offset, t.out.start), t.out.end())
	p, _ = t.out.read(from, limit)
	return p, from, t.out.end()
}

// Quiet waits until something came after offset and then nothing more for pause, or until
// the session ended, or stop is closed. It returns ctx's error when that ends first.
func (t *Terminal) Quiet(ctx context.Context, offset uint64, pause time.Duration, stop <-chan struct{}) error {
	timer := time.NewTimer(pause)
	defer timer.Stop()
	for {
		t.mu.Lock()
		changed, waiting, ended := t.changed, t.out.end() > offset, t.row.Status == StatusEnded || t.gone
		t.mu.Unlock()
		if ended {
			return nil
		}
		var quiet <-chan time.Time
		if waiting {
			timer.Reset(pause)
			quiet = timer.C
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-stop:
			return nil
		case <-quiet:
			return nil
		case <-changed:
		}
	}
}

// ErrNoScreen says that the screen of a session cannot be read as text.
var ErrNoScreen = errors.New("no screen")

// Screen returns what the terminal shows now, as text. Only tmux can tell that.
func (s *Service) Screen(ctx context.Context, t *Terminal) (string, error) {
	row := t.Record()
	if row.ServerPlatform != server.PlatformLinux || !row.Persistent || row.Status != StatusRunning {
		return "", ErrNoScreen
	}
	conn, err := s.servers.Dial(ctx, row.ServerID)
	if err != nil {
		return "", err
	}
	defer func() { _ = conn.Close() }()
	text, err := server.Run(ctx, conn, tmux(row.ID.String())+"capture-pane -p -t =main:")
	var exit *ssh.ExitError
	if errors.As(err, &exit) {
		return "", ErrNoScreen
	}
	return text, err
}
