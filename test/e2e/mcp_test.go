//go:build e2e

package e2e

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/test/mock"
)

var aiServer string

// aiMachine is the pretend server for the tests of AI, added when the first needs it. The
// tests before these deleted theirs.
func aiMachine(t *testing.T) string {
	t.Helper()
	if aiServer != "" {
		return aiServer
	}
	admin := open(t, "admin")
	made := admin.ok("POST", "/v1/servers", object{"name": "ai-1", "host": "127.0.0.1", "port": 12222, "description": "mesin uji AI"}).object(t)
	command := made["enrollment"].(object)["command"].(string)
	// Another server was installed on this machine before, so there are two questions.
	if out, err := world.Machine("set -o pipefail; script -qec " + "'" + command + "'" + " /dev/null < <(sleep 1; echo y; sleep 1; echo y; sleep 1)"); err != nil {
		t.Fatal(out, err)
	}
	id := made["server"].(object)["id"].(string)
	key := admin.ok("POST", "/v1/servers/"+id+"/host-key/scan", nil).object(t)
	admin.ok("POST", "/v1/servers/"+id+"/connect", object{"fingerprint": key["fingerprint"]})
	aiServer = id
	return id
}

// app is an AI app that a user connected.
type app struct {
	t          *testing.T
	client     string
	connection string
	tokens     struct {
		Access  string `json:"access_token"`
		Refresh string `json:"refresh_token"`
	}
	mcp *mcp.ClientSession
}

const appCallback = "http://localhost/callback"

func post(t *testing.T, to, kind, body string) (int, []byte) {
	t.Helper()
	req, _ := http.NewRequest("POST", to, strings.NewReader(body))
	req.Header.Set("Content-Type", kind)
	res, err := (&http.Client{Transport: newAddress()}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	raw, _ := io.ReadAll(res.Body)
	return res.StatusCode, raw
}

// connect does what an AI app does when a user adds the MCP address, and what the user
// does in their browser.
func connect(t *testing.T, user, label string, access object) *app {
	t.Helper()
	a := &app{t: t}
	status, raw := post(t, base+"/oauth/register", "application/json", `{"client_name":"`+label+`","redirect_uris":["`+appCallback+`"],"token_endpoint_auth_method":"none"}`)
	var registered struct {
		ID string `json:"client_id"`
	}
	if json.Unmarshal(raw, &registered); status != 201 {
		t.Fatalf("register: %d %s", status, raw)
	}
	a.client = registered.ID
	verifier := core.RandomToken()
	sum := sha256.Sum256([]byte(verifier))
	callback := strings.Replace(appCallback, "localhost", "localhost:41234", 1)
	b := open(t, user)
	res, err := b.http.Get(base + "/oauth/authorize?" + url.Values{"response_type": {"code"}, "client_id": {a.client}, "redirect_uri": {callback}, "state": {"s"},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"}, "resource": {base + "/mcp"}}.Encode())
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	to := must(url.Parse(res.Header.Get("Location")))
	id := to.Query().Get("request")
	if id == "" {
		t.Fatalf("authorize: %s to %s", res.Status, to)
	}
	b.ok("GET", "/v1/connection-requests/"+id, nil)
	answer := b.ok("POST", "/v1/connection-requests/"+id+"/approve", object{"access": access, "label": label}).object(t)
	to = must(url.Parse(answer["redirect_url"].(string)))
	status, raw = post(t, base+"/oauth/token", "application/x-www-form-urlencoded", url.Values{"grant_type": {"authorization_code"}, "client_id": {a.client}, "code": {to.Query().Get("code")},
		"redirect_uri": {callback}, "code_verifier": {verifier}, "resource": {base + "/mcp"}}.Encode())
	if json.Unmarshal(raw, &a.tokens); status != 200 {
		t.Fatalf("token: %d %s", status, raw)
	}
	for _, c := range b.ok("GET", "/v1/connections", nil).list(t) {
		if c["label"] == label {
			a.connection = c["id"].(string)
		}
	}
	a.dial()
	return a
}

// bearer adds the token of the app, like its HTTP client does.
type bearer struct{ a *app }

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.a.tokens.Access)
	r.Header.Set("Origin", "https://claude.ai") // an app in the browser of somebody
	return http.DefaultTransport.RoundTrip(r)
}

func (a *app) dial() {
	a.t.Helper()
	session, err := mcp.NewClient(&mcp.Implementation{Name: "uji", Version: "1"}, nil).
		Connect(context.Background(), &mcp.StreamableClientTransport{Endpoint: base + "/mcp", HTTPClient: &http.Client{Transport: bearer{a}}}, nil)
	if err != nil {
		a.t.Fatal(err)
	}
	a.mcp = session
	a.t.Cleanup(func() { _ = session.Close() })
}

// try calls a tool and returns its result, or the text of its error.
func (a *app) try(tool string, args object) (object, string) {
	a.t.Helper()
	res, err := a.mcp.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		return nil, err.Error()
	}
	text := ""
	for _, c := range res.Content {
		if t, ok := c.(*mcp.TextContent); ok {
			text += t.Text
		}
	}
	if res.IsError {
		return nil, text
	}
	var o object
	if err := json.Unmarshal([]byte(text), &o); err != nil {
		a.t.Fatalf("%s returned %s", tool, text)
	}
	return o, ""
}

func (a *app) use(tool string, args object) object {
	a.t.Helper()
	o, failure := a.try(tool, args)
	if failure != "" {
		a.t.Fatalf("%s %v: %s", tool, args, failure)
	}
	return o
}

// fails checks that a tool refuses with a code.
func (a *app) fails(code, tool string, args object) {
	a.t.Helper()
	if o, failure := a.try(tool, args); !strings.Contains(failure, "("+code+")") {
		a.t.Errorf("%s %v: %v %q, want %s", tool, args, o, failure, code)
	}
}

// waits reads a session until its output has text.
func (a *app) waits(session, cursor, text string) string {
	a.t.Helper()
	all := ""
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); {
		o := a.use("wait_for_session", object{"session_id": session, "cursor": cursor, "seconds": 5})
		all += o["text"].(string)
		if cursor = o["cursor"].(string); strings.Contains(all, text) {
			return all
		}
	}
	a.t.Fatalf("the session never showed %q:\n%s", text, all)
	return ""
}

var fullAccess = object{"all_servers": true, "all_accounts": true, "capabilities": []string{"terminal", "files", "agent"}}

func TestMCPAccess(t *testing.T) {
	res, err := http.Post(base+"/mcp", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != 401 || !strings.Contains(res.Header.Get("WWW-Authenticate"), base+"/.well-known/oauth-protected-resource/mcp") {
		t.Errorf("without a token: %d %s", res.StatusCode, res.Header)
	}

	admin, server := open(t, "admin"), aiMachine(t)
	closed := admin.ok("POST", "/v1/servers", object{"name": "mcp-tertutup", "host": "127.0.0.1", "port": 12222}).object(t)["server"].(object)["id"].(string)
	limited := connect(t, "admin", "Terbatas", object{"server_ids": []string{server}, "folders": []string{"/tmp/proyek"}, "capabilities": []string{"files"}})
	servers := limited.use("list_servers", nil)["servers"].([]any)
	if len(servers) != 1 || servers[0].(object)["id"] != server || servers[0].(object)["description"] != "mesin uji AI" {
		t.Errorf("servers = %v", servers)
	}
	registered := limited.use("register_controller", object{"label": "Uji akses", "project_name": "Proyek"})
	chat := registered["controller_id"].(string)
	if registered["your_role"] != nil { // it may start no agents, so there is nobody to lead
		t.Errorf("the role of the chat = %v", registered["your_role"])
	}
	// Nothing is changed before the AI told what for.
	limited.fails("purpose_required", "mkdir", object{"controller_id": chat, "server_id": server, "path": "/tmp/proyek/x"})
	limited.fails("purpose_required", "set_purpose", object{"controller_id": chat, "step": "catatan"})
	limited.use("set_purpose", object{"controller_id": chat, "purpose": "Mencatat hasil uji", "step": "catatan"})
	limited.fails("server_not_allowed", "get_server", object{"server_id": closed})
	limited.fails("server_not_allowed", "get_server", object{"server_id": core.NewID().String()})
	limited.fails("capability_not_allowed", "exec_command", object{"controller_id": chat, "server_id": server, "command": "id"})
	limited.fails("unknown_controller", "mkdir", object{"controller_id": core.NewID().String(), "server_id": server, "path": "/tmp/proyek/x"})

	if out, err := world.Machine("rm -rf /tmp/proyek; mkdir /tmp/proyek; ln -s /etc /tmp/proyek/keluar; chown -R jentera: /tmp/proyek"); err != nil {
		t.Fatal(out)
	}
	file := object{"controller_id": chat, "server_id": server, "path": "/tmp/proyek/catatan.md", "content": "halo é", "purpose": "mencatat"}
	limited.use("write_file", file)
	limited.fails("file_exists", "write_file", file)
	got := limited.use("read_file", object{"controller_id": chat, "server_id": server, "path": "/tmp/proyek/../proyek/catatan.md"})
	if got["content"] != "halo é" {
		t.Errorf("read %v", got)
	}
	file["version"], file["content"] = got["version"], "baru"
	limited.use("write_file", file)
	limited.fails("file_changed", "write_file", file)
	limited.fails("folder_not_allowed", "read_file", object{"controller_id": chat, "server_id": server, "path": "/etc/hostname"})
	if _, failure := limited.try("read_file", object{"controller_id": chat, "server_id": server, "path": "/tmp/proyek/keluar/hostname"}); failure == "" {
		t.Error("a link leads out of the folder")
	}
	limited.use("set_purpose", object{"controller_id": chat, "step": "beres-beres"})
	limited.use("delete_file", object{"controller_id": chat, "server_id": server, "path": "/tmp/proyek/catatan.md"})
	shown := admin.ok("GET", "/v1/activities?chat_id="+chat, nil).list(t)
	if len(shown) != 1 || shown[0]["purpose"] != "Mencatat hasil uji" || shown[0]["agent"] != nil || shown[0]["open"] != true || shown[0]["step"].(object)["name"] != "beres-beres" {
		t.Fatalf("activities = %v", shown)
	}
	parts := admin.ok("GET", "/v1/activities/"+shown[0]["id"].(string), nil).object(t)["steps"].([]any)
	if len(parts) != 2 || parts[0].(object)["name"] != "catatan" || parts[1].(object)["total"] != 1.0 || parts[1].(object)["notable"] != 1.0 {
		t.Errorf("steps = %v", parts)
	}
	if found := admin.ok("GET", "/v1/audit?notable=true&step_id="+parts[1].(object)["id"].(string), nil).list(t); len(found) != 1 || found[0]["action"] != "file.delete" {
		t.Errorf("the step did %v", found)
	}

	// Another only gets the project folder of each server, which need not be there yet.
	if out, err := world.Machine("rm -rf /home/jentera/projects"); err != nil {
		t.Fatal(out)
	}
	projects := connect(t, "admin", "Folder project", object{"server_ids": []string{server}, "folders": []string{"project_folder"}, "capabilities": []string{"files", "terminal"}})
	mine := projects.use("register_controller", object{"label": "Catatan", "project_name": "Toko Online", "purpose": "Menguji"})
	if mine["work_folder"] != "toko-online" {
		t.Errorf("registered = %v", mine)
	}
	root := projects.use("list_servers", nil)["servers"].([]any)[0].(object)["project_folder"].(string)
	in := func(more object) object {
		all := object{"controller_id": mine["controller_id"], "server_id": server}
		for k, v := range more {
			all[k] = v
		}
		return all
	}
	projects.use("mkdir", in(object{"path": root + "/toko-online"}))
	projects.use("write_file", in(object{"path": root + "/toko-online/a.md", "content": "a"}))
	projects.use("rename_file", in(object{"from": root + "/toko-online/a.md", "to": root + "/toko-online/b.md"}))
	projects.fails("folder_not_allowed", "rename_file", in(object{"from": root + "/toko-online/b.md", "to": "/tmp/b.md"}))
	projects.fails("folder_not_allowed", "list_directory", object{"server_id": server, "path": "/home/jentera"})
	projects.fails("folder_not_allowed", "exec_command", in(object{"command": "ls", "working_directory": "/tmp"}))
	if o := projects.use("exec_command", in(object{"command": "ls"})); o["stdout"] != "b.md\n" || o["working_directory"] != root+"/toko-online" {
		t.Errorf("in the work folder: %v", o)
	}
	if o := projects.use("open_session", in(object{"name": "kerja"})); o["working_directory"] != root+"/toko-online" {
		t.Errorf("session = %v", o)
	} else {
		admin.ok("POST", "/v1/sessions/"+o["session_id"].(string)+"/terminate", nil)
	}
	limited.fails("capability_not_allowed", "open_session", object{"controller_id": chat, "server_id": server, "name": "x"})
	elsewhere := connect(t, "admin", "Folder lain", object{"server_ids": []string{server}, "folders": []string{"/tmp/proyek"}, "capabilities": []string{"terminal"}})
	elsewhere.fails("working_directory_required", "exec_command", object{"controller_id": elsewhere.use("register_controller", object{"label": "x", "purpose": "Menguji"})["controller_id"], "server_id": server, "command": "ls"})

	// The user opens another server on request.
	key := admin.ok("GET", "/v1/push", nil).object(t)["public_key"].(string)
	phones := map[string]*mock.Phone{"admin": must(mock.NewPhone(key)), "penyetuju": must(mock.NewPhone(key))}
	for name, phone := range phones {
		defer phone.Close()
		endpoint, keys := phone.Subscription()
		open(t, name).ok("POST", "/v1/push/subscriptions", object{"endpoint": endpoint, "keys": keys, "name": "HP", "kinds": []string{"approval"}})
	}
	ask := object{"controller_id": chat, "kind": "server", "server_name": "MCP-tertutup", "reason": "perlu baca log"}
	asked := limited.use("request_access", ask)
	if again := limited.use("request_access", ask); again["id"] != asked["id"] {
		t.Errorf("asking twice made %v", again)
	}
	select {
	case m := <-phones["admin"].Received:
		if m["type"] != "approval" || m["id"] != asked["id"] || m["path"] != "/izin" || !strings.Contains(m["body"].(string), "Server mcp-tertutup") || strings.Contains(fmt.Sprint(m), "perlu baca log") {
			t.Errorf("message = %v", m)
		}
	case <-time.After(10 * time.Second):
		t.Error("the owner was not told about the request")
	}
	// Once, and nobody else.
	select {
	case m := <-phones["admin"].Received:
		t.Errorf("the owner also got %v", m)
	case m := <-phones["penyetuju"].Received:
		t.Errorf("somebody else got %v", m)
	case <-time.After(time.Second):
	}
	admin.ok("POST", "/v1/access-requests/"+asked["id"].(string)+"/approve", nil)
	if state := limited.use("get_access_request", object{"request_id": asked["id"]}); state["status"] != "approved" {
		t.Errorf("request = %v", state)
	}
	limited.use("get_server", object{"server_id": closed})

	// Every step is in the log, and only of its own connection.
	steps := admin.ok("GET", "/v1/ai-actions?size=100&chat_id="+chat, nil).list(t)
	kinds := ""
	for _, step := range steps {
		kinds += fmt.Sprint(" ", step["kind"], "/", step["status"])
	}
	if len(steps) != 7 || steps[len(steps)-1]["purpose"] != "mencatat" || steps[len(steps)-1]["kind"] != "file_write" {
		t.Errorf("steps =%s", kinds)
	}
	if events := limited.use("get_audit_events", nil)["events"].([]any); len(events) == 0 {
		t.Error("the audit log of the connection is empty")
	}

	// A user without mcp:manage cannot connect; a revoked connection ends at once.
	open(t, "operator").refused(403, "forbidden", "GET", "/v1/connections", nil)
	admin.ok("DELETE", "/v1/connections/"+limited.connection, nil)
	if _, failure := limited.try("list_servers", nil); failure == "" {
		t.Error("a revoked connection still works")
	}
}

func TestMCPSessions(t *testing.T) {
	admin, server := open(t, "admin"), aiMachine(t)
	a := connect(t, "admin", "Pemimpin", fullAccess)
	chat := a.use("register_controller", object{"label": "Chat satu", "project_name": "Toko", "purpose": "Menguji"})["controller_id"].(string)
	other := a.use("register_controller", object{"label": "Chat dua", "purpose": "Menguji"})["controller_id"].(string)

	in := object{"controller_id": chat, "server_id": server, "name": "uji mcp", "purpose": "melihat isi", "idempotency_key": "satu"}
	id := a.use("open_session", in)["session_id"].(string)
	if again := a.use("open_session", in)["session_id"]; again != id {
		t.Errorf("a repeated call opened %v", again)
	}
	session := admin.ok("GET", "/v1/sessions/"+id, nil).object(t)
	if session["origin"] != "ai" || session["project"].(object)["name"] != "Toko" || session["chat"].(object)["name"] != "Chat satu" || session["control"].(object)["kind"] != "ai" {
		t.Errorf("session = %v", session)
	}
	cursor := a.use("send_input", object{"controller_id": chat, "session_id": id, "text": "echo ha$((1+1))lo; printf 'a\\rb\\n'", "purpose": "coba"})["cursor"].(string)
	if text := a.waits(id, cursor, "ha2lo"); strings.Contains(text, "\x1b") {
		t.Errorf("escape sequences in %q", text)
	}
	if screen := a.use("read_output", object{"session_id": id, "screen": true})["text"].(string); !strings.Contains(screen, "ha2lo") {
		t.Errorf("screen = %q", screen)
	}
	// A long output stays out of the chat of the model, unless it asks for all.
	cursor = a.use("send_input", object{"controller_id": chat, "session_id": id, "text": "clear; seq -f 'baris nomor %05g' 1 2000; echo ak''hir"})["cursor"].(string)
	eventually(t, "the long output", 20*time.Second, func() bool {
		o := a.use("read_output", object{"session_id": id, "cursor": cursor})
		text := o["text"].(string)
		return strings.Contains(text, "akhir") && len(text) <= 4000 && o["truncated"] == true
	})
	if all := a.use("read_output", object{"session_id": id, "cursor": cursor, "full": true}); len(all["text"].(string)) <= 4000 || all["truncated"] != nil {
		t.Errorf("all of the output = %v", all)
	}

	// Only the chat in control types, and a user can take it at any time.
	a.fails("not_in_control", "send_input", object{"controller_id": other, "session_id": id, "text": "x"})
	admin.ok("POST", "/v1/sessions/"+id+"/control", object{"action": "take"})
	a.fails("not_in_control", "send_keys", object{"controller_id": chat, "session_id": id, "keys": []string{"Ctrl+C"}})
	a.fails("not_in_control", "close_session", object{"controller_id": chat, "session_id": id})
	released := admin.ok("POST", "/v1/sessions/"+id+"/control", object{"action": "release"}).object(t)
	if released["control"].(object)["holder"].(object)["id"] != chat {
		t.Errorf("control went to %v, not back to the chat", released["control"])
	}
	a.use("send_keys", object{"controller_id": chat, "session_id": id, "keys": []string{"Ctrl+C"}})

	// Another chat of the connection takes over openly; from a user it has to ask.
	if o := a.use("request_handover", object{"controller_id": other, "session_id": id, "reason": "lanjut"}); o["status"] != "approved" {
		t.Errorf("handover = %v", o)
	}
	a.fails("not_in_control", "send_input", object{"controller_id": chat, "session_id": id, "text": "x"})
	admin.ok("POST", "/v1/sessions/"+id+"/control", object{"action": "take"})
	asked := a.use("request_handover", object{"controller_id": chat, "session_id": id, "reason": "lanjut"})
	if asked["status"] != "pending" {
		t.Fatalf("handover from a user = %v", asked)
	}
	admin.ok("POST", "/v1/access-requests/"+asked["id"].(string)+"/approve", nil)
	if o := a.use("get_session_owner", object{"controller_id": chat, "session_id": id}); o["you"] != true {
		t.Errorf("owner = %v", o)
	}

	// Sessions of people and of other connections are closed.
	manual := admin.ok("POST", "/v1/sessions", object{"server_id": server, "name": "pribadi"}).object(t)["id"].(string)
	a.fails("not_allowed", "read_output", object{"session_id": manual})
	b := connect(t, "admin", "Lain", fullAccess)
	b.fails("not_allowed", "read_output", object{"session_id": id})
	if list := b.use("list_sessions", nil)["sessions"].([]any); len(list) != 0 {
		t.Errorf("another connection sees %v", list)
	}
	chatB := b.use("register_controller", object{"label": "Chat", "purpose": "Menguji"})["controller_id"].(string)
	asked = b.use("request_access", object{"controller_id": chatB, "kind": "session", "id": manual, "reason": "membaca hasil"})
	admin.ok("POST", "/v1/access-requests/"+asked["id"].(string)+"/approve", nil)
	b.use("read_output", object{"session_id": manual})
	b.fails("not_in_control", "send_input", object{"controller_id": chatB, "session_id": manual, "text": "x"})

	// A renamed chat shows everywhere.
	admin.ok("PATCH", "/v1/chats/"+chat, object{"label": "Nama baru"})
	eventually(t, "the new name", 5*time.Second, func() bool {
		s := admin.ok("GET", "/v1/sessions/"+id, nil).object(t)
		return s["chat"].(object)["name"] == "Nama baru" && s["control"].(object)["holder"].(object)["name"] == "Nama baru"
	})
	for query, want := range map[string]int{"chat_id=" + chat: 1, "chat_id=" + other: 0, "connection_id=" + a.connection: 1, "origin=ai&server_id=" + server: 1, "origin=manual&server_id=" + server: 1} {
		if got := len(admin.ok("GET", "/v1/sessions?active=true&size=100&"+query, nil).list(t)); got != want {
			t.Errorf("%d sessions with %s, want %d", got, query, want)
		}
	}

	// The emergency stop interrupts, and closes the way for more.
	a.use("send_input", object{"controller_id": chat, "session_id": id, "text": "sleep 1000"})
	admin.ok("POST", "/v1/emergency/stop", object{"note": "uji"})
	state := admin.ok("GET", "/v1/emergency", nil).object(t)
	if items := state["sessions"].([]any); len(items) != 1 || items[0].(object)["state"] != "interrupted" {
		t.Errorf("stopped sessions = %v", items)
	}
	eventually(t, "the end of sleep", 5*time.Second, func() bool {
		out, _ := world.Machine("pgrep -x sleep -a | grep -c 1000")
		return strings.TrimSpace(out) == "0" || strings.HasPrefix(out, "0")
	})
	a.fails("ai_stopped", "open_session", object{"controller_id": chat, "server_id": server, "name": "x"})
	a.use("list_sessions", nil)
	admin.ok("POST", "/v1/emergency/resume", object{})
	a.use("close_session", object{"controller_id": chat, "session_id": id})
}

func TestMCPCommands(t *testing.T) {
	admin, server := open(t, "admin"), aiMachine(t)
	a := connect(t, "admin", "Command", fullAccess)
	chat := a.use("register_controller", object{"label": "Chat", "purpose": "Menguji"})["controller_id"].(string)
	run := func(command string, more object) object {
		in := object{"controller_id": chat, "server_id": server, "command": command, "purpose": "uji"}
		for k, v := range more {
			in[k] = v
		}
		return a.use("exec_command", in)
	}
	if o := run("cat; pwd; echo salah >&2; exit 3", object{"stdin": "masuk\n", "working_directory": "/tmp"}); o["status"] != "failed" || o["exit_code"] != 3.0 || o["stdout"] != "masuk\n/tmp\n" || o["stderr"] != "salah\n" {
		t.Errorf("result = %v", o)
	}
	// Without a folder it runs in that of the chat, which moves with its project.
	folder := "/home/jentera/projects/_tanpa-project/" + time.Now().Format(time.DateOnly) + "-chat"
	if o := run("pwd; echo isi >catatan.md", nil); o["stdout"] != folder+"\n" || o["working_directory"] != folder {
		t.Errorf("result = %v", o)
	}
	if o := a.use("register_controller", object{"controller_id": chat, "project_name": "Jadi Serius"}); o["work_folder"] != "jadi-serius" || o["project"] != "Jadi Serius" {
		t.Errorf("with a project: %v", o)
	}
	if o := run("mv '"+folder+"'/* .; cat catatan.md; pwd", nil); o["stdout"] != "isi\n/home/jentera/projects/jadi-serius\n" {
		t.Errorf("result = %v", o)
	}
	if o := run("seq 1 5000", nil); len(o["stdout"].(string)) > 4000 || !strings.HasSuffix(o["stdout"].(string), "\n5000\n") || o["truncated"] != true {
		t.Errorf("a long output = %v", o)
	} else if all := a.use("get_command", object{"command_id": o["command_id"], "full": true})["stdout"].(string); len(all) < 15_000 {
		t.Errorf("all of it = %q", all)
	}
	if o := run("sleep 30", object{"timeout_seconds": 1}); o["status"] != "timed_out" {
		t.Errorf("result = %v", o)
	}
	long := run("echo mulai; sleep 25; echo selesai", object{"idempotency_key": "lama"})
	if long["status"] != "running" || long["stdout"] != "mulai\n" {
		t.Errorf("a long command = %v", long)
	}
	if o := a.use("cancel_command", object{"command_id": long["command_id"]}); o["status"] != "interrupted" {
		t.Errorf("a cancelled command = %v", o)
	}
	connect(t, "admin", "Lain lagi", fullAccess).fails("command_gone", "get_command", object{"command_id": long["command_id"]})

	// GitHub is not connected, which the answer explains.
	if o := run("GIT_TERMINAL_PROMPT=0 git github-token acme/web", nil); !strings.Contains(o["stderr"].(string), "Jentera: GitHub belum dihubungkan") || o["github_advice"] == nil {
		t.Errorf("git without GitHub = %v", o)
	}

	// Plain sudo is refused, asks nobody, and the answer says what to do instead.
	if o := run("echo biasa", nil); o["sudo_advice"] != nil {
		t.Errorf("advice without sudo: %v", o)
	}
	refused := func(sudo string, has ...string) {
		t.Helper()
		if o := a.use("test_connection", object{"server_id": server}); o["status"] != "connected" {
			t.Errorf("connection = %v", o)
		}
		on, o := a.use("get_server", object{"server_id": server}), run("sudo id -u", nil)
		if on["sudo"] != sudo || o["status"] != "failed" || o["stdout"] != "" || o["sudo_advice"] != on["sudo_advice"] {
			t.Errorf("with sudo %s: %v on %v", sudo, o, on)
		}
		for _, text := range has {
			if !strings.Contains(on["sudo_advice"].(string), text) {
				t.Errorf("with sudo %s the advice has no %q: %v", sudo, text, on["sudo_advice"])
			}
		}
	}
	refused("active", "jentera-sudo COMMAND")
	id := a.use("open_session", object{"controller_id": chat, "server_id": server, "name": "sudo"})["session_id"].(string)
	cursor := a.use("send_input", object{"controller_id": chat, "session_id": id, "text": "sudo id -u"})["cursor"]
	if o := a.use("wait_for_session", object{"session_id": id, "cursor": cursor}); o["sudo_advice"] == nil {
		t.Errorf("a question for the password: %v", o)
	}
	a.use("close_session", object{"controller_id": chat, "session_id": id})
	if _, err := world.Machine("for f in /etc/jentera/*/izin.pub; do mv $f $f.simpan; done"); err != nil {
		t.Fatal(err)
	}
	refused("off", base+"/server/"+server, "Pasang ulang", "Aktifkan sudo lewat persetujuan?")
	if _, err := world.Machine("for f in /etc/jentera/*/izin.pub.simpan; do chown jentera $f; mv $f ${f%.simpan}; done"); err != nil {
		t.Fatal(err)
	}
	refused("held", "izin.pub", base+"/server/"+server)
	if _, err := world.Machine("chown root /etc/jentera/*/izin.pub"); err != nil {
		t.Fatal(err)
	}
	refused("active")
	if list := a.use("list_approvals", nil)["approvals"].([]any); len(list) != 0 {
		t.Errorf("plain sudo asked for approval: %v", list)
	}

	// sudo waits for a person, who sees which chat asks, and the AI cannot answer.
	started := a.use("exec_command", object{"controller_id": chat, "server_id": server, "command": "jentera-sudo id -u", "idempotency_key": "sudo", "timeout_seconds": 60, "purpose": "uji sudo"})
	var pending object
	for _, p := range a.use("list_approvals", nil)["approvals"].([]any) {
		if p.(object)["status"] == "pending" {
			pending = p.(object)
		}
	}
	if pending == nil || pending["chat"].(object)["id"] != chat || pending["session"] != nil {
		t.Fatalf("no request of the chat: %v; command %v", pending, started)
	}
	admin.ok("POST", "/v1/approvals/"+pending["id"].(string)+"/approve", object{})
	if o := a.use("get_command", object{"command_id": started["command_id"], "seconds": 20}); o["stdout"] != "0\n" {
		t.Errorf("after the approval: %v", o)
	}
	if o := a.use("get_approval", object{"approval_id": pending["id"]}); o["status"] != "approved" {
		t.Errorf("approval = %v", o)
	}
}
