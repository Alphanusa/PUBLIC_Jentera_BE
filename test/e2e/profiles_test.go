//go:build e2e

package e2e

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/test/mock"
)

// TestComputerProfiles lets a computer say which AI profiles this Jentera may use there.
func TestComputerProfiles(t *testing.T) {
	admin := open(t, "admin")
	pc := mock.NewPC(base)
	created := admin.ok("POST", "/v1/servers", object{"name": "Laptop AI", "platform": "linux", "public_key": pc.PublicKey()}).object(t)
	access := created["agent"].(object)
	pc.ServerID, pc.LoginKey = access["server_id"].(string), access["login_key"].(string)
	path := "/v1/servers/" + pc.ServerID
	home, work := t.TempDir(), core.NewID().String()
	login := func(folder, email string) {
		if err := os.MkdirAll(filepath.Join(home, folder), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(home, folder, "masuk"), []byte(email), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	login(".codex", "orang@contoh.id")
	login(".claude", "orang@contoh.id")
	login(".jentera/ai/"+work, "kantor@contoh.id")
	programs := must(filepath.Abs("../mock/machine"))
	pc.Env = []string{"HOME=" + home, "SHELL=/bin/sh", "PATH=" + programs + ":/usr/bin:/bin", "CODEX_HOME=", "CLAUDE_CONFIG_DIR="}

	// An agent from before: every login of the person is there at once.
	ended := make(chan int, 1)
	serve := func() {
		go func() { code, _ := pc.Serve(); ended <- code }()
		eventually(t, "the computer connected", 10*time.Second, func() bool { return admin.ok("GET", path, nil).object(t)["status"] == "connected" })
	}
	on := func() (enabled []object) {
		for _, a := range admin.ok("GET", path+"/ai", nil).object(t)["accounts"].([]any) {
			if a.(object)["enabled"] == true {
				enabled = append(enabled, a.(object))
			}
		}
		return enabled
	}
	labels := func() string {
		names := []string{}
		for _, a := range on() {
			names = append(names, a["provider"].(string)+" "+a["label"].(string)+" "+a["status"].(string))
		}
		return strings.Join(names, ", ")
	}
	serve()
	eventually(t, "the logins of the person", 20*time.Second, func() bool { return len(on()) == 2 })

	// The new agent tells what the person allows. Nothing, at first.
	var list atomic.Pointer[[]map[string]any]
	list.Store(&[]map[string]any{})
	pc.Profiles = func() []map[string]any { return *list.Load() }
	again := func() {
		pc.Drop()
		<-ended
		serve()
	}
	again()
	eventually(t, "no logins", 20*time.Second, func() bool { return len(on()) == 0 })

	mine := admin.ok("POST", "/v1/ai/accounts", object{"provider": "codex", "label": "Milik Jentera ini", "server_ids": []string{pc.ServerID}}).object(t)["id"].(string)
	kantor := map[string]any{"id": work, "provider": "claude", "name": "Claude kantor", "note": "Jangan sering dipakai", "ask_first": true}
	own := map[string]any{"id": core.NewID(), "provider": "codex", "name": "Bawaan", "own": true}
	list.Store(&[]map[string]any{kantor, {"id": "bukan id", "provider": "claude", "name": "x"}, own, {"id": core.NewID(), "provider": "lain", "name": "x"}})
	again()
	want := "claude Claude kantor logged_in, codex Bawaan Laptop AI logged_in, codex Milik Jentera ini logged_out"
	eventually(t, want, 20*time.Second, func() bool { return labels() == want })
	first, second := on()[0], on()[1]
	if first["note"] != "Jangan sering dipakai" || first["ask_first"] != true || first["managed"] != true || second["ask_first"] != false || on()[2]["managed"] != false {
		t.Errorf("accounts = %v", on())
	}
	work = first["id"].(string)
	if a := account(admin, work); a["email"] != "kantor@contoh.id" || a["kind"] != "subscription" || a["machine"].(object)["id"] != pc.ServerID || a["servers"].([]any)[0].(object)["priority"] != 1.0 {
		t.Errorf("account = %v", a)
	}

	// Its rules are only changed at the computer.
	admin.refused(409, "managed_by_computer", "PATCH", "/v1/ai/accounts/"+work, object{"ask_first": false})
	admin.refused(409, "managed_by_computer", "PATCH", "/v1/ai/accounts/"+work, object{"server_ids": []string{}})
	admin.refused(409, "managed_by_computer", "POST", "/v1/ai/accounts/"+work+"/login", object{"server_id": pc.ServerID})
	admin.refused(409, "managed_by_computer", "POST", "/v1/ai/accounts/"+work+"/logout", object{"server_id": pc.ServerID})
	admin.refused(409, "managed_by_computer", "DELETE", "/v1/ai/accounts/"+work, nil)
	for _, ids := range [][]any{{mine}, {second["id"], work, mine}, {mine, work, second["id"]}} {
		admin.refused(409, "managed_by_computer", "PUT", path+"/ai", object{"account_ids": ids})
	}
	admin.ok("PUT", path+"/ai", object{"account_ids": []any{work, second["id"]}})
	admin.ok("PUT", path+"/ai", object{"account_ids": []any{work, second["id"], mine}})
	admin.ok("PATCH", "/v1/ai/accounts/"+work, object{"max_sessions": 2})

	folder := t.TempDir()
	run := object{"server_id": pc.ServerID, "account_id": work, "working_directory": folder, "prompt": "TULIS"}
	id := admin.ok("POST", "/v1/ai/runs", run).object(t)["id"].(string) // a person is not asked
	admin.runState(id, "idle")
	if _, err := os.Stat(folder + "/hasil.txt"); err != nil {
		t.Error(err)
	}
	admin.ok("POST", "/v1/sessions/"+id+"/terminate", nil)

	// Taken back at the computer: that counts at once, before Jentera looks again.
	list.Store(&[]map[string]any{own})
	admin.refused(409, "account_not_allowed", "POST", "/v1/ai/runs", run)
	if a := account(admin, work); len(a["servers"].([]any)) != 0 || a["max_sessions"] != 2.0 {
		t.Errorf("after it was taken back: %v", a)
	}
	admin.refused(409, "managed_by_computer", "PUT", path+"/ai", object{"account_ids": []any{second["id"], work}})
	eventually(t, "the end of the run", 10*time.Second, func() bool { return len(account(admin, work)["active"].([]any)) == 0 })
	admin.ok("DELETE", "/v1/ai/accounts/"+work, nil)
	pc.Drop()
	<-ended
	admin.ok("DELETE", path, nil)
	admin.ok("DELETE", "/v1/ai/accounts/"+mine, nil)
}

// TestAskFirst uses an account that the user wants to be asked for.
func TestAskFirst(t *testing.T) {
	admin, server := open(t, "admin"), aiMachine(t)
	claude, codex := ready(t, admin, server, "claude"), ready(t, admin, server, "codex")
	admin.refused(400, "validation_error", "PATCH", "/v1/ai/accounts/"+claude, object{"note": strings.Repeat("x", 501)})
	admin.ok("PATCH", "/v1/ai/accounts/"+claude, object{"note": " API key berbayar ", "ask_first": true})
	defer admin.ok("PATCH", "/v1/ai/accounts/"+claude, object{"note": "", "ask_first": false})
	a := connect(t, "admin", "Penanya", fullAccess)
	chat := a.use("register_controller", object{"label": "Izin profil", "purpose": "Menguji"})["controller_id"].(string)

	seen := a.use("list_ai_accounts", nil)["accounts"].([]any)
	at := slices.IndexFunc(seen, func(v any) bool { return v.(object)["id"] == claude })
	if v := seen[at].(object); v["note_of_user"] != "API key berbayar" || v["ask_first"] != true || v["servers"].([]any)[0].(object)["priority"] == nil {
		t.Errorf("account = %v", v)
	}

	asked := func() []object {
		return slices.DeleteFunc(admin.ok("GET", "/v1/access-requests", nil).list(t), func(r object) bool { return r["kind"] != "account" })
	}
	answer := func(how string) object {
		t.Helper()
		eventually(t, "the question", 20*time.Second, func() bool { return len(asked()) == 1 })
		return admin.ok("POST", "/v1/access-requests/"+asked()[0]["id"].(string)+"/"+how, nil).object(t)
	}
	start := object{"controller_id": chat, "server_id": server, "account_id": claude, "model": "sonnet", "working_directory": "/tmp", "prompt": "halo", "purpose": "uji izin", "idempotency_key": "izin"}
	a.fails("approval_needed", "start_agent", start)
	start["purpose"] = "ditulis lain" // the same question all the same
	a.fails("approval_needed", "start_agent", start)
	r := answer("approve")
	if r["account"].(object)["id"] != claude || r["server"].(object)["id"] != server || r["folder"] != "/tmp" || r["reason"] != "uji izin" || r["task"] != nil {
		t.Errorf("request = %v", r)
	}
	start["working_directory"] = "/var/tmp" // which is not what was asked
	a.fails("approval_needed", "start_agent", start)
	answer("deny")
	start["working_directory"] = "/tmp"
	id := a.use("start_agent", start)["session_id"].(string)
	admin.runState(id, "idle")
	if s := a.use("get_access_request", object{"request_id": r["id"]}); s["status"] != "used" {
		t.Errorf("request = %v", s)
	}
	a.use("close_session", object{"controller_id": chat, "session_id": id})
	eventually(t, "the end of the run", 10*time.Second, func() bool { return len(account(admin, claude)["active"].([]any)) == 0 })
	start["idempotency_key"] = "izin 2"
	a.fails("approval_needed", "start_agent", start) // once is once
	answer("deny")

	one := func(title, account string) object {
		return object{"title": title, "account_id": account, "account_reason": "paling kuat", "model": map[string]string{claude: "sonnet", codex: "gpt-uji"}[account],
			"server_id": server, "working_directory": "/tmp", "instructions": title, "check_command": "true"}
	}
	create := func(title string, tasks ...object) string {
		return a.use("create_tasks", object{"controller_id": chat, "title": title, "tasks": tasks})["task_list_id"].(string)
	}
	list := create("Dengan izin", one("boleh", claude), one("bebas", codex))
	admin.taskIs(list, "bebas", "done")
	if w := admin.tasks(list)["boleh"]; w["status"] != "queued" || w["waiting_for"] != "approval" {
		t.Errorf("task = %v", w)
	}
	if r := answer("approve"); r["task"].(object)["name"] != "boleh" || r["reason"] != "paling kuat" {
		t.Errorf("request = %v", r)
	}
	admin.taskIs(list, "boleh", "done")

	list = create("Tanpa izin", one("tolak", claude))
	answer("deny")
	failed := admin.taskIs(list, "tolak", "failed")
	if !strings.Contains(failed["error"].(string), "ditolak") {
		t.Errorf("task = %v", failed)
	}
	// An AI has to ask again. A person who tries it again agrees with that.
	a.use("retry_task", object{"controller_id": chat, "task_id": failed["id"]})
	answer("deny")
	admin.taskIs(list, "tolak", "failed")
	admin.ok("POST", "/v1/tasks/"+failed["id"].(string)+"/retry", object{})
	admin.taskIs(list, "tolak", "done")

	list = create("Batal", one("batal", claude))
	eventually(t, "the question", 20*time.Second, func() bool { return len(asked()) == 1 })
	admin.ok("POST", "/v1/task-lists/"+list+"/cancel", nil)
	if left := asked(); len(left) != 0 {
		t.Errorf("a cancelled task still asks: %v", left)
	}
}
