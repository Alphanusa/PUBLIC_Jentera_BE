package mock

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/creack/pty"
	"github.com/fasthttp/websocket"
	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// PC pretends to be the agent of a Windows PC, as docs/agent-windows.md describes it. Its
// terminals are shells on this machine.
type PC struct {
	API, ServerID, LoginKey string
	Key                     ssh.Signer
	// Env is for its commands and terminals, on top of the environment of the tests.
	Env []string
	// Profiles are the answer to jentera-ai-profiles. Without it the PC has an old agent.
	Profiles func() []map[string]any

	mu        sync.Mutex
	folder    string // for the work of AI
	conn      *ssh.ServerConn
	socket    *websocket.Conn
	terminals map[string]*pcTerminal
}

type pcTerminal struct {
	ID      string `json:"id"`
	Start   int    `json:"start"`
	End     int    `json:"end"`
	Local   bool   `json:"local"`
	Cols    uint16 `json:"cols"`
	Rows    uint16 `json:"rows"`
	Origin  string `json:"origin"`
	Holder  string `json:"-"`
	out     []byte
	changed chan struct{}
	over    bool
	code    uint32
	pty     *os.File
	process *os.Process
}

// NewPC makes a PC with a key of its own.
func NewPC(api string) *PC {
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		panic(err)
	}
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		panic(err)
	}
	return &PC{API: api, Key: signer, terminals: map[string]*pcTerminal{}}
}

// PublicKey is what the PC registers with.
func (p *PC) PublicKey() string { return string(ssh.MarshalAuthorizedKey(p.Key.PublicKey())) }

// Serve connects once and serves until the connection ends. It returns the HTTP status of
// a refusal, or the close code.
func (p *PC) Serve() (int, error) {
	address := "ws" + strings.TrimPrefix(p.API, "http") + "/v1/agent/connect?server_id=" + url.QueryEscape(p.ServerID)
	socket, res, err := websocket.DefaultDialer.Dial(address, http.Header{})
	if err != nil {
		if res != nil {
			return res.StatusCode, nil
		}
		return 0, err
	}
	defer func() { _ = socket.Close() }()
	login, _, _, _, err := ssh.ParseAuthorizedKey([]byte(p.LoginKey))
	if err != nil {
		return 0, err
	}
	config := &ssh.ServerConfig{PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
		if string(key.Marshal()) != string(login.Marshal()) {
			return nil, errors.New("not Jentera")
		}
		return nil, nil
	}}
	config.AddHostKey(p.Key)
	stream := &socketStream{Conn: socket}
	conn, channels, requests, err := ssh.NewServerConn(stream, config)
	if err == nil {
		p.mu.Lock()
		p.conn, p.socket = conn, socket
		p.mu.Unlock()
		go ssh.DiscardRequests(requests)
		for channel := range channels {
			if channel.ChannelType() != "session" {
				_ = channel.Reject(ssh.UnknownChannelType, "")
				continue
			}
			go p.session(channel)
		}
		err = nil
	}
	if stream.code == 0 && err != nil {
		// The reason comes after what broke the handshake.
		_, _ = io.Copy(io.Discard, stream)
	}
	return stream.code, err
}

// Drop cuts the connection.
func (p *PC) Drop() {
	p.mu.Lock()
	defer p.mu.Unlock()
	_ = p.socket.NetConn().Close()
}

// TakeLocal is a person at the PC who takes the terminal, or gives it back.
func (p *PC) TakeLocal(id string, local bool, cols, rows uint16) error {
	p.mu.Lock()
	t, conn := p.terminals[id], p.conn
	t.Local, t.Cols, t.Rows = local, cols, rows
	p.mu.Unlock()
	raw, _ := json.Marshal(map[string]any{"id": id, "local": local, "cols": cols, "rows": rows})
	channel, _, err := conn.OpenChannel("jentera-control@jentera", raw)
	if err == nil {
		_ = channel.Close()
	}
	return err
}

// SetProjectFolder is a person at the PC who chooses where the work of AI goes.
func (p *PC) SetProjectFolder(folder string) error {
	p.mu.Lock()
	p.folder = folder
	conn := p.conn
	p.mu.Unlock()
	channel, _, err := conn.OpenChannel("jentera-changed@jentera", nil)
	if err == nil {
		_ = channel.Close()
	}
	return err
}

// Holder is who the PC shows as in control.
func (p *PC) Holder(id string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.terminals[id].Holder
}

// StopLocal is a person at the PC who ends the terminal.
func (p *PC) StopLocal(id string) { p.kill(id, 70) }

func (p *PC) kill(id string, code uint32) bool {
	p.mu.Lock()
	t := p.terminals[id]
	if t == nil || t.over {
		p.mu.Unlock()
		return false
	}
	t.code = code
	p.mu.Unlock()
	_ = syscall.Kill(-t.process.Pid, syscall.SIGKILL)
	return true
}

func (p *PC) session(offered ssh.NewChannel) {
	channel, requests, err := offered.Accept()
	if err != nil {
		return
	}
	defer func() { _ = channel.Close() }()
	var size struct{ Cols, Rows uint32 }
	resize := make(chan [2]uint16, 8)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	finished := make(chan uint32, 1)
	started := false
	for {
		select {
		case code := <-finished:
			_, _ = channel.SendRequest("exit-status", false, binary.BigEndian.AppendUint32(nil, code))
			return
		case r, ok := <-requests:
			if !ok {
				return
			}
			accepted := true
			switch r.Type {
			case "pty-req":
				var request struct {
					Term                      string
					Cols, Rows, Width, Height uint32
					Modes                     string
				}
				_ = ssh.Unmarshal(r.Payload, &request)
				size.Cols, size.Rows = request.Cols, request.Rows
			case "window-change":
				var request struct{ Cols, Rows, Width, Height uint32 }
				_ = ssh.Unmarshal(r.Payload, &request)
				resize <- [2]uint16{uint16(request.Cols), uint16(request.Rows)}
			case "subsystem", "exec":
				var request struct{ Text string }
				_ = ssh.Unmarshal(r.Payload, &request)
				if accepted = !started; accepted {
					started = true
					go func() {
						if r.Type == "subsystem" {
							finished <- serveFiles(channel)
							return
						}
						finished <- p.run(ctx, channel, request.Text, uint16(size.Cols), uint16(size.Rows), resize)
					}()
				}
			default:
				accepted = false
			}
			if r.WantReply {
				_ = r.Reply(accepted, nil)
			}
		}
	}
}

func serveFiles(channel ssh.Channel) uint32 {
	server, err := sftp.NewServer(channel)
	if err == nil {
		err = server.Serve()
	}
	if err != nil && !errors.Is(err, io.EOF) {
		return 1
	}
	return 0
}

func (p *PC) run(ctx context.Context, channel ssh.Channel, text string, cols, rows uint16, resize <-chan [2]uint16) uint32 {
	name, raw, _ := strings.Cut(text, " ")
	var in struct {
		ID, Cwd, Holder, Script string
		After                   int
		Env                     map[string]string
		Argv, Command           []string
	}
	if raw != "" && json.Unmarshal([]byte(raw), &in) != nil {
		return 1
	}
	switch name {
	case "jentera-info":
		home, _ := os.UserHomeDir()
		p.mu.Lock()
		defer p.mu.Unlock()
		_ = json.NewEncoder(channel).Encode(map[string]any{"agent_version": "0.0.1", "hostname": "PC-UJI", "username": `PC-UJI\uji`, "home": home, "project_folder": p.folder,
			"clock": time.Now().Unix(), "boot_id": "uji", "tools": map[string]any{"codex": nil, "claude": nil, "git": `C:\git.exe`}})
		return 0
	case "jentera-ai-profiles":
		if p.Profiles == nil {
			break
		}
		_ = json.NewEncoder(channel).Encode(map[string]any{"profiles": p.Profiles()})
		return 0
	case "jentera-terminal-list":
		p.mu.Lock()
		defer p.mu.Unlock()
		list := []pcTerminal{}
		for _, t := range p.terminals {
			if !t.over {
				list = append(list, *t)
			}
		}
		_ = json.NewEncoder(channel).Encode(list)
		return 0
	case "jentera-terminal-open":
		if info, err := os.Stat(in.Cwd); in.Cwd != "" && (err != nil || !info.IsDir()) {
			return 66
		}
		if len(in.Command) == 0 {
			in.Command = []string{"/bin/sh", "-i"}
		}
		command := exec.Command(in.Command[0], in.Command[1:]...)
		command.Dir = in.Cwd
		command.Env = append(append(os.Environ(), "PS1=pc> "), p.Env...)
		for name, value := range in.Env {
			command.Env = append(command.Env, name+"="+value)
		}
		file, err := pty.StartWithSize(command, &pty.Winsize{Cols: cols, Rows: rows})
		if err != nil {
			return 1
		}
		t := &pcTerminal{ID: in.ID, Origin: "jentera", Holder: in.Holder, Cols: cols, Rows: rows, changed: make(chan struct{}), pty: file, process: command.Process}
		p.mu.Lock()
		p.terminals[in.ID] = t
		p.mu.Unlock()
		go p.watch(t, command)
		return p.attach(ctx, channel, t, 0, resize)
	case "jentera-terminal-attach":
		p.mu.Lock()
		t := p.terminals[in.ID]
		p.mu.Unlock()
		if t == nil {
			return 69
		}
		_ = pty.Setsize(t.pty, &pty.Winsize{Cols: cols, Rows: rows})
		return p.attach(ctx, channel, t, in.After, resize)
	case "jentera-terminal-kill":
		if !p.kill(in.ID, 0) {
			return 69
		}
		return 0
	case "jentera-terminal-control":
		p.mu.Lock()
		defer p.mu.Unlock()
		t := p.terminals[in.ID]
		if t == nil {
			return 69
		}
		t.Local, t.Holder = false, in.Holder
		return 0
	case "jentera-run":
		argv := in.Argv
		if len(argv) == 0 {
			argv = []string{"/bin/sh", "-c", in.Script}
		}
		command := exec.CommandContext(ctx, argv[0], argv[1:]...)
		command.Dir, command.Stdin, command.Stdout, command.Stderr = in.Cwd, channel, channel, channel.Stderr()
		command.Env = append(os.Environ(), p.Env...)
		err := command.Run()
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return uint32(exit.ExitCode())
		}
		if err != nil {
			return 1
		}
		return 0
	}
	return 127
}

func (p *PC) watch(t *pcTerminal, command *exec.Cmd) {
	change := func(f func()) {
		p.mu.Lock()
		defer p.mu.Unlock()
		f()
		close(t.changed)
		t.changed = make(chan struct{})
	}
	buffer := make([]byte, 4096)
	for {
		n, err := t.pty.Read(buffer)
		change(func() { t.out = append(t.out, buffer[:n]...); t.End = len(t.out) })
		if err != nil {
			break
		}
	}
	_ = command.Wait()
	change(func() { t.over = true })
}

func (p *PC) attach(ctx context.Context, channel ssh.Channel, t *pcTerminal, after int, resize <-chan [2]uint16) uint32 {
	go func() {
		buffer := make([]byte, 4096)
		for {
			n, err := channel.Read(buffer)
			p.mu.Lock()
			local := t.Local
			p.mu.Unlock()
			if !local {
				_, _ = t.pty.Write(buffer[:n])
			}
			if err != nil {
				return
			}
		}
	}()
	for {
		p.mu.Lock()
		out, changed, over, code := t.out[after:], t.changed, t.over, t.code
		p.mu.Unlock()
		if n, err := channel.Write(out); err != nil {
			return 1
		} else if after += n; over {
			return code
		}
		select {
		case <-changed:
		case size := <-resize:
			_ = pty.Setsize(t.pty, &pty.Winsize{Cols: size[0], Rows: size[1]})
		case <-ctx.Done():
			return 1
		}
	}
}

// socketStream makes a net.Conn of the binary messages.
type socketStream struct {
	*websocket.Conn
	rest []byte
	code int // of the close message
}

func (s *socketStream) Read(p []byte) (int, error) {
	for len(s.rest) == 0 {
		kind, data, err := s.ReadMessage()
		var closed *websocket.CloseError
		if errors.As(err, &closed) {
			s.code = closed.Code
		}
		if err != nil {
			return 0, err
		}
		if kind == websocket.BinaryMessage {
			s.rest = data
		}
	}
	n := copy(p, s.rest)
	s.rest = s.rest[n:]
	return n, nil
}

func (s *socketStream) Write(p []byte) (int, error) {
	return len(p), s.WriteMessage(websocket.BinaryMessage, p)
}

func (s *socketStream) SetDeadline(t time.Time) error { return s.SetReadDeadline(t) }

func (s *socketStream) Close() error { return nil } // the close message is still to be read

var _ net.Conn = (*socketStream)(nil)
