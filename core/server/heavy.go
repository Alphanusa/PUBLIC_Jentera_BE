package server

import (
	"context"
	_ "embed"
	"errors"
	"io"
	"log/slog"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"

	"github.com/alphanusa/public_jentera_be/core"
)

// MaxHeavy is the highest limit for the heavy commands that run on one server at once.
const MaxHeavy = 20

// heavy becomes ~/.jentera/heavy, which agents put before their heavy commands.
//
//go:embed heavy.sh
var heavy string

// HeavyGuide tells an agent when to use it. It gets the limit.
const HeavyGuide = "- Heavy work: all projects on this machine share it, so at most %d heavy commands run at once, and the others wait for their turn. " +
	"Write ~/.jentera/heavy before every build, full test run, and other command that keeps the processor or the memory busy: ~/.jentera/heavy COMMAND, or ~/.jentera/heavy sh -c '...' for several. " +
	"The wait can be long, so give it a timeout of an hour, and do not end your turn before it is over. Never use it for a program that keeps running, such as a server.\n"

// heavySetup gets heavy on stdin. It keeps the files with the locks: a new file in the place
// of one would have a lock of its own.
var heavySetup = `set -e; umask 077; cd "$HOME"; limit=heavy.d/limit-$JENTERA_ID
[ "$JENTERA_LIMIT" -gt 0 ] || { rm -f ".jentera/$limit"; exit 0; }
mkdir -p .jentera/heavy.d; cd .jentera
for f in queue $(seq ` + strconv.Itoa(MaxHeavy) + `); do : >> "heavy.d/$f"; done
cat > "heavy.$$"; chmod 700 "heavy.$$"
flock -n 9 9< "heavy.$$" || { rm "heavy.$$"; exit ` + strconv.Itoa(exitNoFlock) + `; }
mv -f "heavy.$$" heavy
echo "$JENTERA_LIMIT" > "$limit.$$"; mv -f "$limit.$$" "$limit"`

// exitNoFlock also stands for a home folder whose files take no such locks.
const exitNoFlock = 67

var errNoFlock = core.Conflict("flock_missing", "Batas pekerjaan berat butuh program flock di server ini, dan flock tidak ada atau tidak bisa dipakai di folder home-nya. Pasang paket util-linux, lalu coba lagi")

// setHeavy brings a server the limit, and what keeps it. With 0 there is none.
func (s *Service) setHeavy(ctx context.Context, conn *Conn, limit int) error {
	in := ExecInput{Script: heavySetup, Env: map[string]string{"JENTERA_ID": s.ID().String(), "JENTERA_LIMIT": strconv.Itoa(limit)}}
	if limit > 0 {
		in.Stdin = strings.NewReader(heavy)
	}
	var problem limited
	code, err := conn.Exec(ctx, in, io.Discard, &problem)
	switch {
	case err != nil:
		return err
	case code == exitNoFlock:
		return errNoFlock
	case code != 0:
		slog.Info("Setting the limit for heavy commands failed", "error", clip(problem.String(), 500))
		return core.Conflict("heavy_limit_not_set", "Batas pekerjaan berat tidak bisa dipasang di server ini. Cek izin folder ~/.jentera dan sisa disknya")
	}
	return nil
}

// applyHeavy is setHeavy for a connected server, while the person who chose is there.
func (s *Service) applyHeavy(ctx context.Context, row *Record) error {
	conn, err := s.Dial(ctx, row.ID)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	return s.setHeavy(ctx, conn, row.HeavyLimit)
}

// keepHeavy is setHeavy for a server that connects: the limit may have changed meanwhile.
func (s *Service) keepHeavy(ctx context.Context, client *ssh.Client, row *Record) {
	if row.Platform == PlatformWindows {
		return
	}
	if err := s.setHeavy(ctx, &Conn{client, row.Platform, row.Agent}, row.HeavyLimit); err != nil {
		slog.Warn("A server did not take the limit for heavy commands", "server_id", row.ID, "error", err)
	}
}

// Turn waits until one more heavy command may run on a server, and returns what gives the
// turn back. A cat on the server holds the turn, so that it ends with the connection too.
func (s *Service) Turn(ctx context.Context, id uuid.UUID) (release func(), err error) {
	row, err := s.repo.Find(ctx, id)
	if err != nil {
		return nil, err
	}
	if row.HeavyLimit == 0 {
		return func() {}, nil
	}
	conn, err := s.Dial(ctx, id)
	if err != nil {
		return nil, err
	}
	if err := s.setHeavy(ctx, conn, row.HeavyLimit); err != nil {
		_ = conn.Close()
		return nil, lost(ctx, err)
	}
	stdin, hold := io.Pipe()
	begun, stdout := io.Pipe()
	go func() {
		defer func() { _ = conn.Close() }()
		code, err := conn.Exec(ctx, ExecInput{Script: `exec "$HOME/.jentera/heavy" sh -c 'echo; exec cat'`, Env: map[string]string{"JENTERA_ID": s.ID().String()}, Stdin: stdin}, stdout, io.Discard)
		if err == nil {
			err = errors.New("exit code " + strconv.Itoa(code))
		}
		_ = stdout.CloseWithError(err)
	}()
	if _, err := begun.Read(make([]byte, 1)); err != nil {
		_ = hold.Close()
		return nil, lost(ctx, err)
	}
	return func() { _ = hold.Close() }, nil
}

// lost is err of a command that ended before its time, as a person reads it.
func lost(ctx context.Context, err error) error {
	var known *core.APIError
	if ctx.Err() != nil || errors.As(err, &known) {
		return err
	}
	slog.Info("Waiting for the turn of a heavy command failed", "error", err)
	return errNotConnected
}
