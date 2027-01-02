//go:build e2e

package e2e

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/alphanusa/public_jentera_be/local"
	"github.com/alphanusa/public_jentera_be/test/mock"
)

// TestLocal does with the Local workspace of the desktop app what the tests above do with
// a server: same API, other database, no logins.
func TestLocal(t *testing.T) {
	dir := t.TempDir()
	asked, told := make(chan string, 10), make(chan string, 100)
	jentera, err := local.Start(local.Options{Dir: dir, Key: "hanya-untuk-uji", Agent: os.DirFS(filepath.Join(os.TempDir(), "jentera-e2e", "agent")),
		Name: "Laptop Déwi", User: "Dewi",
		AppCommand: "jentera mcp", Asked: func(path string) { asked <- path }, Notify: func(kind, title, body, path string) { told <- kind + " " + title + ": " + body + " " + path }})
	if err != nil {
		t.Fatal(err)
	}
	closed := false
	defer func() {
		if !closed {
			_ = jentera.Close()
		}
	}()
	app := httptest.NewServer(&httputil.ReverseProxy{Transport: jentera, Rewrite: func(r *httputil.ProxyRequest) { r.Out.URL.Scheme, r.Out.URL.Host = "http", "lokal" }})
	defer app.Close()
	me := &browser{t: t, name: "Dewi", local: app.URL, http: &http.Client{Timeout: 40 * time.Second}}

	if who := me.ok("GET", "/v1/auth/me", nil).object(t); who["name"] != "Dewi" || who["local"] != true || len(who["permissions"].([]any)) != 8 {
		t.Errorf("me = %v", who)
	}
	if info := me.ok("GET", "/v1/info", nil).object(t); info["name"] != "Laptop Dwi" {
		t.Errorf("info = %v", info)
	}
	me.refused(409, "confirmation_unsupported", "PATCH", "/v1/settings", object{"sudo_confirmation": "basic"})
	me.refused(409, "unsupported", "POST", "/v1/servers", object{"name": "pc", "platform": "windows", "public_key": "ssh-ed25519 AAAA"})
	events, _, err := me.dial("/v1/events")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = events.Close() }()

	// The command brings the script along, because the server cannot fetch it.
	body := object{"name": "web-1", "host": "127.0.0.1", "port": 12222, "tags": []string{"toko"}}
	made := me.ok("POST", "/v1/servers", body).object(t)
	me.refused(409, "name_taken", "POST", "/v1/servers", body)
	server := "/v1/servers/" + made["server"].(object)["id"].(string)
	enrollment := made["enrollment"].(object)
	command := enrollment["command"].(string)
	file := regexp.MustCompile(`scp -P 12222 '(` + regexp.QuoteMeta(dir) + `[^']+)' "\$\{a\}@127\.0\.0\.1:jentera-pasang\.sh" && ssh -t -p 12222 "\$\{a\}@127\.0\.0\.1" '`).FindStringSubmatch(command)
	if enrollment["run_on"] != "computer" || file == nil {
		t.Fatalf("enrollment = %v", enrollment)
	}
	if out, err := mock.Command("docker", "cp", file[1], "jentera-e2e-server:/root/jentera-pasang.sh"); err != nil {
		t.Fatal(out)
	}
	remote := regexp.MustCompile(`'(if .*)'$`).FindStringSubmatch(command)[1]
	out, err := world.Machine("cd /root; cat >/tmp/perintah <<'E'\n" + remote + "\nE\nset -o pipefail; script -qec 'bash /tmp/perintah' /dev/null < <(sleep 1; echo y; sleep 1)")
	if err != nil {
		t.Fatal(err)
	}
	if left, _ := world.Machine("ls /root/jentera-pasang.sh /tmp/tmp.* 2>/dev/null || true"); left != "" {
		t.Errorf("the installer left %s", left)
	}
	key := me.ok("POST", server+"/host-key/scan", nil).object(t)
	if !strings.Contains(out, key["fingerprint"].(string)) || !strings.Contains(out, "Laptop Dwi") {
		t.Errorf("scan = %v, but the installer showed:\n%s", key, out)
	}
	connected := me.ok("POST", server+"/connect", object{"fingerprint": key["fingerprint"]}).object(t)
	if connected["status"] != "connected" || connected["sudo"] != "active" {
		t.Fatalf("connected server = %v", connected)
	}
	if list := me.ok("GET", "/v1/servers", nil).list(t); len(list) != 1 || list[0]["enrollment"] == nil || list[0]["last_connected_at"] == nil || list[0]["tags"].([]any)[0] != "toko" {
		t.Errorf("servers = %v", list)
	}

	serverID = made["server"].(object)["id"].(string)
	id := newSession(me, "lokal", object{"purpose": "uji"})
	x := me.terminal(id, "")
	run := func(command string) {
		t.Helper()
		x.screen.Reset()
		x.types("jentera-sudo " + command + "; echo kode-$?-\r")
	}
	decide := func(command, decision string, body object) {
		t.Helper()
		run(command)
		if a := me.ok("POST", "/v1/approvals/"+pending(me, command)["id"].(string)+"/"+decision, body).object(t); a["decided_by"].(object)["name"] != "Dewi" {
			t.Errorf("%s = %v", decision, a)
		}
	}
	decide("id -u", "approve", object{})
	x.shows("kode-0-")
	decide("id -G", "deny", nil)
	x.shows("kode-77-")
	decide("id -un", "approve", object{"always": true})
	x.shows("kode-0-")
	run("id -un")
	eventually(t, "the permit of the rule", 10*time.Second, func() bool {
		newest := me.ok("GET", "/v1/approvals?size=1", nil).list(t)[0]
		return newest["command"] == "id -un" && newest["rule_id"] != nil && newest["status"] == "approved" && newest["delivered_at"] != nil
	})
	run("-t sh -c 'read x; echo \"<$x>\"'")
	a := pending(me, `sh -c 'read x; echo "<$x>"'`)
	if a["terminal"] != true || a["can_always_allow"] != false {
		t.Errorf("request with a terminal = %v", a)
	}
	me.ok("POST", "/v1/approvals/"+a["id"].(string)+"/approve", object{})
	x.types("halo\r")
	x.shows("<halo>\r\nkode-0-")
	run("id -g")
	pending(me, "id -g")
	if state := me.ok("POST", "/v1/emergency/stop", object{"note": "uji"}).object(t); state["stopped"] != true {
		t.Errorf("state = %v", state)
	}
	x.shows("kode-77-")
	me.ok("POST", "/v1/emergency/resume", object{})
	rules := me.ok("GET", "/v1/approval-rules", nil).list(t)
	if len(rules) != 1 || rules[0]["command"] != "id -un" {
		t.Fatalf("rules = %v", rules)
	}
	me.ok("DELETE", "/v1/approval-rules/"+rules[0]["id"].(string), nil)
	if list := me.ok("GET", "/v1/approvals?size=2", nil).list(t); len(list) != 2 || list[0]["command"] != "id -g" {
		t.Errorf("approvals = %v", list)
	}
	if list := me.ok("GET", "/v1/sessions?active=true&server_id="+serverID, nil).list(t); len(list) != 1 || list[0]["purpose"] != "uji" {
		t.Errorf("sessions = %v", list)
	}
	if out, err := world.Machine("rm -rf /tmp/uji-lokal; mkdir -m 755 /tmp/uji-lokal; chown jentera: /tmp/uji-lokal"); err != nil {
		t.Fatal(out)
	}
	testFiles(t, me, serverID, "/tmp/uji-lokal")
	testLocalApps(t, me, jentera, asked, told, serverID)
	if log := me.ok("GET", "/v1/audit?action=sudo.approve&size=100", nil).list(t); len(log) == 0 {
		t.Error("the audit log has no approvals")
	}
	_ = events.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, _, err := events.ReadMessage(); err != nil {
		t.Errorf("no events: %v", err)
	}

	eventually(t, "a recording", 15*time.Second, func() bool {
		_, raw := me.send("GET", "/v1/sessions/"+id+"/recording", nil, nil)
		return strings.Contains(string(raw), "kode-77-")
	})
	me.refused(409, "server_has_sessions", "DELETE", server, nil)
	me.ok("POST", "/v1/sessions/"+id+"/terminate", nil)
	me.ok("DELETE", server, nil)
	if list := me.ok("GET", "/v1/servers", nil).list(t); len(list) != 0 {
		t.Errorf("servers after deleting = %v", list)
	}
	closed = true
	if err := jentera.Close(); err != nil {
		t.Error(err)
	}
}

// testLocalApps connects AI apps on the same computer, which have no login or token.
func testLocalApps(t *testing.T, me *browser, jentera *local.Jentera, asked, told <-chan string, server string) {
	start := func(name string) *app {
		t.Helper()
		here, there := net.Pipe()
		go func() { _ = jentera.ServeApp(context.Background(), there) }()
		session, err := mcp.NewClient(&mcp.Implementation{Name: name, Version: "1"}, nil).
			Connect(t.Context(), &mcp.IOTransport{Reader: here, Writer: here}, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = session.Close() })
		return &app{t: t, mcp: session}
	}
	question := func() string {
		t.Helper()
		select {
		case path := <-asked:
			id := strings.TrimPrefix(path, "/koneksi/izinkan?request=")
			if r := me.ok("GET", "/v1/connection-requests/"+id, nil).object(t); r["callback_local"] != true || len(r["existing"].([]any)) != 0 {
				t.Errorf("request = %v", r)
			}
			return "/v1/connection-requests/" + id
		case <-time.After(5 * time.Second):
			t.Fatal("the user was not asked")
			return ""
		}
	}

	// Before the user answers, an app sees the tools and can use none.
	stranger := start("program-lain")
	if tools, err := stranger.mcp.ListTools(t.Context(), nil); err != nil || len(tools.Tools) < 30 {
		t.Errorf("tools before the answer: %v, %v", tools, err)
	}
	stranger.fails("waiting_for_user", "list_servers", nil)
	me.ok("POST", question()+"/deny", nil)
	stranger.fails("denied_by_user", "list_servers", nil)

	a := start("claude-code")
	a.fails("waiting_for_user", "list_servers", nil)
	if to := me.ok("POST", question()+"/approve", object{"access": fullAccess, "label": "Claude Code"}).object(t)["redirect_url"]; to != "/koneksi" {
		t.Errorf("after the answer: %v", to)
	}
	if len(asked) != 0 {
		t.Errorf("the user was asked again: %s", <-asked)
	}
	connections := me.ok("GET", "/v1/connections", nil).list(t)
	if len(connections) != 1 || connections[0]["label"] != "Claude Code" || connections[0]["app"].(object)["name"] != "claude-code" {
		t.Fatalf("connections = %v", connections)
	}
	chat := a.use("register_controller", object{"label": "Lokal", "project_name": "Toko", "purpose": "Menguji"})["controller_id"].(string)
	session := a.use("open_session", object{"controller_id": chat, "server_id": server, "name": "lewat stdio"})["session_id"].(string)
	a.use("send_input", object{"controller_id": chat, "session_id": session, "text": "echo hasil-$((40+2))", "enter": true})
	a.waits(session, "", "hasil-42")
	a.use("close_session", object{"controller_id": chat, "session_id": session})

	// The desktop app asks about sudo itself, so this is the first that Jentera tells.
	mine := newSession(me, "punyaku", object{"server_id": server})
	a.use("request_access", object{"controller_id": chat, "kind": "session", "id": mine, "reason": "membaca hasil"})
	select {
	case text := <-told:
		if text != "approval Claude Code meminta akses: Sesi punyaku, diminta dari chat Lokal /izin" {
			t.Errorf("told %q", text)
		}
	case <-time.After(5 * time.Second):
		t.Error("the user was not told about the request")
	}
	me.ok("POST", "/v1/sessions/"+mine+"/terminate", nil)

	// A skill is there for the chat after the user agreed.
	a.use("save_skill", object{"controller_id": chat, "name": "commit", "about": "Pesan commit", "text": "Pendek.", "reason": "uji", "files": []object{{"path": "a.sh", "text": "true"}}})
	waiting := me.ok("GET", "/v1/skills", nil).object(t)["skills"].([]any)[0].(object)
	commit := "/v1/skills/" + waiting["id"].(string)
	me.ok("PUT", commit, object{"name": "commit", "about": "Pesan commit", "needs": "", "worker": "chosen", "leader": true, "content": me.ok("GET", commit, nil).object(t)["proposed"]})
	if o := a.use("get_skills", object{"name": "commit"}); waiting["active"] != false || o["text"] != "Pendek." || o["waits_for_user"] != nil || len(o["files"].([]any)) != 1 {
		t.Errorf("the skill = %v, before %v", o, waiting)
	}

	// The queue goes on by itself.
	claude := ready(t, me, server, "claude")
	task := func(title, check string, after ...string) object {
		return object{"key": title, "title": title, "account_id": claude, "model": "sonnet", "server_id": server, "working_directory": "/tmp/uji-lokal",
			"instructions": "TULIS " + title, "check_command": check, "depends_on": after, "skills": []string{"commit"}}
	}
	list := a.use("create_tasks", object{"controller_id": chat, "title": "Uji lokal", "idempotency_key": "lokal",
		"tasks": []object{task("satu", "test -f hasil.txt"), task("dua", "true", "satu")}})["task_list_id"].(string)
	me.taskIs(list, "dua", "done")

	// The user opens a server and a folder on request.
	connection := "/v1/connections/" + connections[0]["id"].(string)
	me.ok("PATCH", connection, object{"access": object{"server_ids": []string{}, "folders": []string{"/tmp/lain"}, "all_accounts": true, "capabilities": []string{"files"}}})
	a.fails("server_not_allowed", "list_directory", object{"server_id": server, "path": "/tmp/uji-lokal"})
	for _, ask := range []object{{"kind": "server", "server_name": "web-1"}, {"kind": "folder", "folder": "/tmp/uji-lokal"}} {
		ask["controller_id"], ask["reason"] = chat, "melanjutkan tugas"
		id := a.use("request_access", ask)["id"].(string)
		me.ok("POST", "/v1/access-requests/"+id+"/approve", nil)
	}
	a.use("list_directory", object{"server_id": server, "path": "/tmp/uji-lokal"})

	// SQLite understands the query of every list.
	projects := me.ok("GET", "/v1/projects", nil).list(t)
	if len(projects) == 0 || projects[0]["name"] != "Toko" || len(projects[0]["folders"].([]any)) == 0 {
		t.Errorf("projects = %v", projects)
	}
	for _, path := range []string{"sessions?active=false&origin=ai&chat_id=" + chat, "approvals", "approval-rules", "settings", "emergency", "audit?server_id=" + server, "access-requests",
		"ai-actions?chat_id=" + chat, "task-lists?active=false&chat_id=" + chat, "ai/accounts", "ai/runs?active=false&server_id=" + server, "servers/" + server + "/ai", "projects/" + projects[0]["id"].(string)} {
		me.ok("GET", "/v1/"+path, nil)
	}
	for _, tool := range []string{"list_projects", "list_servers", "list_sessions", "list_tasks", "list_approvals", "list_ai_accounts"} {
		a.use(tool, nil)
	}
	a.use("get_work_context", object{"controller_id": chat})
	if events := a.use("get_audit_events", nil)["events"].([]any); len(events) == 0 {
		t.Error("the app sees none of its own audit entries")
	}

	// Without its connection an app is a stranger again.
	me.ok("DELETE", connection, nil)
	a.fails("waiting_for_user", "list_servers", nil)
	question()
}
