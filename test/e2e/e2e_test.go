//go:build e2e

// Package e2e tests the whole of Jentera against a pretend login provider and a real
// sshd in a container, with the real Jentera Agent: make e2e.
package e2e

import (
	"bytes"
	"cmp"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/fasthttp/websocket"
	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/audit"
	"github.com/alphanusa/public_jentera_be/core/files"
	"github.com/alphanusa/public_jentera_be/core/server"
	"github.com/alphanusa/public_jentera_be/test/mock"
)

const base = "http://localhost:18080"

var world = &mock.World{Root: "../..", Issuer: "http://localhost:19400", SSHPort: "12222", DBPort: "15434", API: base, PublicURL: base, Race: true,
	Env: []string{"PERMISSION_CHECK_MINUTES=1", "LOG_LEVEL=warn", "HTTP_WRITE_TIMEOUT_SECONDS=2", "REQUEST_TIMEOUT_SECONDS=30", "TRUSTED_PROXY_HEADER=X-Real-Ip", "TRUSTED_PROXIES=127.0.0.1,::1"}}

func TestMain(m *testing.M) {
	code := 1
	if err := world.Start("jentera-e2e"); err != nil {
		fmt.Println(err)
	} else if err := world.StartAPI(); err != nil {
		fmt.Println(err)
	} else {
		code = m.Run()
	}
	world.Stop()
	os.Exit(code)
}

// address sends every request of one device with an address of its own, because logins
// are limited per address.
type address string

func (a address) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("X-Real-Ip", string(a))
	return http.DefaultTransport.RoundTrip(r)
}

var devices int

func newAddress() address { devices++; return address(fmt.Sprintf("10.0.0.%d", devices)) }

// ---- a browser

type browser struct {
	t     *testing.T
	http  *http.Client
	name  string
	token string // of an app, which has no cookies
	local string // the address of a Local workspace, which has no logins
}

type object = map[string]any

type answer struct {
	status int
	Error  string          `json:"error"`
	Data   json.RawMessage `json:"data"`
}

func (a answer) object(t *testing.T) object {
	t.Helper()
	var o object
	if err := json.Unmarshal(a.Data, &o); err != nil {
		t.Fatalf("data %s: %v", a.Data, err)
	}
	return o
}

func (a answer) list(t *testing.T) (l []object) {
	t.Helper()
	if err := json.Unmarshal(a.Data, &l); err != nil {
		t.Fatalf("data %s: %v", a.Data, err)
	}
	return l
}

var loggedIn = map[string]*browser{}

// open returns a browser that is logged in as name, or a new one for "". The same
// person keeps their browser, because logins are limited per minute.
func open(t *testing.T, name string) *browser {
	t.Helper()
	if b := loggedIn[name]; b != nil {
		return &browser{t: t, name: name, http: b.http}
	}
	jar, _ := cookiejar.New(nil)
	b := &browser{t: t, name: name, http: &http.Client{Jar: jar, Timeout: 40 * time.Second, Transport: newAddress(), CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	if name != "" {
		if to := b.follow(base + "/v1/auth/login?return_to=/server"); to != "/server" {
			t.Fatalf("login of %s ended at %s", name, to)
		}
		loggedIn[name] = b
	}
	return b
}

// follow goes from address to the provider, chooses the browser's user there, and
// returns the path in the web app where it ends.
func (b *browser) follow(address string) string { return b.followAs(address, b.name) }

func (b *browser) followAs(address, user string) string {
	b.t.Helper()
	for range 6 {
		if strings.HasPrefix(address, world.Issuer+"/auth") {
			address += "&user=" + user
		}
		res, err := b.http.Get(address)
		if err != nil {
			b.t.Fatal(err)
		}
		_ = res.Body.Close()
		to := res.Header.Get("Location")
		if to == "" {
			b.t.Fatalf("GET %s: %s", address, res.Status)
		}
		if strings.HasPrefix(to, "/") && !strings.HasPrefix(to, "/v1/") || strings.HasPrefix(to, appAddress) {
			return to
		}
		address = to
	}
	b.t.Fatal("too many redirects")
	return ""
}

func (b *browser) call(method, path string, body any) answer {
	b.t.Helper()
	return b.callFrom(base, method, path, body)
}

func (b *browser) callFrom(origin, method, path string, body any) answer {
	b.t.Helper()
	raw, _ := json.Marshal(body)
	req, _ := http.NewRequest(method, cmp.Or(b.local, base)+path, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	if b.token != "" {
		req.Header.Set("Authorization", "Bearer "+b.token)
	}
	res, err := b.http.Do(req)
	if err != nil {
		b.t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	a := answer{status: res.StatusCode}
	text, _ := io.ReadAll(res.Body)
	_ = json.Unmarshal(text, &a)
	return a
}

// ok is call for a request that must succeed.
func (b *browser) ok(method, path string, body any) answer {
	b.t.Helper()
	a := b.call(method, path, body)
	if a.status/100 != 2 {
		b.t.Fatalf("%s %s: %d %s %s", method, path, a.status, a.Error, a.Data)
	}
	return a
}

func (b *browser) refused(status int, code, method, path string, body any) answer {
	b.t.Helper()
	a := b.call(method, path, body)
	if a.status != status || a.Error != code {
		b.t.Errorf("%s %s by %q: %d %q, want %d %q", method, path, b.name, a.status, a.Error, status, code)
	}
	return a
}

func eventually(t *testing.T, what string, within time.Duration, f func() bool) {
	t.Helper()
	for end := time.Now().Add(within); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		if f() {
			return
		}
	}
	t.Fatalf("not within %s: %s", within, what)
}

// ---- a terminal tab

type tab struct {
	t        *testing.T
	conn     *websocket.Conn
	hello    object
	screen   strings.Builder
	next     uint64
	stream   string
	messages []object
	errors   []string
	session  object
}

func (b *browser) dial(path string) (*websocket.Conn, *http.Response, error) {
	header := http.Header{}
	if b.token != "" {
		header.Set("Authorization", "Bearer "+b.token)
	} else if b.local == "" {
		header.Set("Origin", base)
		for _, c := range b.http.Jar.Cookies(must(url.Parse(base))) {
			header.Add("Cookie", c.String())
		}
	}
	return websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(cmp.Or(b.local, base), "http")+path, header)
}

func (b *browser) terminal(id, query string) *tab {
	b.t.Helper()
	conn, _, err := b.dial("/v1/sessions/" + id + "/terminal" + query)
	if err != nil {
		b.t.Fatal(err)
	}
	x := &tab{t: b.t, conn: conn}
	x.read(5 * time.Second)
	if len(x.messages) != 1 || x.messages[0]["type"] != "hello" {
		b.t.Fatalf("first message is %v, want hello", x.messages)
	}
	x.hello, x.session = x.messages[0], x.messages[0]["session"].(object)
	x.next, x.stream = uint64(x.hello["offset"].(float64)), x.hello["stream"].(string)
	b.t.Cleanup(func() { _ = conn.Close() })
	return x
}

// read handles one message. It returns false when none came in time.
func (x *tab) read(within time.Duration) bool {
	x.t.Helper()
	_ = x.conn.SetReadDeadline(time.Now().Add(within))
	kind, data, err := x.conn.ReadMessage()
	if err != nil {
		return false
	}
	if kind == websocket.BinaryMessage {
		if offset := binary.BigEndian.Uint64(data); offset != x.next {
			x.t.Errorf("output at offset %d, want %d", offset, x.next)
		}
		x.next += uint64(len(data) - 8)
		x.screen.Write(data[8:])
		return true
	}
	var m object
	if err := json.Unmarshal(data, &m); err != nil {
		x.t.Fatal(err)
	}
	x.messages = append(x.messages, m)
	switch m["type"] {
	case "session":
		x.session = m["session"].(object)
	case "error":
		x.errors = append(x.errors, m["code"].(string))
	}
	return true
}

func (x *tab) until(what string, f func() bool) {
	x.t.Helper()
	for end := time.Now().Add(20 * time.Second); !f(); {
		if time.Now().After(end) || !x.read(time.Until(end)) {
			x.t.Fatalf("terminal never showed %s; errors %v, session %v, screen:\n%s", what, x.errors, x.session, x.screen.String())
		}
	}
}

// shows waits for a text. tmux sometimes paints the whole screen again instead of sending
// only what is new, and then clears the rest of every line.
func (x *tab) shows(text string) {
	x.t.Helper()
	x.until(text, func() bool { return strings.Contains(strings.ReplaceAll(x.screen.String(), "\x1b[K", ""), text) })
}

func (x *tab) types(text string) {
	x.t.Helper()
	if err := x.conn.WriteMessage(websocket.BinaryMessage, []byte(text)); err != nil {
		x.t.Fatal(err)
	}
}

// ---- the tests, in the order a person would do these things

var serverID string

func newSession(b *browser, name string, more object) string {
	b.t.Helper()
	body := object{"server_id": serverID, "name": name, "cols": 100, "rows": 30}
	for k, v := range more {
		body[k] = v
	}
	return b.ok("POST", "/v1/sessions", body).object(b.t)["id"].(string)
}

func TestLogin(t *testing.T) {
	nobody := open(t, "")
	nobody.refused(401, "unauthenticated", "GET", "/v1/auth/me", nil)
	nobody.refused(401, "unauthenticated", "GET", "/v1/servers", nil)
	if to := nobody.followAs(base+"/v1/auth/login", "tamu"); to != "/masuk?error=no_access" {
		t.Errorf("a user without permissions ended at %s", to)
	}
	if to := nobody.followAs(base+"/v1/auth/login", "batal"); to != "/masuk?error=login_cancelled" {
		t.Errorf("a cancelled login ended at %s", to)
	}
	for _, evil := range []string{"https://evil.example/", "//evil.example", `/\evil.example`} {
		if to := nobody.followAs(base+"/v1/auth/login?return_to="+url.QueryEscape(evil), "admin"); to != "/" {
			t.Errorf("return_to %s ended at %s", evil, to)
		}
	}

	admin := open(t, "admin")
	me := admin.ok("GET", "/v1/auth/me", nil).object(t)
	if me["name"] != "Admin" || len(me["permissions"].([]any)) != 8 {
		t.Errorf("me = %v", me)
	}
	if a := admin.callFrom("https://evil.example", "POST", "/v1/auth/logout", nil); a.status != 403 || a.Error != "bad_origin" {
		t.Errorf("a request of another site: %d %s", a.status, a.Error)
	}
	if a := admin.callFrom("", "POST", "/v1/auth/logout", nil); a.Error != "bad_origin" {
		t.Errorf("a request without Origin: %d %s", a.status, a.Error)
	}
	admin.ok("POST", "/v1/auth/logout", nil)
	admin.refused(401, "unauthenticated", "GET", "/v1/auth/me", nil)
	delete(loggedIn, "admin")

	// Someone else's login link must not log this browser in.
	attacker, victim := open(t, ""), open(t, "")
	res, err := attacker.http.Get(base + "/v1/auth/login")
	if err != nil {
		t.Fatal(err)
	}
	if to := victim.followAs(res.Header.Get("Location"), "admin"); to != "/masuk?error=login_expired" {
		t.Errorf("a login started in another browser ended at %s", to)
	}
}

func TestAddServer(t *testing.T) {
	admin, viewer := open(t, "admin"), open(t, "pengamat")
	body := object{"name": "web-1", "host": "127.0.0.1", "port": 12222, "description": "web toko, jangan untuk uji beban"}
	viewer.refused(403, "forbidden", "POST", "/v1/servers", body)
	admin.refused(400, "validation_error", "POST", "/v1/servers", object{"name": "x", "host": "a b"})
	admin.refused(400, "validation_error", "POST", "/v1/servers", object{"name": "x", "host": "a", "username": "root"})

	events, _, err := viewer.dial("/v1/events")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = events.Close() }()

	made := admin.ok("POST", "/v1/servers", body).object(t)
	server := made["server"].(object)
	serverID = server["id"].(string)
	if server["description"] != body["description"] {
		t.Errorf("description = %v", server["description"])
	}
	if server["status"] != "pending" {
		t.Errorf("status = %v, want pending", server["status"])
	}
	if server["environment"] != "development" { // the Android app up to 0.1.3 needs it
		t.Errorf("environment = %v", server["environment"])
	}
	if server["project_folder"] != "~/projects" {
		t.Errorf("project folder = %v", server["project_folder"])
	}
	admin.refused(409, "name_taken", "POST", "/v1/servers", body)

	command := made["enrollment"].(object)["command"].(string)
	if !regexp.MustCompile(`^curl -fsSL http://localhost:18080/s/[\w-]{43} \| sudo bash$`).MatchString(command) {
		t.Fatalf("install command = %s", command)
	}
	// "yes" to sudo needs a terminal, which script gives.
	out, err := world.Machine("set -o pipefail; script -qec " + "'" + command + "'" + " /dev/null < <(sleep 1; echo y; sleep 1)")
	if err != nil {
		t.Fatal(err)
	}
	fingerprint := regexp.MustCompile(`SHA256:[\w+/]{43}`).FindString(out)
	if fingerprint == "" {
		t.Fatalf("the installer shows no fingerprint:\n%s", out)
	}
	if out, err := world.Machine(strings.Replace(command, "| sudo bash", "", 1)); err == nil {
		t.Errorf("the link worked twice:\n%s", out)
	}
	used := false
	for !used {
		_ = events.SetReadDeadline(time.Now().Add(5 * time.Second))
		var event struct {
			Type string
			Data struct{ Enrollment *struct{ Used_at *string } }
		}
		if err := events.ReadJSON(&event); err != nil {
			t.Fatalf("no server.updated event for the used link: %v", err)
		}
		used = event.Data.Enrollment != nil && event.Data.Enrollment.Used_at != nil
	}

	key := admin.ok("POST", "/v1/servers/"+serverID+"/host-key/scan", nil).object(t)
	if key["trusted"] != false || !strings.Contains(out, key["fingerprint"].(string)) {
		t.Errorf("scan = %v, but the installer showed:\n%s", key, out)
	}
	admin.refused(409, "fingerprint_mismatch", "POST", "/v1/servers/"+serverID+"/connect", object{"fingerprint": "SHA256:" + strings.Repeat("A", 43)})
	server = admin.ok("POST", "/v1/servers/"+serverID+"/connect", object{"fingerprint": key["fingerprint"]}).object(t)
	if server["status"] != "connected" || server["sudo"] != "active" || server["agent_version"] != server["latest_agent_version"] {
		t.Errorf("connected server = %v", server)
	}
	for _, file := range server["readiness"].(object)["files"].([]any) {
		if f := file.(object); f["ok"] != true {
			t.Errorf("readiness: %v", f)
		}
	}
	viewer.ok("GET", "/v1/servers/"+serverID, nil)
	viewer.refused(403, "forbidden", "DELETE", "/v1/servers/"+serverID, nil)

	// The folder for the work of AI is made at once, or refused.
	if server["project_folder"] != "/home/jentera/projects" {
		t.Errorf("project folder = %v", server["project_folder"])
	}
	for folder, want := range map[string]string{"/tmp/kerja ai/": "/tmp/kerja ai", "~/kerja": "/home/jentera/kerja"} {
		changed := admin.ok("PATCH", "/v1/servers/"+serverID, object{"project_folder": folder}).object(t)
		if out, err := world.Machine("test -d '" + want + "'"); changed["project_folder"] != want || err != nil {
			t.Errorf("%q became %v: %s %v", folder, changed["project_folder"], out, err)
		}
	}
	for _, folder := range []string{"/home", "/", "projects"} {
		admin.refused(400, "bad_project_folder", "PATCH", "/v1/servers/"+serverID, object{"project_folder": folder})
	}
	admin.refused(409, "folder_not_made", "PATCH", "/v1/servers/"+serverID, object{"project_folder": "/root/projects"})
	if back := admin.ok("PATCH", "/v1/servers/"+serverID, object{"project_folder": ""}).object(t); back["project_folder"] != "/home/jentera/projects" {
		t.Errorf("project folder = %v", back["project_folder"])
	}
}

func TestTerminal(t *testing.T) {
	operator, admin, viewer := open(t, "operator"), open(t, "admin"), open(t, "pengamat")
	viewer.refused(403, "forbidden", "POST", "/v1/sessions", object{"server_id": serverID, "name": "x"})
	operator.refused(400, "working_directory_missing", "POST", "/v1/sessions", object{"server_id": serverID, "name": "x", "working_directory": "/tidak/ada"})

	id := newSession(operator, "kerja", object{"working_directory": "/tmp"})
	x := operator.terminal(id, "")
	if x.session["persistent"] != true || x.session["status"] != "running" {
		t.Errorf("session = %v", x.session)
	}
	x.types("echo hasil-$((40+2)) $(whoami) $PWD $JENTERA_SESSION\r")
	x.shows("hasil-42 jentera /tmp " + id)

	// A browser that comes back gets exactly what it missed.
	x.types("(sleep 1; echo sesudah-$((1+1))) &\r")
	x.shows("&\r\n")
	next, stream := x.next, x.stream
	_ = x.conn.Close()
	time.Sleep(1500 * time.Millisecond)
	y := operator.terminal(id, fmt.Sprintf("?stream=%s&after=%d", stream, next))
	if y.hello["reset"] != false || uint64(y.hello["offset"].(float64)) != next || y.hello["end"].(float64) <= float64(next) {
		t.Errorf("hello after coming back = %v, want to continue at %d", y.hello, next)
	}
	y.shows("sesudah-2")
	if strings.Contains(y.screen.String(), "hasil-42") {
		t.Error("output came twice")
	}

	// Watching is not typing.
	v := viewer.terminal(id, "?stream=lain&after=5")
	if v.hello["reset"] != true {
		t.Errorf("hello of another stream = %v, want a reset", v.hello)
	}
	v.shows("hasil-42")
	v.types("echo penyusup\r")
	v.until("an error", func() bool { return len(v.errors) == 1 && v.errors[0] == "not_in_control" })
	viewer.refused(403, "forbidden", "POST", "/v1/sessions/"+id+"/control", object{"action": "take"})

	// Taking over cuts off the previous holder at once.
	admin.ok("POST", "/v1/sessions/"+id+"/control", object{"action": "take", "note": "bantu"})
	y.until("the new holder", func() bool {
		holder, _ := y.session["control"].(object)["holder"].(object)
		return holder["name"] == "Admin"
	})
	y.types("echo operator-lama\r")
	y.until("an error", func() bool { return len(y.errors) == 1 && y.errors[0] == "not_in_control" })
	operator.refused(409, "not_in_control", "POST", "/v1/sessions/"+id+"/control", object{"action": "release"})
	a := admin.terminal(id, "")
	_ = a.conn.WriteJSON(object{"type": "resize", "cols": 120, "rows": 40})
	a.until("the new size", func() bool { return a.session["cols"] == 120.0 })
	a.types("clear; stty size\r")
	a.shows("40 120")
	_ = a.conn.WriteJSON(object{"type": "apa"})
	a.until("bad_message", func() bool { return len(a.errors) == 1 && a.errors[0] == "bad_message" })
	if strings.Contains(a.screen.String(), "penyusup") || strings.Contains(a.screen.String(), "operator-lama") {
		t.Errorf("refused input reached the terminal:\n%s", a.screen.String())
	}

	// Ctrl+C from someone who does not hold control.
	a.types("sleep 100; echo selesai-$?\r")
	time.Sleep(500 * time.Millisecond)
	operator.ok("POST", "/v1/sessions/"+id+"/interrupt", nil)
	a.types("echo kode-$?\r")
	a.shows("kode-130")

	// Lots of output keeps its order: read checks every offset.
	a.types("seq 1 200000 | tail -n 100000; echo habis-$((3*3))\r")
	a.shows("habis-9")

	// "exit" ends it.
	a.types("exit\r")
	a.until("the end", func() bool { return a.session["status"] == "ended" })
	if a.session["ended_reason"] != "exited" {
		t.Errorf("ended_reason = %v, want exited", a.session["ended_reason"])
	}
	operator.refused(409, "session_ended", "POST", "/v1/sessions/"+id+"/terminate", nil)
}

func TestSeveralTerminalsAndTerminate(t *testing.T) {
	operator := open(t, "operator")
	one, two := newSession(operator, "satu", nil), newSession(operator, "dua", nil)
	x, y := operator.terminal(one, ""), operator.terminal(two, "")
	x.types("export RAHASIA=satu; echo siap-$RAHASIA\r")
	x.shows("siap-satu")
	y.types("echo isi-[$RAHASIA]\r")
	y.shows("isi-[]")
	if n := open(t, "admin").ok("GET", "/v1/servers/"+serverID, nil).object(t)["active_sessions"]; n != 2.0 {
		t.Errorf("active_sessions = %v, want 2", n)
	}
	open(t, "admin").refused(409, "server_has_sessions", "DELETE", "/v1/servers/"+serverID, nil)

	// Also a process that ignores the hangup.
	x.types("trap '' HUP TERM; echo pid-$$-\r")
	x.until("its pid", func() bool { return regexp.MustCompile(`pid-\d+-`).MatchString(x.screen.String()) })
	pid := strings.Trim(regexp.MustCompile(`pid-\d+-`).FindString(x.screen.String()), "pid-")
	ended := operator.ok("POST", "/v1/sessions/"+one+"/terminate", nil).object(t)
	if ended["status"] != "ended" || ended["ended_reason"] != "terminated" {
		t.Errorf("terminated session = %v", ended)
	}
	if out, err := world.Machine("kill -0 " + pid); err == nil {
		t.Errorf("process %s survived: %s", pid, out)
	}
	y.types("echo masih-$((5+5))\r")
	y.shows("masih-10")
	operator.ok("POST", "/v1/sessions/"+two+"/terminate", nil)
}

func TestTerminalSurvivesRestartsAndLostConnections(t *testing.T) {
	operator := open(t, "operator")
	id := newSession(operator, "tahan", nil)
	x := operator.terminal(id, "")
	x.types("for i in $(seq 1 60); do echo baris-$i; done; X=masih-ada; echo dimulai-$((2+2))\r")
	x.shows("dimulai-4")

	// Every SSH connection drops.
	if _, err := world.Machine("pkill -u jentera sshd"); err != nil {
		t.Fatal(err)
	}
	x.until("the loss", func() bool { return x.session["status"] == "disconnected" })
	x.until("the return", func() bool { return x.session["status"] == "running" })
	x.types("echo $X-$((6+1))\r")
	x.shows("masih-ada-7")

	for _, kill := range []bool{false, true} {
		if err := world.StopAPI(kill); err != nil {
			t.Fatalf("Jentera did not stop cleanly: %v", err)
		}
		if err := world.StartAPI(); err != nil {
			t.Fatal(err)
		}
		eventually(t, "session running again", 20*time.Second, func() bool {
			return operator.ok("GET", "/v1/sessions/"+id, nil).object(t)["status"] == "running"
		})
		y := operator.terminal(id, fmt.Sprintf("?stream=%s&after=%d", x.stream, x.next))
		if y.hello["reset"] != true {
			t.Error("the buffer is new, so the browser must reset")
		}
		y.shows("baris-5\r\n") // scrolled away long ago
		y.types("echo $X-$((7+1))\r")
		y.shows("masih-ada-8")
		_ = y.conn.Close()
	}

	// tmux is gone while Jentera cannot see it: never replaced by a new shell.
	if err := world.StopAPI(false); err != nil {
		t.Fatal(err)
	}
	if _, err := world.Machine("pkill -KILL -u jentera tmux"); err != nil {
		t.Fatal(err)
	}
	if err := world.StartAPI(); err != nil {
		t.Fatal(err)
	}
	eventually(t, "session ended", 20*time.Second, func() bool {
		s := operator.ok("GET", "/v1/sessions/"+id, nil).object(t)
		return s["status"] == "ended" && s["ended_reason"] == "not_found"
	})
}

func TestTerminalWithoutTmux(t *testing.T) {
	if _, err := world.Machine("mv /usr/bin/tmux /usr/bin/tmux.off"); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = world.Machine("mv /usr/bin/tmux.off /usr/bin/tmux") }()
	operator := open(t, "operator")
	id := newSession(operator, "polos", nil)
	x := operator.terminal(id, "")
	if x.session["persistent"] != false {
		t.Errorf("session = %v, want persistent false", x.session)
	}
	x.types("echo polos-$((4+4)) $JENTERA_SESSION\r")
	x.shows("polos-8 " + id)
	if _, err := world.Machine("pkill -u jentera sshd"); err != nil {
		t.Fatal(err)
	}
	x.until("the end", func() bool { return x.session["status"] == "ended" })
	if x.session["ended_reason"] != "connection_lost" {
		t.Errorf("ended_reason = %v", x.session["ended_reason"])
	}
	eventually(t, "server connected again", 20*time.Second, func() bool {
		return operator.ok("GET", "/v1/servers/"+serverID, nil).object(t)["status"] == "connected"
	})
}

// pending waits for the request of a command and returns it.
func pending(b *browser, command string) object {
	b.t.Helper()
	var found object
	eventually(b.t, "request for "+command, 10*time.Second, func() bool {
		for _, a := range b.ok("GET", "/v1/approvals?status=pending", nil).list(b.t) {
			if a["command"] == command {
				found = a
				return true
			}
		}
		return false
	})
	return found
}

func TestSudo(t *testing.T) {
	admin, operator, approver := open(t, "admin"), open(t, "operator"), open(t, "penyetuju")
	id := newSession(admin, "izin", nil)
	x := admin.terminal(id, "")
	run := func(command string) {
		t.Helper()
		x.screen.Reset()
		x.types("clear; jentera-sudo " + command + "; echo kode-$?-\r")
	}
	approve := func(r object) string { return "/v1/approvals/" + r["id"].(string) + "/approve" }

	run("-r 'cek siapa' id -u")
	r := pending(admin, "id -u")
	if r["reason"] != "cek siapa" || r["exe"] != "/usr/bin/id" || r["can_always_allow"] != true || r["session"].(object)["id"] != id {
		t.Errorf("request = %v", r)
	}
	t.Logf("session_check = %v", r["session_check"])
	operator.refused(403, "forbidden", "POST", approve(r), object{})
	done := approver.ok("POST", approve(r), object{}).object(t)
	if done["status"] != "approved" || done["decided_by"].(object)["name"] != "Penyetuju" {
		t.Errorf("approved = %v", done)
	}
	x.shows("0\r\nkode-0-")
	if a := admin.refused(409, "already_decided", "POST", "/v1/approvals/"+r["id"].(string)+"/deny", nil); a.object(t)["status"] != "approved" {
		t.Errorf("already_decided carries %s", a.Data)
	}
	eventually(t, "delivery", 5*time.Second, func() bool {
		return admin.ok("GET", "/v1/approvals/"+r["id"].(string), nil).object(t)["delivered_at"] != nil
	})

	run("touch /root/bukti")
	r = pending(admin, "touch /root/bukti")
	approver.ok("POST", "/v1/approvals/"+r["id"].(string)+"/deny", nil)
	x.shows("kode-77-")
	if _, err := world.Machine("test -e /root/bukti"); err == nil {
		t.Error("a denied command ran")
	}

	// A lie about the session is noticed where the kernel numbers the logins.
	x.screen.Reset()
	other := newSession(admin, "lain", nil)
	x.types("JENTERA_SESSION=" + other + " jentera-sudo id -g; echo kode-$?-\r")
	lie := pending(admin, "id -g")
	if r["session_check"] == "match" && lie["session_check"] != "mismatch" {
		t.Errorf("session_check of a lie = %v", lie["session_check"])
	}

	// Giving up cancels it.
	x.types("\x03")
	eventually(t, "cancellation", 10*time.Second, func() bool {
		return admin.ok("GET", "/v1/approvals/"+lie["id"].(string), nil).object(t)["status"] == "cancelled"
	})
	admin.ok("POST", "/v1/sessions/"+other+"/terminate", nil)

	// "Always" covers exactly this command, until it is revoked.
	run("id -un")
	admin.ok("POST", approve(pending(admin, "id -un")), object{"always": true})
	x.shows("root\r\nkode-0-")
	run("id -un")
	x.shows("root\r\nkode-0-")
	rules := admin.ok("GET", "/v1/approval-rules", nil).list(t)
	if len(rules) != 1 || rules[0]["command"] != "id -un" {
		t.Fatalf("rules = %v", rules)
	}
	run("id -un root")
	r = pending(admin, "id -un root")
	admin.ok("POST", "/v1/approvals/"+r["id"].(string)+"/deny", nil)
	x.shows("kode-77-")
	admin.ok("DELETE", "/v1/approval-rules/"+rules[0]["id"].(string), nil)
	run("id -un")
	r = pending(admin, "id -un")
	admin.ok("POST", "/v1/approvals/"+r["id"].(string)+"/deny", nil)
	x.shows("kode-77-")

	// A file that the user can still change is never "always".
	run("cat /tmp/skrip")
	r = pending(admin, "cat /tmp/skrip")
	if r["can_always_allow"] != false {
		t.Errorf("request with a writable file = %v", r)
	}
	admin.refused(409, "always_not_allowed", "POST", approve(r), object{"always": true})
	admin.ok("POST", "/v1/approvals/"+r["id"].(string)+"/deny", nil)
	x.shows("kode-77-")

	// With a terminal the command can ask, so what is typed is part of it: never "always",
	// also not by a rule for the same command.
	run("id -gn")
	admin.ok("POST", approve(pending(admin, "id -gn")), object{"always": true})
	x.shows("kode-0-")
	run("-t id -gn")
	r = pending(admin, "id -gn")
	if r["terminal"] != true || r["can_always_allow"] != false {
		t.Errorf("request with a terminal = %v", r)
	}
	admin.refused(409, "always_not_allowed", "POST", approve(r), object{"always": true})
	admin.ok("POST", approve(r), object{})
	x.shows("kode-0-")
	for _, rule := range admin.ok("GET", "/v1/approval-rules", nil).list(t) {
		admin.ok("DELETE", "/v1/approval-rules/"+rule["id"].(string), nil)
	}
	run("-t passwd games")
	admin.ok("POST", approve(pending(admin, "passwd games")), object{})
	for _, question := range []string{"New password: ", "Retype new password: "} {
		x.shows(question)
		x.types("Rahasia-uji-123\r")
	}
	eventually(t, "the password", 10*time.Second, func() bool {
		line, err := world.Machine("getent shadow games")
		return err == nil && strings.HasPrefix(line, "games:$")
	})
	if strings.Contains(x.screen.String(), "Rahasia") {
		t.Error("the typed password is on the screen")
	}

	// A request outlives a restart of Jentera.
	run("id -G")
	r = pending(admin, "id -G")
	if err := world.StopAPI(false); err != nil {
		t.Fatal(err)
	}
	if err := world.StartAPI(); err != nil {
		t.Fatal(err)
	}
	eventually(t, "server connected again", 20*time.Second, func() bool {
		return admin.ok("GET", "/v1/servers/"+serverID, nil).object(t)["status"] == "connected"
	})
	admin.ok("POST", approve(r), object{})
	eventually(t, "session running again", 20*time.Second, func() bool {
		return admin.ok("GET", "/v1/sessions/"+id, nil).object(t)["status"] == "running"
	})
	x = admin.terminal(id, "")
	x.shows("kode-0-")

	// Permits are held while the server's files are not safe.
	if _, err := world.Machine("chown jentera /etc/jentera/*/izin.pub"); err != nil {
		t.Fatal(err)
	}
	if s := admin.ok("POST", "/v1/servers/"+serverID+"/check", nil).object(t); s["sudo"] != "held" || s["sudo_held_reason"] == nil {
		t.Errorf("server with an unsafe key = %v", s)
	}
	if _, err := world.Machine("chown root /etc/jentera/*/izin.pub"); err != nil {
		t.Fatal(err)
	}
	if s := admin.ok("POST", "/v1/servers/"+serverID+"/check", nil).object(t); s["sudo"] != "active" {
		t.Errorf("server after the repair = %v", s)
	}
}

// TestGit asks Jentera for a login from a terminal, over the socket that the SSH connection
// brings to the server. What GitHub would say is tested next to the repository of git.
func TestGit(t *testing.T) {
	admin := open(t, "admin")
	id := newSession(admin, "git", nil)
	x := admin.terminal(id, "")
	x.types(`clear; printf 'protocol=https\nhost=github.com\npath=acme/web.git\n\n' | GIT_TERMINAL_PROMPT=0 git credential fill; echo selesai-$((40+2))` + "\r")
	x.shows("selesai-42")
	x.shows("Jentera: GitHub belum dihubungkan. User bisa menghubungkannya sekali untuk semua server di " + base + "/koneksi")
	admin.ok("POST", "/v1/sessions/"+id+"/terminate", nil)

	form := admin.ok("POST", "/v1/git/github", object{"organization": "acme"}).object(t)
	if to := form["url"].(string); !strings.HasPrefix(to, "https://github.com/organizations/acme/settings/apps/new?state=") || form["manifest"].(object)["redirect_url"] != base+"/koneksi/github" {
		t.Errorf("form = %v", form)
	}
	admin.refused(404, "git_expired", "POST", "/v1/git/github/finish", object{"state": "salah", "code": "x"})
	admin.refused(400, "bad_organization", "POST", "/v1/git/github", object{"organization": "a/b"})
	if list := admin.ok("GET", "/v1/git/apps", nil).list(t); len(list) != 0 {
		t.Errorf("apps = %v", list)
	}
}

// Another Jentera on the same server: it asks for nothing here without a person, and its
// removal costs this one only a short interruption.
func TestSharedServer(t *testing.T) {
	admin := open(t, "admin")
	id := newSession(admin, "bersama", nil)
	x := admin.terminal(id, "")
	x.types("jentera-sudo id -un; echo kode-$?-\r")
	admin.ok("POST", "/v1/approvals/"+pending(admin, "id -un")["id"].(string)+"/approve", object{"always": true})
	x.shows("root\r\nkode-0-")

	// The real script, with the id, name, and login key of a second Jentera.
	command := admin.ok("POST", "/v1/servers/"+serverID+"/enrollments", nil).object(t)["command"].(string)
	out, err := world.Machine(`set -eo pipefail
ssh-keygen -q -t ed25519 -N '' -f /root/lain
` + strings.TrimSuffix(command, " | sudo bash") + ` | sed -E "s|^JENTERA_ID=.*|JENTERA_ID='lain'|; s|^JENTERA_NAME=.*|JENTERA_NAME='Jentera Lain'|; s|^LOGIN_KEY=.*|LOGIN_KEY='$(cat /root/lain.pub)'|" >/root/lain.sh
bash /root/lain.sh`)
	if err != nil {
		t.Fatal(err)
	}
	ours := admin.ok("POST", "/v1/servers/"+serverID+"/check", nil).object(t)
	if ours["sudo"] != "active" || ours["status"] != "connected" {
		t.Errorf("our server after the second installation = %v\n%s", ours, out)
	}

	// The rule still answers our own terminal, but not a login of the other Jentera.
	x.screen.Reset()
	x.types("jentera-sudo id -un; echo kode-$?-\r")
	x.shows("root\r\nkode-0-")
	x.screen.Reset()
	x.types("echo id-$JENTERA_ID-\r")
	x.until("JENTERA_ID", func() bool { return regexp.MustCompile(`id-[0-9a-f-]{36}-`).MatchString(x.screen.String()) })
	jentera := regexp.MustCompile(`id-([0-9a-f-]{36})-`).FindStringSubmatch(x.screen.String())[1]
	asOther := "ssh -i /root/lain -o StrictHostKeyChecking=no -p 12222 jentera@127.0.0.1 "
	if out, err := world.Machine(asOther + "jentera-sudo id -un"); err == nil || !strings.Contains(out, "JENTERA_ID") {
		t.Errorf("a request without JENTERA_ID: %v\n%s", err, out)
	}
	for _, claim := range []string{"", " JENTERA_SESSION=" + id} {
		answered := make(chan string, 1)
		go func() {
			out, _ := world.Machine(asOther + "JENTERA_ID=" + jentera + claim + " jentera-sudo id -un; echo kode-$?-")
			answered <- out
		}()
		r := pending(admin, "id -un")
		if r["session_check"] == "match" {
			t.Errorf("a request from the other Jentera = %v", r)
		}
		admin.ok("POST", "/v1/approvals/"+r["id"].(string)+"/deny", nil)
		if out := <-answered; !strings.Contains(out, "kode-77-") {
			t.Errorf("denied request of the other Jentera:\n%s", out)
		}
	}

	// Removing the other one cuts every SSH connection. Ours comes back by itself.
	if out, err := world.Machine("bash /root/lain.sh cabut lain"); err != nil {
		t.Fatal(out)
	}
	x.until("the loss", func() bool { return x.session["status"] == "disconnected" })
	x.until("the return", func() bool { return x.session["status"] == "running" })
	x.screen.Reset()
	x.types("jentera-sudo id -un; echo kode-$?-\r")
	x.shows("root\r\nkode-0-")

	for _, rule := range admin.ok("GET", "/v1/approval-rules", nil).list(t) {
		admin.ok("DELETE", "/v1/approval-rules/"+rule["id"].(string), nil)
	}
	admin.ok("POST", "/v1/sessions/"+id+"/terminate", nil)
}

func TestConfirmation(t *testing.T) {
	admin := open(t, "admin")
	confirm := func(a answer, as string) string {
		t.Helper()
		if a.status != 403 || a.Error != "confirmation_required" {
			t.Fatalf("answer %d %s, want confirmation_required", a.status, a.Error)
		}
		return admin.followAs(a.object(t)["confirmation_url"].(string), as)
	}
	set := func(level string) answer {
		return admin.call("PATCH", "/v1/settings", object{"sudo_confirmation": level, "return_to": "/pengaturan?tab=izin"})
	}
	level := func() any { return admin.ok("GET", "/v1/settings", nil).object(t)["sudo_confirmation"] }

	// A provider that cannot do it is found out before the switch is on.
	world.Provider.SetMFA(false)
	if to := confirm(set("mfa"), "admin"); to != "/pengaturan?confirmation=confirmation_unsupported&tab=izin" || level() != "off" {
		t.Errorf("without MFA: ended at %s with %v", to, level())
	}
	world.Provider.SetMFA(true)
	if to := confirm(set("mfa"), "admin"); to != "/pengaturan?confirmation=ok&tab=izin" || level() != "mfa" {
		t.Errorf("with MFA: ended at %s with %v", to, level())
	}

	id := newSession(admin, "konfirmasi", nil)
	x := admin.terminal(id, "")
	x.types("jentera-sudo id -u; echo kode-$?-\r")
	r := pending(admin, "id -u")
	path := "/v1/approvals/" + r["id"].(string)
	status := func() any { return admin.ok("GET", path, nil).object(t)["status"] }
	if to := confirm(admin.call("POST", path+"/approve", object{"return_to": "/izin"}), "batal"); to != "/izin?confirmation=confirmation_cancelled" {
		t.Errorf("cancelled: ended at %s", to)
	}
	if to := confirm(admin.call("POST", path+"/approve", object{"return_to": "/izin"}), "penyetuju"); to != "/izin?confirmation=confirmation_failed" || status() != "pending" {
		t.Errorf("as someone else: ended at %s with %v", to, status())
	}
	// Someone else's browser cannot use the link.
	a := admin.call("POST", path+"/approve", object{"return_to": "/izin"})
	if to := open(t, "penyetuju").followAs(a.object(t)["confirmation_url"].(string), "admin"); to != "/izin?confirmation=confirmation_expired" || status() != "pending" {
		t.Errorf("in another browser: ended at %s with %v", to, status())
	}
	if to := confirm(admin.call("POST", path+"/approve", object{"return_to": "/izin"}), "admin"); to != "/izin?confirmation=ok" || status() != "approved" {
		t.Errorf("confirmed: ended at %s with %v", to, status())
	}
	x.shows("0\r\nkode-0-")

	if to := confirm(set("off"), "admin"); !strings.Contains(to, "confirmation=ok") || level() != "off" {
		t.Errorf("turning it off: ended at %s with %v", to, level())
	}
	admin.ok("POST", "/v1/sessions/"+id+"/terminate", nil)
}

const appAddress = "jentera://auth"

func TestAppLogin(t *testing.T) {
	const verifier = "verifier-yang-panjangnya-sedikitnya-43-karakter"
	sum := sha256.Sum256([]byte(verifier))
	start := func(redirect string) string {
		return base + "/v1/auth/app/login?" + url.Values{"redirect_uri": {redirect}, "state": {"state-acak-aplikasi"}, "name": {"HP Admin"},
			"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}}.Encode()
	}
	// The system browser, where nobody is logged in to Jentera.
	system := open(t, "")
	query := func(to string) url.Values {
		t.Helper()
		u, err := url.Parse(to)
		if err != nil || !strings.HasPrefix(to, appAddress+"?") {
			t.Fatalf("ended at %s, want the app", to)
		}
		return u.Query()
	}
	for _, evil := range []string{"https://evil.example/auth", "jentera://auth.evil", "http://127.0.0.1:80@evil.example/auth", "http://localhost:4000/auth"} {
		res, err := system.http.Get(start(evil))
		if err != nil || res.StatusCode != 400 {
			t.Errorf("redirect_uri %s: %v %v", evil, res.Status, err)
		}
		_ = res.Body.Close()
	}
	if q := query(system.followAs(start(appAddress), "batal")); q.Get("error") != "login_cancelled" || q.Get("state") != "state-acak-aplikasi" {
		t.Errorf("a cancelled login brought back %v", q)
	}
	q := query(system.followAs(start(appAddress), "admin"))
	if q.Get("state") != "state-acak-aplikasi" {
		t.Errorf("brought back %v", q)
	}
	system.refused(401, "unauthenticated", "GET", "/v1/auth/me", nil)
	app := &browser{t: t, name: "admin", http: &http.Client{Timeout: 40 * time.Second, Transport: newAddress()}}
	exchange := func(code, verifier string) answer {
		return app.callFrom("", "POST", "/v1/auth/app/token", object{"code": code, "code_verifier": verifier})
	}
	if a := exchange(q.Get("code"), strings.Repeat("x", 43)); a.Error != "invalid_code" {
		t.Errorf("another app's exchange: %d %s", a.status, a.Error)
	}
	if a := exchange(q.Get("code"), verifier); a.Error != "invalid_code" {
		t.Errorf("a code that was tried before: %d %s", a.status, a.Error)
	}
	token := exchange(query(system.followAs(start(appAddress), "admin")).Get("code"), verifier)
	app.token = token.object(t)["token"].(string)

	if me := app.ok("GET", "/v1/auth/me", nil).object(t); me["name"] != "Admin" {
		t.Errorf("me = %v", me)
	}
	conn, _, err := app.dial("/v1/events")
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	admin := open(t, "admin")
	var id string
	for _, l := range admin.ok("GET", "/v1/auth/logins", nil).list(t) {
		if l["name"] == "HP Admin" && l["app"] == true && l["current"] == false {
			id = l["id"].(string)
		}
	}

	// A repeated verification happens in the system browser and counts only for the app.
	change := object{"sudo_confirmation": "basic", "return_to": appAddress}
	app.refused(400, "bad_return_to", "PATCH", "/v1/settings", object{"sudo_confirmation": "basic", "return_to": "https://evil.example/"})
	level := func() any { return admin.ok("GET", "/v1/settings", nil).object(t)["sudo_confirmation"] }
	confirm := func(as string) url.Values {
		a := app.refused(403, "confirmation_required", "PATCH", "/v1/settings", change)
		return query(open(t, "").followAs(a.object(t)["confirmation_url"].(string), as))
	}
	if q := confirm("penyetuju"); q.Get("confirmation") != "confirmation_failed" {
		t.Errorf("verified as someone else: %v", q)
	}
	code := confirm("admin").Get("confirmation_code")
	if code == "" || level() != "off" {
		t.Errorf("code %q, level %v before the app came back", code, level())
	}
	admin.refused(400, "invalid_code", "POST", "/v1/auth/app/confirm", object{"confirmation_code": code})
	app.ok("POST", "/v1/auth/app/confirm", object{"confirmation_code": confirm("admin").Get("confirmation_code")})
	if level() != "basic" {
		t.Errorf("level %v after the confirmation", level())
	}
	change["sudo_confirmation"] = "off"
	app.ok("POST", "/v1/auth/app/confirm", object{"confirmation_code": confirm("admin").Get("confirmation_code")})

	open(t, "pengamat").refused(404, "not_found", "DELETE", "/v1/auth/logins/"+id, nil)
	admin.ok("DELETE", "/v1/auth/logins/"+id, nil)
	app.refused(401, "unauthenticated", "GET", "/v1/auth/me", nil)
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func TestEmergencyStop(t *testing.T) {
	admin, operator, viewer := open(t, "admin"), open(t, "operator"), open(t, "pengamat")
	id := newSession(admin, "darurat", nil)
	x := admin.terminal(id, "")
	ask := func(command string) string {
		x.screen.Reset()
		x.types("clear; jentera-sudo " + command + "; echo kode-$?-\r")
		return "/v1/approvals/" + pending(admin, command)["id"].(string)
	}
	admin.ok("POST", ask("id -un")+"/approve", object{"always": true})
	x.shows("kode-0-")
	ask("id -g")
	viewer.refused(403, "forbidden", "POST", "/v1/emergency/stop", object{})
	state := operator.ok("POST", "/v1/emergency/stop", object{"note": "uji"}).object(t)
	if state["stopped"] != true || state["note"] != "uji" || state["by"].(object)["name"] != "Operator" {
		t.Errorf("state = %v", state)
	}
	x.shows("kode-77-") // the pending request was denied

	// Not even the command that is always allowed.
	held := ask("id -un")
	admin.refused(409, "ai_stopped", "POST", held+"/approve", object{})

	if err := world.StopAPI(false); err != nil {
		t.Fatal(err)
	}
	if err := world.StartAPI(); err != nil {
		t.Fatal(err)
	}
	if admin.ok("GET", "/v1/emergency", nil).object(t)["stopped"] != true {
		t.Error("a restart ended the stop")
	}
	operator.refused(403, "forbidden", "POST", "/v1/emergency/resume", object{})
	admin.ok("POST", "/v1/emergency/resume", object{})
	admin.refused(409, "not_stopped", "POST", "/v1/emergency/resume", object{})
	x = admin.terminal(id, "")
	x.until("the session", func() bool { return x.session["status"] == "running" })
	eventually(t, "the waiting request", 10*time.Second, func() bool { return admin.call("POST", held+"/approve", object{}).status == 200 })
	x.shows("root\r\nkode-0-")
	x.screen.Reset()
	x.types("jentera-sudo id -un; echo kode-$?-\r")
	x.shows("root\r\nkode-0-")
	for _, rule := range admin.ok("GET", "/v1/approval-rules", nil).list(t) {
		admin.ok("DELETE", "/v1/approval-rules/"+rule["id"].(string), nil)
	}
	admin.ok("POST", "/v1/sessions/"+id+"/terminate", nil)
}

// send makes a request with a raw body and returns the whole answer.
func (b *browser) send(method, path string, body []byte, header http.Header) (*http.Response, []byte) {
	b.t.Helper()
	req := must(http.NewRequest(method, cmp.Or(b.local, base)+path, bytes.NewReader(body)))
	for name, values := range header {
		req.Header[name] = values
	}
	req.Header.Set("Origin", base)
	req.Header.Set("Content-Type", "application/octet-stream")
	res, err := b.http.Do(req)
	if err != nil {
		b.t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	return res, must(io.ReadAll(res.Body))
}

func TestFiles(t *testing.T) {
	admin := open(t, "admin")
	if out, err := world.Machine("rm -rf /tmp/uji; mkdir -m 755 /tmp/uji; chown jentera: /tmp/uji; ln -s /etc /tmp/uji/keluar; echo rahasia >/tmp/uji/root.txt; chmod 600 /tmp/uji/root.txt"); err != nil {
		t.Fatal(out)
	}
	open(t, "pengamat").refused(403, "forbidden", "GET", "/v1/servers/"+serverID+"/files", nil)
	if home := admin.ok("GET", "/v1/servers/"+serverID+"/files", nil).object(t); home["path"] != "/home/jentera" {
		t.Errorf("home = %v", home["path"])
	}
	testFiles(t, admin, serverID, "/tmp/uji")

	at := func(p string) string {
		return "/v1/servers/" + serverID + "/files/content?path=" + url.QueryEscape("/tmp/uji/"+p)
	}
	admin.refused(409, "file_permission_denied", "GET", at("root.txt"), nil)
	admin.refused(409, "not_a_file", "GET", at("keluar"), nil)
	list := admin.ok("GET", "/v1/servers/"+serverID+"/files?path=/tmp/uji/keluar", nil).object(t)
	if list["path"] != "/etc" {
		t.Errorf("a symlink leads to %v", list["path"])
	}
	api := "/v1/servers/" + serverID + "/files/"
	if f := admin.ok("GET", api+"stat?path=/tmp/uji/keluar", nil).object(t); f["type"] != "symlink" || f["target"] != "/etc" || f["target_type"] != "directory" {
		t.Errorf("stat = %v", f)
	}
	// Permissions stay when a file is saved, and a link stays a link.
	if out, err := world.Machine("cd /tmp/uji && echo a >jalan.sh && chown jentera: jalan.sh && chmod 750 jalan.sh && ln -s jalan.sh link.sh"); err != nil {
		t.Fatal(out)
	}
	if res, body := admin.send("PUT", at("link.sh"), []byte("isi baru"), http.Header{"If-Match": {"*"}}); res.StatusCode != 200 {
		t.Errorf("saving through a link: %s %s", res.Status, body)
	}
	if out, _ := world.Machine("cd /tmp/uji && stat -c '%a %U' jalan.sh && cat link.sh && readlink link.sh"); out != "750 jentera\nisi barujalan.sh\n" {
		t.Errorf("after saving: %q", out)
	}
	if f := admin.ok("POST", api+"chmod", object{"path": "/tmp/uji/jalan.sh", "mode": "0600"}).object(t); f["mode"] != "0600" {
		t.Errorf("chmod = %v", f)
	}
	admin.ok("POST", api+"copy", object{"from": "/tmp/uji/keluar", "to": "/tmp/uji/salinan"})
	admin.ok("POST", api+"delete", object{"path": "/tmp/uji/salinan", "recursive": true})
	if _, err := world.Machine("test -L /tmp/uji/keluar && test -e /etc/passwd && test ! -e /tmp/uji/salinan"); err != nil {
		t.Error("deleting a link touched its target")
	}
	for _, p := range []string{"/", "/home", "/home/jentera"} {
		admin.refused(409, "file_permission_denied", "POST", api+"delete", object{"path": p, "recursive": true})
	}

	large := make([]byte, 5<<20+123)
	_, _ = rand.Read(large)
	path := upload(t, admin, serverID, "/tmp/uji/besar.bin", large)
	res, got := admin.send("GET", path+"&download=true", nil, nil)
	if res.StatusCode != 200 || !bytes.Equal(got, large) || !strings.HasPrefix(res.Header.Get("Content-Disposition"), "attachment") {
		t.Errorf("download: %s, %d bytes, %v", res.Status, len(got), res.Header)
	}
	res, got = admin.send("GET", path, nil, http.Header{"Range": {"bytes=3000000-"}})
	if res.StatusCode != 206 || !bytes.Equal(got, large[3000000:]) {
		t.Errorf("range: %s, %d bytes", res.Status, len(got))
	}
	if res, _ = admin.send("GET", path, nil, http.Header{"Range": {"bytes=99999999-"}}); res.StatusCode != 416 {
		t.Errorf("range after the end: %s", res.Status)
	}

	// A download may take longer than the write timeout.
	if out, err := world.Machine("head -c 60000000 /dev/zero >/tmp/uji/panjang && chmod 644 /tmp/uji/panjang"); err != nil {
		t.Fatal(out)
	}
	slow, err := admin.http.Get(base + at("panjang"))
	if err != nil {
		t.Fatal(err)
	}
	total := int64(0)
	for range 4 {
		time.Sleep(time.Second)
		n, _ := io.CopyN(io.Discard, slow.Body, 10_000_000)
		total += n
	}
	n, err := io.Copy(io.Discard, slow.Body)
	_ = slow.Body.Close()
	if total += n; total != 60_000_000 {
		t.Errorf("a slow download ended after %d bytes: %v", total, err)
	}

	// The folders that an AI connection may use.
	svc := files.New(oneServer{t}, audit.New(nil))
	roots := []string{"/tmp/uji"}
	if _, err := svc.List(t.Context(), uuid.Nil, roots, "/tmp/uji"); err != nil {
		t.Error(err)
	}
	for _, p := range []string{"/tmp", "/etc/passwd", "/tmp/uji/keluar/passwd", "/tmp/uji/../../etc/passwd", "/tmp/ujian"} {
		if _, err := svc.Read(t.Context(), uuid.Nil, roots, p, 0, 100); core.ErrorCode(err) != "file_permission_denied" {
			t.Errorf("reading %s outside the roots: %v", p, err)
		}
	}
}

// upload sends data in chunks and returns the address to read it.
func upload(t *testing.T, b *browser, server, p string, data []byte) string {
	t.Helper()
	u := b.ok("POST", "/v1/servers/"+server+"/uploads", object{"path": p, "size": len(data), "purpose": "uji unggah"}).object(t)
	path, chunk := "/v1/uploads/"+u["id"].(string), int(u["chunk_size"].(float64))
	b.refused(409, "upload_incomplete", "POST", path+"/complete", nil)
	open(t, "operator").refused(404, "not_found", "GET", path, nil)
	for offset := 0; offset < len(data); offset += chunk {
		part := data[offset:min(offset+chunk, len(data))]
		address := fmt.Sprintf("%s?offset=%d", path, offset)
		if res, body := b.send("PUT", address, part, nil); res.StatusCode != 200 {
			t.Fatalf("chunk at %d: %s %s", offset, res.Status, body)
		}
		if res, body := b.send("PUT", address, part, nil); res.StatusCode != 409 && res.StatusCode != 413 {
			t.Fatalf("the same chunk again: %s %s", res.Status, body)
		}
	}
	b.ok("POST", path+"/complete", nil)
	b.refused(409, "file_exists", "POST", "/v1/servers/"+server+"/uploads", object{"path": p, "size": 1})
	return "/v1/servers/" + server + "/files/content?path=" + url.QueryEscape(p)
}

// testFiles does what works the same on every platform in folder, which is empty or not.
func testFiles(t *testing.T, b *browser, server, folder string) {
	t.Helper()
	api := "/v1/servers/" + server + "/files"
	at := func(p string) string {
		return api + "/content?path=" + url.QueryEscape(folder+"/"+p) + "&purpose=catatan"
	}
	status := func(want int, res *http.Response, body []byte) {
		t.Helper()
		if res.StatusCode != want {
			t.Errorf("%s: %s %s, want %d", res.Request.URL, res.Status, body, want)
		}
	}
	b.refused(404, "file_not_found", "GET", at("tidak ada"), nil)
	b.refused(400, "validation_error", "GET", api+"?path=relatif", nil)
	b.ok("POST", api+"/mkdir", object{"path": folder + "/Baru"})
	b.refused(409, "file_exists", "POST", api+"/mkdir", object{"path": folder + "/Baru"})

	name := "Baru/catatan é.txt"
	res, body := b.send("PUT", at(name), []byte("satu"), nil)
	status(200, res, body)
	first := res.Header.Get("ETag")
	res, body = b.send("PUT", at(name), []byte("dua"), nil)
	status(409, res, body) // exists
	res, body = b.send("GET", at(name), nil, nil)
	status(200, res, body)
	if string(body) != "satu" || res.Header.Get("ETag") != first || res.Header.Get("Content-Type") != "application/octet-stream" {
		t.Errorf("read %q %v", body, res.Header)
	}
	res, body = b.send("PUT", at(name), []byte("dua"), http.Header{"If-Match": {first}})
	status(200, res, body)
	res, body = b.send("PUT", at(name), []byte("tiga"), http.Header{"If-Match": {first}})
	status(409, res, body) // changed
	res, body = b.send("PUT", at("besar"), make([]byte, 2<<20+1), nil)
	status(413, res, body)

	b.ok("POST", api+"/move", object{"from": folder + "/" + name, "to": folder + "/Baru/pindah.txt"})
	list := b.ok("GET", api+"?path="+url.QueryEscape(folder+"/Baru"), nil).object(t)["entries"].([]any)
	if len(list) != 1 || list[0].(object)["name"] != "pindah.txt" || list[0].(object)["size"] != 3.0 {
		t.Errorf("list = %v", list)
	}
	found := b.ok("GET", api+"/search?q=PINDAH&path="+url.QueryEscape(folder), nil).object(t)["entries"].([]any)
	if len(found) != 1 || found[0].(object)["path"] != folder+"/Baru/pindah.txt" {
		t.Errorf("found = %v", found)
	}
	b.refused(409, "directory_not_empty", "POST", api+"/delete", object{"path": folder + "/Baru"})
	b.ok("POST", api+"/delete", object{"path": folder + "/Baru", "recursive": true})
	b.refused(404, "file_not_found", "GET", api+"/stat?path="+url.QueryEscape(folder+"/Baru"), nil)
}

// oneServer is the pretend server for tests of what has no route yet.
type oneServer struct{ t *testing.T }

func (s oneServer) Name(context.Context, uuid.UUID) (string, error) { return "uji", nil }

func (s oneServer) Dial(context.Context, uuid.UUID) (*server.Conn, error) {
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	key := must(ssh.NewSignerFromKey(private))
	if out, err := world.Machine("echo '" + strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key.PublicKey()))) + "' >>/etc/ssh/jentera/authorized_keys"); err != nil {
		s.t.Fatal(out)
	}
	client, err := ssh.Dial("tcp", "127.0.0.1:12222", &ssh.ClientConfig{User: "jentera", Auth: []ssh.AuthMethod{ssh.PublicKeys(key)},
		HostKeyCallback: ssh.InsecureIgnoreHostKey()}) //nolint:gosec // the pretend server
	return &server.Conn{Client: client, Platform: server.PlatformLinux}, err
}

// Commands without a terminal have no route of their own yet: AI connections use them.
func TestExec(t *testing.T) {
	conn, err := oneServer{t}.Dial(t.Context(), uuid.Nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	run := func(in server.ExecInput) (string, int) {
		t.Helper()
		var out bytes.Buffer
		code, err := conn.Exec(t.Context(), in, &out, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		return out.String(), code
	}
	if out, code := run(server.ExecInput{Argv: []string{"printf", "%s|", "a b", "'", "$HOME"}}); out != "a b|'|$HOME|" || code != 0 {
		t.Errorf("argv: %q %d", out, code)
	}
	if out, code := run(server.ExecInput{Script: `pwd; echo "$KATA"; cat; exit 3`, Cwd: "/usr/bin", Env: map[string]string{"KATA": "dua 'kata'"}, Stdin: strings.NewReader("masuk")}); !strings.HasSuffix(out, "bin\ndua 'kata'\nmasuk") || code != 3 {
		t.Errorf("script: %q %d", out, code)
	}
	if _, code := run(server.ExecInput{Script: "true", Cwd: "/tidak/ada"}); code != server.ExitNoFolder {
		t.Errorf("a missing folder: %d", code)
	}
	// Stopping ends what the command started too, also when it ignores the request.
	for _, script := range []string{"sleep 7531 & sleep 7531", "trap '' TERM; sleep 7531; sleep 7531"} {
		ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
		if _, err := conn.Exec(ctx, server.ExecInput{Script: script}, io.Discard, io.Discard); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("%s: %v", script, err)
		}
		cancel()
		eventually(t, "the end of "+script, 5*time.Second, func() bool { _, err := world.Machine("pgrep -f '[s]leep 7531'"); return err != nil })
	}
}

func TestWindowsPC(t *testing.T) {
	admin := open(t, "admin")
	pc := mock.NewPC(base)
	admin.refused(400, "validation_error", "POST", "/v1/servers", object{"name": "PC", "platform": "windows"})
	admin.refused(400, "validation_error", "POST", "/v1/servers", object{"name": "PC", "platform": "windows", "public_key": "ssh-rsa AAAA"})
	created := admin.ok("POST", "/v1/servers", object{"name": "PC Admin", "description": "untuk menulis kode", "platform": "windows", "public_key": pc.PublicKey()}).object(t)
	access := created["agent"].(object)
	pc.ServerID, pc.LoginKey = access["server_id"].(string), access["login_key"].(string)
	path := "/v1/servers/" + pc.ServerID
	if s := created["server"].(object); s["status"] != "pending" || s["description"] != "untuk menulis kode" || created["enrollment"] != nil {
		t.Errorf("created = %v", created)
	}
	admin.refused(409, "unsupported", "POST", path+"/enrollments", nil)
	admin.refused(409, "unsupported", "POST", path+"/host-key/scan", nil)

	stranger := mock.NewPC(base)
	stranger.ServerID, stranger.LoginKey = pc.ServerID, pc.LoginKey
	if code, _ := stranger.Serve(); code != 4401 {
		t.Errorf("a PC with another key: %d, want 4401", code)
	}
	stranger.ServerID = "01a2c846-34b0-7c8e-99e8-cbdda1a40792"
	if code, _ := stranger.Serve(); code != 404 {
		t.Errorf("an unknown server: %d, want 404", code)
	}

	ended := make(chan int, 8)
	connect := func() {
		t.Helper()
		go func() { code, _ := pc.Serve(); ended <- code }()
		eventually(t, "the PC connected", 10*time.Second, func() bool { return admin.ok("GET", path, nil).object(t)["status"] == "connected" })
	}
	endsWith := func(want int) {
		t.Helper()
		select {
		case code := <-ended:
			if code != want {
				t.Errorf("the connection closed with %d, want %d", code, want)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("the connection did not close with %d", want)
		}
	}
	connect()
	if s := admin.ok("GET", path, nil).object(t); s["host"] != "PC-UJI" || s["username"] != `PC-UJI\uji` || s["agent_version"] != "0.0.1" || s["sudo"] != "off" {
		t.Errorf("server = %v", s)
	}
	admin.ok("POST", path+"/check", nil)
	projects := func() any { return admin.ok("GET", path, nil).object(t)["project_folder"] }
	if home, _ := os.UserHomeDir(); projects() != home+"/projects" {
		t.Errorf("project folder = %v", projects())
	}
	if err := pc.SetProjectFolder("/D:/Kerja"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the folder that the PC chose", 5*time.Second, func() bool { return projects() == "/D:/Kerja" })
	admin.refused(409, "unsupported", "PATCH", path, object{"project_folder": "/tmp"})
	admin.refused(409, "unsupported", "PATCH", path, object{"heavy_limit": 1})
	testFiles(t, admin, pc.ServerID, t.TempDir())
	upload(t, admin, pc.ServerID, t.TempDir()+"/unggahan", []byte("lewat PC"))

	admin.refused(400, "working_directory_missing", "POST", "/v1/sessions", object{"server_id": pc.ServerID, "name": "x", "working_directory": "/tidak/ada"})
	id := admin.ok("POST", "/v1/sessions", object{"server_id": pc.ServerID, "name": "di pc", "working_directory": "/tmp", "cols": 90, "rows": 20}).object(t)["id"].(string)
	x := admin.terminal(id, "")
	x.types("pwd; stty size; echo sesi-$JENTERA_SESSION\r")
	x.shows("/tmp\r\n20 90\r\nsesi-" + id)

	// A person at the PC takes it.
	if err := pc.TakeLocal(id, true, 70, 15); err != nil {
		t.Fatal(err)
	}
	control := func() object { return x.session["control"].(object) }
	x.until("control at the PC", func() bool { return control()["local"] == true && control()["holder"] == nil })
	if x.session["cols"] != 70.0 {
		t.Errorf("cols = %v", x.session["cols"])
	}
	x.types("echo jangan\r")
	x.until("a refusal", func() bool { return len(x.errors) > 0 })
	admin.ok("POST", "/v1/sessions/"+id+"/control", object{"action": "take"})
	x.until("control in Jentera", func() bool { return control()["local"] == false && control()["holder"] != nil })
	if pc.Holder(id) != "Admin" {
		t.Errorf("the PC shows %q in control", pc.Holder(id))
	}

	// Nothing is lost or repeated over a broken connection.
	x.types("sleep 1; echo hasil-$((40+2))\r")
	time.Sleep(300 * time.Millisecond)
	pc.Drop()
	<-ended
	x.until("the loss", func() bool { return x.session["status"] == "disconnected" })
	time.Sleep(time.Second)
	connect()
	x.shows("hasil-42")
	x.types("echo masih\r")
	x.shows("\r\nmasih\r\n")
	if n := strings.Count(x.screen.String(), "hasil-42"); n != 1 {
		t.Errorf("the output came %d times:\n%s", n, x.screen.String())
	}

	// A second connection of the same PC replaces the first.
	go func() { code, _ := pc.Serve(); ended <- code }()
	endsWith(4409)
	eventually(t, "running on the new connection", 10*time.Second, func() bool {
		return admin.ok("GET", "/v1/sessions/"+id, nil).object(t)["status"] == "running"
	})

	other := admin.ok("POST", "/v1/sessions", object{"server_id": pc.ServerID, "name": "dihentikan"}).object(t)["id"].(string)
	pc.StopLocal(other)
	eventually(t, "ended at the PC", 5*time.Second, func() bool {
		return admin.ok("GET", "/v1/sessions/"+other, nil).object(t)["ended_reason"] == "terminated"
	})

	admin.ok("PATCH", path, object{"enabled": false, "name": "PC Kantor"})
	endsWith(4403)
	if code, _ := pc.Serve(); code != 4403 {
		t.Errorf("a disabled PC: %d, want 4403", code)
	}
	admin.ok("PATCH", path, object{"enabled": true})
	connect()
	x.until("the return", func() bool { return x.session["status"] == "running" })
	admin.ok("POST", "/v1/sessions/"+id+"/terminate", nil)

	pc.Key = mock.NewPC(base).Key
	admin.ok("PUT", path+"/agent-key", object{"public_key": pc.PublicKey()})
	endsWith(4401)
	connect()
	admin.ok("DELETE", path, nil)
	endsWith(4404)
}

// recorded returns the text of a recording and its events after the header.
func recorded(b *browser, id string) (output string, events [][]any) {
	b.t.Helper()
	res, raw := b.send("GET", "/v1/sessions/"+id+"/recording", nil, nil)
	if res.StatusCode == 404 {
		return "", nil
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	var header object
	if json.Unmarshal([]byte(lines[0]), &header) != nil || header["version"] != 2.0 || header["width"].(float64) < 1 || header["height"].(float64) < 1 ||
		!strings.HasPrefix(res.Header.Get("Content-Type"), "application/x-asciicast") {
		b.t.Fatalf("recording: %s %s", res.Header.Get("Content-Type"), lines[0])
	}
	var last float64
	for _, line := range lines[1:] {
		var event []any
		if err := json.Unmarshal([]byte(line), &event); err != nil || len(event) != 3 || event[0].(float64) < last {
			b.t.Fatalf("event %q after %v: %v", line, last, err)
		}
		last = event[0].(float64)
		if event[1] == "o" {
			output += event[2].(string)
		}
		events = append(events, event)
	}
	return output, events
}

func TestRecording(t *testing.T) {
	admin, operator, viewer, nobody := open(t, "admin"), open(t, "operator"), open(t, "pengamat"), open(t, "")
	id := newSession(admin, "direkam", nil)
	path := "/v1/sessions/" + id + "/recording"
	x := admin.terminal(id, "")
	x.types("echo satu-$((40+2)) é€😀\r")
	x.shows("satu-42 é€😀")
	if admin.ok("GET", "/v1/sessions/"+id, nil).object(t)["recording"] != true {
		t.Error("the session does not say that it is recorded")
	}
	eventually(t, "a recording of the running session", 15*time.Second, func() bool {
		text, _ := recorded(viewer, id)
		return strings.Contains(text, "satu-42 é€😀")
	})
	nobody.refused(401, "unauthenticated", "GET", path, nil)
	if res, _ := admin.send("GET", path+"?download=true", nil, nil); !strings.HasPrefix(res.Header.Get("Content-Disposition"), "attachment") {
		t.Error("download=true is not an attachment")
	}

	if err := x.conn.WriteJSON(object{"type": "resize", "cols": 101, "rows": 31}); err != nil {
		t.Fatal(err)
	}
	x.types("read -s rahasia; echo dua-$((40+2))\r")
	time.Sleep(time.Second)
	x.types("tidak-terekam\r")
	x.shows("dua-42")
	// What is still in memory is saved when Jentera stops, and recording goes on after it.
	if err := world.StopAPI(false); err != nil {
		t.Fatal(err)
	}
	if err := world.StartAPI(); err != nil {
		t.Fatal(err)
	}
	x = admin.terminal(id, "")
	x.until("the session", func() bool { return x.session["status"] == "running" })
	x.types("echo tiga-$((40+2))\r")
	x.shows("tiga-42")
	admin.ok("POST", "/v1/sessions/"+id+"/terminate", nil)
	eventually(t, "the whole recording", 10*time.Second, func() bool {
		text, _ := recorded(admin, id)
		return strings.Contains(text, "satu-42") && strings.Contains(text, "dua-42") && strings.Contains(text, "tiga-42")
	})
	text, events := recorded(admin, id)
	if strings.Contains(text, "tidak-terekam") {
		t.Error("what was typed without echo is recorded")
	}
	resized := false
	for _, event := range events {
		resized = resized || event[1] == "r" && event[2] == "101x31"
	}
	if !resized {
		t.Error("the new size is not recorded")
	}

	operator.refused(403, "forbidden", "DELETE", path, nil)
	admin.ok("DELETE", path, nil)
	admin.refused(404, "not_found", "DELETE", path, nil)
	admin.refused(404, "not_found", "GET", path, nil)

	// Turning it off deletes everything and records nothing more.
	operator.refused(403, "forbidden", "PATCH", "/v1/settings", object{"recording_days": 0})
	admin.refused(400, "validation_error", "PATCH", "/v1/settings", object{"recording_days": 366})
	id = newSession(admin, "direkam lagi", nil)
	x = admin.terminal(id, "")
	x.types("echo satu-$((40+2))\r")
	x.shows("satu-42")
	eventually(t, "a recording", 15*time.Second, func() bool { text, _ := recorded(admin, id); return strings.Contains(text, "satu-42") })
	settings := admin.ok("PATCH", "/v1/settings", object{"recording_days": 0}).object(t)
	if settings["recording_days"] != 0.0 || settings["sudo_confirmation"] != "off" {
		t.Errorf("settings = %v", settings)
	}
	x.types("echo dua-$((40+2))\r")
	x.shows("dua-42")
	quiet := newSession(admin, "tidak direkam", nil)
	if admin.ok("GET", "/v1/sessions/"+quiet, nil).object(t)["recording"] != false {
		t.Error("the session says that it is recorded")
	}
	admin.ok("POST", "/v1/sessions/"+quiet+"/terminate", nil)
	admin.ok("POST", "/v1/sessions/"+id+"/terminate", nil)
	time.Sleep(time.Second)
	for _, id := range []string{id, quiet} {
		if text, _ := recorded(admin, id); text != "" {
			t.Errorf("recorded although it is off: %q", text)
		}
	}
	admin.ok("PATCH", "/v1/settings", object{"recording_days": 7})
}

func TestPush(t *testing.T) {
	admin, approver, viewer := open(t, "admin"), open(t, "penyetuju"), open(t, "pengamat")
	kinds := []string{"approval", "agent_done", "approval"}
	subscribe := func(b *browser, phone *mock.Phone) object {
		endpoint, keys := phone.Subscription()
		return b.ok("POST", "/v1/push/subscriptions", object{"endpoint": endpoint, "keys": keys, "name": "HP " + b.name, "kinds": kinds}).object(t)
	}
	key := admin.ok("GET", "/v1/push", nil).object(t)["public_key"].(string)
	phones := []*mock.Phone{must(mock.NewPhone(key)), must(mock.NewPhone(key)), must(mock.NewPhone(key))}
	for _, phone := range phones {
		defer phone.Close()
	}
	got := func(phone *mock.Phone, within time.Duration) object {
		t.Helper()
		select {
		case message := <-phone.Received:
			return message
		case <-time.After(within):
			return nil
		}
	}

	endpoint, keys := phones[0].Subscription()
	for name, bad := range map[string]object{
		"kind":   {"endpoint": endpoint, "keys": keys, "name": "x", "kinds": []string{"semua"}},
		"key":    {"endpoint": endpoint, "keys": object{"p256dh": "AAAA", "auth": keys["auth"]}, "name": "x", "kinds": kinds},
		"secret": {"endpoint": endpoint, "keys": object{"p256dh": keys["p256dh"], "auth": "AAAA"}, "name": "x", "kinds": kinds},
		"none":   {"endpoint": endpoint, "name": "x", "kinds": kinds},
	} {
		if a := admin.call("POST", "/v1/push/subscriptions", bad); a.status != 400 {
			t.Errorf("a bad %s was accepted: %d", name, a.status)
		}
	}
	first := subscribe(admin, phones[0])
	if first["current"] != true || len(first["kinds"].([]any)) != 2 || first["endpoint"] != endpoint {
		t.Errorf("subscription = %v", first)
	}
	if again := subscribe(admin, phones[0]); again["id"] != first["id"] {
		t.Error("subscribing again made another subscription")
	}
	subscribe(approver, phones[1])
	seen := subscribe(viewer, phones[2])
	path := "/v1/push/subscriptions/" + first["id"].(string)
	viewer.refused(404, "not_found", "PATCH", path, object{"kinds": kinds})
	viewer.refused(404, "not_found", "DELETE", path, nil)
	viewer.refused(404, "not_found", "POST", path+"/test", nil)
	if list := viewer.ok("GET", "/v1/push", nil).object(t)["subscriptions"].([]any); len(list) != 1 || list[0].(object)["id"] != seen["id"] {
		t.Errorf("subscriptions of the viewer = %v", list)
	}

	admin.ok("POST", path+"/test", nil)
	if m := got(phones[0], 5*time.Second); m["type"] != "test" || m["id"] != nil || m["title"] == "" {
		t.Errorf("test message = %v", m)
	}
	phones[0].Answer <- 403
	admin.refused(502, "push_failed", "POST", path+"/test", nil)

	// A request reaches those who can approve, also when the push service fails at first.
	id := newSession(admin, "pemberitahuan", nil)
	x := admin.terminal(id, "")
	phones[1].Answer <- 503
	x.types("jentera-sudo id -un\r")
	request := pending(admin, "id -un")
	for _, phone := range phones[:2] {
		m := got(phone, 10*time.Second)
		if m["type"] != "approval" || m["id"] != request["id"] || m["path"] != "/izin?id="+request["id"].(string) || m["expires_at"] == nil ||
			!strings.Contains(m["body"].(string), "pemberitahuan") || strings.Contains(fmt.Sprint(m), "id -un") {
			t.Errorf("message = %v", m)
		}
	}
	admin.ok("POST", "/v1/approvals/"+request["id"].(string)+"/approve", object{"always": true})
	x.shows("root")
	// What the rule answers bothers nobody, and neither does a kind that was turned off.
	x.screen.Reset()
	x.types("jentera-sudo id -un\r")
	x.shows("root")
	admin.ok("PATCH", path, object{"kinds": []string{}})
	x.types("jentera-sudo id -gn\r")
	request = pending(admin, "id -gn")
	if m := got(phones[1], 10*time.Second); m["id"] != request["id"] {
		t.Errorf("message = %v", m)
	}
	for i, phone := range phones {
		if m := got(phone, 500*time.Millisecond); m != nil {
			t.Errorf("phone %d also got %v", i, m)
		}
	}
	admin.ok("POST", "/v1/approvals/"+request["id"].(string)+"/deny", nil)

	// The keys survive a restart, and a device that is gone is forgotten.
	if err := world.StopAPI(false); err != nil {
		t.Fatal(err)
	}
	if err := world.StartAPI(); err != nil {
		t.Fatal(err)
	}
	if admin.ok("GET", "/v1/push", nil).object(t)["public_key"] != key {
		t.Error("a restart changed the key")
	}
	admin.ok("POST", path+"/test", nil)
	phones[0].Answer <- 410
	admin.refused(502, "push_failed", "POST", path+"/test", nil)
	admin.refused(404, "not_found", "POST", path+"/test", nil)

	// It ends with the login. The endpoint moves to the next login on that device.
	delete(loggedIn, "penyetuju")
	next := open(t, "penyetuju")
	subscribe(next, phones[1])
	if list := next.ok("GET", "/v1/push", nil).object(t)["subscriptions"].([]any); len(list) != 1 || list[0].(object)["current"] != true {
		t.Errorf("subscriptions after another login = %v", list)
	}
	next.ok("POST", "/v1/auth/logout", nil)
	delete(loggedIn, "penyetuju")
	if list := open(t, "penyetuju").ok("GET", "/v1/push", nil).object(t)["subscriptions"].([]any); len(list) != 0 {
		t.Errorf("subscriptions after the logout = %v", list)
	}
	viewer.ok("DELETE", "/v1/push/subscriptions/"+seen["id"].(string), nil)
	for _, rule := range admin.ok("GET", "/v1/approval-rules", nil).list(t) {
		admin.ok("DELETE", "/v1/approval-rules/"+rule["id"].(string), nil)
	}
	// The server is connected again; the tests after this one need it.
	x = admin.terminal(id, "")
	x.until("the session", func() bool { return x.session["status"] == "running" })
	admin.ok("POST", "/v1/sessions/"+id+"/terminate", nil)
}

// A Linux computer with an agent has the connection of a PC and the files of a server.
func TestLinuxPC(t *testing.T) {
	admin := open(t, "admin")
	pc := mock.NewPC(base)
	admin.refused(400, "validation_error", "POST", "/v1/servers", object{"name": "Laptop", "platform": "linux"})
	created := admin.ok("POST", "/v1/servers", object{"name": "Laptop", "platform": "linux", "public_key": pc.PublicKey()}).object(t)
	access := created["agent"].(object)
	pc.ServerID, pc.LoginKey = access["server_id"].(string), access["login_key"].(string)
	path := "/v1/servers/" + pc.ServerID
	if s := created["server"].(object); s["platform"] != "linux" || s["agent"] != true || s["status"] != "pending" || s["port"] != 0.0 || created["enrollment"] != nil {
		t.Errorf("created = %v", created)
	}
	admin.refused(409, "unsupported", "POST", path+"/enrollments", nil)
	admin.refused(409, "unsupported", "PATCH", path, object{"host": "10.0.0.1"})
	ended := make(chan int, 1)
	go func() { code, _ := pc.Serve(); ended <- code }()
	eventually(t, "the computer connected", 10*time.Second, func() bool { return admin.ok("GET", path, nil).object(t)["status"] == "connected" })
	if s := admin.ok("GET", path, nil).object(t); s["host"] != "PC-UJI" || s["sudo"] != "off" || s["latest_agent_version"] != nil {
		t.Errorf("server = %v", s)
	}

	folder := t.TempDir()
	testFiles(t, admin, pc.ServerID, folder)
	admin.ok("POST", path+"/files/mkdir", object{"path": folder + "/satu"})
	if res, body := admin.send("PUT", path+"/files/content?path="+url.QueryEscape(folder+"/satu/isi.sh"), []byte("echo"), nil); res.StatusCode != 200 {
		t.Errorf("%s %s", res.Status, body)
	}
	admin.ok("POST", path+"/files/chmod", object{"path": folder + "/satu/isi.sh", "mode": "0750"})
	admin.ok("POST", path+"/files/copy", object{"from": folder + "/satu", "to": folder + "/dua"})
	if info, err := os.Stat(folder + "/dua/isi.sh"); err != nil || info.Mode().Perm() != 0o750 {
		t.Errorf("the copy: %v %v", info, err)
	}

	id := admin.ok("POST", "/v1/sessions", object{"server_id": pc.ServerID, "name": "di laptop", "working_directory": folder}).object(t)["id"].(string)
	x := admin.terminal(id, "")
	x.types("pwd; echo hasil-$((40+2))\r")
	x.shows("hasil-42")
	admin.ok("POST", "/v1/sessions/"+id+"/control", object{"action": "release"})
	admin.ok("POST", "/v1/sessions/"+id+"/control", object{"action": "take"})
	if pc.Holder(id) != "Admin" {
		t.Errorf("the computer shows %q in control", pc.Holder(id))
	}
	admin.ok("POST", "/v1/sessions/"+id+"/terminate", nil)
	pc.Key = mock.NewPC(base).Key
	admin.ok("PUT", path+"/agent-key", object{"public_key": pc.PublicKey()})
	if code := <-ended; code != 4401 {
		t.Errorf("closed with %d, want 4401", code)
	}
	admin.ok("DELETE", path, nil)
}

func TestLostPermissions(t *testing.T) {
	defer func() { // a later test logs in again
		world.Provider.SetPermissions("operator", "server:read", "session:read", "session:control")
		delete(loggedIn, "operator")
	}()
	operator := open(t, "operator")
	id := newSession(operator, "dicabut", nil)
	x := operator.terminal(id, "")
	// Reading all the while, as a browser does: that is what answers the pings.
	world.Provider.SetPermissions("operator", "server:read", "session:read")
	for end := time.Now().Add(100 * time.Second); x.session["control"].(object)["holder"] != nil; {
		if !x.read(time.Until(end)) {
			t.Fatal("control was not released")
		}
	}
	operator.refused(403, "forbidden", "POST", "/v1/sessions/"+id+"/interrupt", nil)

	world.Provider.SetPermissions("operator")
	_ = x.conn.SetReadDeadline(time.Now().Add(110 * time.Second))
	for {
		if _, _, err := x.conn.ReadMessage(); err != nil {
			if !websocket.IsCloseError(err, 4401) {
				t.Errorf("the open terminal closed with %v, want 4401", err)
			}
			break
		}
	}
	operator.refused(401, "unauthenticated", "GET", "/v1/auth/me", nil)
	open(t, "admin").ok("POST", "/v1/sessions/"+id+"/terminate", nil)
}

func TestDisableAndDeleteServer(t *testing.T) {
	admin := open(t, "admin")
	for _, s := range admin.ok("GET", "/v1/sessions?active=true&size=100", nil).list(t) {
		admin.ok("POST", "/v1/sessions/"+s["id"].(string)+"/terminate", nil)
	}
	id := newSession(admin, "nonaktif", nil)
	x := admin.terminal(id, "")
	// Until tmux runs, a lost connection takes the terminal with it.
	x.types("echo siap-$((1+1))\r")
	x.shows("siap-2")
	if s := admin.ok("PATCH", "/v1/servers/"+serverID, object{"enabled": false, "description": "istirahat"}).object(t); s["status"] != "disabled" || s["description"] != "istirahat" {
		t.Errorf("server = %v, want disabled", s)
	}
	x.until("the loss", func() bool { return x.session["status"] == "disconnected" })
	admin.refused(409, "server_not_connected", "POST", "/v1/sessions", object{"server_id": serverID, "name": "x"})
	admin.refused(409, "server_not_connected", "POST", "/v1/sessions/"+id+"/terminate", nil)
	admin.ok("PATCH", "/v1/servers/"+serverID, object{"enabled": true})
	x.until("the return", func() bool { return x.session["status"] == "running" })

	// Another machine at the same address.
	if _, err := world.Machine("rm /etc/ssh/ssh_host_*; ssh-keygen -A >/dev/null; kill -HUP $(cat /run/sshd.pid); sleep 0.5; pkill -u jentera sshd"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "host_key_changed", 20*time.Second, func() bool {
		return admin.ok("GET", "/v1/servers/"+serverID, nil).object(t)["status"] == "host_key_changed"
	})
	key := admin.ok("POST", "/v1/servers/"+serverID+"/host-key/scan", nil).object(t)
	if key["trusted"] != false {
		t.Errorf("scan of the new key = %v", key)
	}
	admin.ok("POST", "/v1/servers/"+serverID+"/connect", object{"fingerprint": key["fingerprint"]})
	eventually(t, "session running again", 20*time.Second, func() bool {
		return admin.ok("GET", "/v1/sessions/"+id, nil).object(t)["status"] == "running"
	})
	admin.ok("POST", "/v1/sessions/"+id+"/terminate", nil)

	admin.ok("DELETE", "/v1/servers/"+serverID, nil)
	_ = x.conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	for {
		if _, _, err := x.conn.ReadMessage(); err != nil {
			if !websocket.IsCloseError(err, 4404) {
				t.Errorf("the terminal of a deleted server closed with %v, want 4404", err)
			}
			break
		}
	}
	admin.refused(404, "not_found", "GET", "/v1/sessions/"+id, nil)

	seen := map[any]bool{}
	for _, e := range admin.ok("GET", "/v1/audit?size=1000", nil).list(t) {
		seen[e["action"]] = true
	}
	for _, action := range strings.Fields(`auth.login auth.logout auth.access_revoked server.create server.update server.delete server.enrollment_create
		server.enrollment_use server.connect server.host_key_changed session.create session.control_take session.interrupt session.terminate session.end
		sudo.request sudo.approve sudo.deny sudo.cancel sudo.rule_create sudo.rule_revoke settings.update`) {
		if !seen[action] {
			t.Errorf("the audit log has no %s", action)
		}
	}
}
