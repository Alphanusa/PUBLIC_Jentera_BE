//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alphanusa/public_jentera_be/core/role"
)

func account(b *browser, id string) object {
	return b.ok("GET", "/v1/ai/accounts/"+id, nil).object(b.t)
}

// loginOn does what a user does on the login page, and returns how it ended.
func loginOn(b *browser, id, server, code string, restart bool) object {
	b.t.Helper()
	login := b.ok("POST", "/v1/ai/accounts/"+id+"/login", object{"server_id": server, "restart": restart}).object(b.t)
	path := "/v1/ai/logins/" + login["id"].(string)
	eventually(b.t, "a link", 10*time.Second, func() bool {
		login = b.ok("GET", path, nil).object(b.t)
		return login["status"] != "starting"
	})
	if login["status"] == "waiting_browser" && login["needs_code"] == true {
		b.ok("POST", path+"/code", object{"code": code})
	}
	seen := login
	eventually(b.t, "the end of the login", 20*time.Second, func() bool {
		login = b.ok("GET", path, nil).object(b.t)
		return login["status"] != "waiting_browser" && login["status"] != "checking"
	})
	login["seen_url"], login["seen_code"] = seen["url"], seen["user_code"]
	return login
}

func (b *browser) runState(session, state string) object {
	b.t.Helper()
	var agent object
	eventually(b.t, "the agent "+state, 30*time.Second, func() bool {
		agent, _ = b.ok("GET", "/v1/sessions/"+session, nil).object(b.t)["agent"].(object)
		return agent != nil && agent["state"] == state
	})
	return agent
}

func TestAIAccounts(t *testing.T) {
	admin, server := open(t, "admin"), aiMachine(t)
	var clis object
	eventually(t, "the programs", 20*time.Second, func() bool {
		clis = admin.ok("GET", "/v1/servers/"+server+"/ai", nil).object(t)
		return !slices.ContainsFunc(clis["clis"].([]any), func(c any) bool { return c.(object)["installed"] == nil })
	})
	for _, c := range clis["clis"].([]any) {
		if c := c.(object); c["installed"] != true || c["outdated"] != false || c["version"] != c["min_version"] || !strings.HasPrefix(c["install_command"].(string), "curl -fsSL https://") {
			t.Errorf("cli = %v", c)
		}
	}

	codex := admin.ok("POST", "/v1/ai/accounts", object{"provider": "codex", "label": "Codex Uji", "email": "uji@contoh.id", "server_ids": []string{server}}).object(t)["id"].(string)
	claude := admin.ok("POST", "/v1/ai/accounts", object{"provider": "claude", "label": "Claude Uji", "server_ids": []string{server}}).object(t)["id"].(string)
	admin.refused(409, "name_taken", "POST", "/v1/ai/accounts", object{"provider": "codex", "label": "codex uji"})
	admin.refused(409, "account_logged_out", "POST", "/v1/ai/runs", object{"server_id": server, "account_id": codex, "working_directory": "/tmp"})

	// Codex shows a code that the user types on its page.
	if l := loginOn(admin, codex, server, "", false); l["status"] != "succeeded" || l["seen_code"] != "ABCD-12345" || l["seen_url"] != "https://auth.openai.com/codex/device" {
		t.Errorf("login = %v", l)
	}
	a := account(admin, codex)
	on := a["servers"].([]any)[0].(object)
	if on["status"] != "logged_in" || on["email"] != "uji@contoh.id" || on["method"] != "browser" || on["installed_by"] == nil || a["plan"] != "plus" || a["limits"].(object)["five_hour"].(object)["used_percent"] != 42.0 {
		t.Errorf("account = %v", a)
	}

	// Claude Code gets a code from the user. A wrong one ends the login.
	if l := loginOn(admin, claude, server, "salah", false); l["status"] != "failed" || !strings.Contains(l["error"].(string), "wasn't accepted") {
		t.Errorf("a wrong code: %v", l)
	}
	if l := loginOn(admin, claude, server, "kode#benar", false); l["status"] != "succeeded" {
		t.Errorf("login = %v", l)
	}
	if a := account(admin, claude); a["email"] != "uji@contoh.id" || a["plan"] != "max" { // filled in from the login
		t.Errorf("account = %v", a)
	}
	// Its limits are known before the first session.
	if l := account(admin, claude)["limits"].(object); l["five_hour"].(object)["used_percent"] != 30.0 || l["models"].([]any)[0].(object)["seven_day"].(object)["used_percent"] != 64.0 {
		t.Errorf("limits = %v", l)
	}

	// Somebody else logs in: no new sessions until the user says what is right.
	if out, err := world.Machine("printf lain@contoh.id > /tmp/ai-email"); err != nil {
		t.Fatal(out)
	}
	if l := loginOn(admin, codex, server, "", true); l["status"] != "failed" || !strings.Contains(l["error"].(string), "lain@contoh.id") {
		t.Errorf("a login of somebody else: %v", l)
	}
	admin.refused(409, "other_account", "POST", "/v1/ai/runs", object{"server_id": server, "account_id": codex, "working_directory": "/tmp"})
	if a := admin.ok("PATCH", "/v1/ai/accounts/"+codex, object{"email": "lain@contoh.id"}).object(t); a["servers"].([]any)[0].(object)["status"] != "logged_in" {
		t.Errorf("after Pakai akun ini: %v", a["servers"])
	}

	// Only its owner uses a personal account. Priority is per server.
	member := open(t, "operator")
	member.refused(403, "forbidden", "PATCH", "/v1/ai/accounts/"+codex, object{"label": "x"})
	models := admin.ok("GET", "/v1/ai/accounts/"+claude+"/models", nil).object(t)
	if m := models["models"].([]any); len(m) != 1 || m[0].(object)["id"] != "sonnet" || models["fetched_at"] == nil {
		t.Errorf("models = %v", models)
	}
	order := func(ids ...string) object {
		return admin.ok("PUT", "/v1/servers/"+server+"/ai", object{"account_ids": ids}).object(t)
	}
	if v := order(claude, codex); v["accounts"].([]any)[0].(object)["id"] != claude || v["default_codex_id"] != codex {
		t.Errorf("server = %v", v)
	}

	// An API key goes to the program and nowhere else.
	team := admin.ok("POST", "/v1/ai/accounts", object{"provider": "claude", "label": "API", "kind": "api_key", "server_ids": []string{server}}).object(t)["id"].(string)
	results := admin.ok("PUT", "/v1/ai/accounts/"+team+"/key", object{"key": "sk-ant-uji-rahasia-1234567890", "server_ids": []string{server}}).list(t)
	if results[0]["ok"] != true {
		t.Errorf("key = %v", results)
	}
	if s := account(admin, team)["servers"].([]any)[0].(object); s["status"] != "logged_in" || s["key_last4"] != "7890" || s["method"] != "api_key" {
		t.Errorf("key account = %v", s)
	}
	if out, err := world.Machine("stat -c '%a %U' /home/jentera/.jentera/ai/" + team + "/key"); err != nil || strings.TrimSpace(out) != "600 jentera" {
		t.Errorf("the key file is %q", out)
	}
	for _, e := range admin.ok("GET", "/v1/audit?size=100", nil).list(t) {
		if strings.Contains(string(must(json.Marshal(e))), "rahasia") {
			t.Error("the key is in the audit log")
		}
	}
	admin.ok("DELETE", "/v1/ai/accounts/"+team+"/key", object{"server_ids": []string{server}})
	if s := account(admin, team)["servers"].([]any)[0].(object); s["status"] != "logged_out" || s["key_last4"] != nil {
		t.Errorf("after removing the key: %v", s)
	}
	admin.ok("DELETE", "/v1/ai/accounts/"+team, nil)
}

func TestAIRuns(t *testing.T) {
	admin, server := open(t, "admin"), aiMachine(t)
	ids := map[string]string{}
	for _, a := range admin.ok("GET", "/v1/ai/accounts", nil).list(t) {
		ids[a["provider"].(string)] = a["id"].(string)
	}
	start := func(account, prompt string) object {
		return object{"server_id": server, "account_id": account, "working_directory": "/tmp", "prompt": prompt}
	}
	for provider, tokens := range map[string]float64{"codex": 120, "claude": 110} {
		session := admin.ok("POST", "/v1/ai/runs", start(ids[provider], "Tes 'satu' $HOME")).object(t)
		id := session["id"].(string)
		if session["agent"] == nil || session["origin"] != "manual" {
			t.Fatalf("session = %v", session)
		}
		agent := admin.runState(id, "idle")
		if u := agent["usage"].(object); u["input_tokens"] != tokens {
			t.Errorf("%s used %v", provider, u)
		}
		admin.refused(409, "account_full", "POST", "/v1/ai/runs", start(ids[provider], ""))
		admin.refused(409, "account_in_use", "DELETE", "/v1/ai/accounts/"+ids[provider], nil)
		x := admin.terminal(id, "")
		x.shows("Selesai: Tes 'satu' $HOME")
		if told := startOf(t, "Tes .satu. .HOME"); strings.Contains(told, "You are a worker") || !strings.Contains(told, "What Jentera set up on this machine:") {
			t.Errorf("an agent that a person started was told: %s", told)
		}
		x.types("TANYA dulu\r")
		admin.runState(id, "waiting_input")
		x.types("y\r")
		admin.runState(id, "idle")
		x.types("LIMIT\r")
		admin.runState(id, "limited")
		x.types("LOGOUT\r")
		admin.runState(id, "logged_out")
		if s := account(admin, ids[provider])["servers"].([]any)[0].(object); s["status"] != "expired" {
			t.Errorf("after the provider refused the login: %v", s)
		}
		x.types(map[string]string{"codex": "/quit\r", "claude": "/exit\r"}[provider])
		eventually(t, "the end of the run", 15*time.Second, func() bool {
			runs := admin.ok("GET", "/v1/ai/runs?account_id="+ids[provider], nil).list(t)
			return len(runs) == 1 && runs[0]["state"] == "finished" && runs[0]["ended_at"] != nil
		})
		if provider == "claude" { // its status line is newer, and keeps what only the check knows
			if l := account(admin, ids[provider])["limits"].(object); l["five_hour"].(object)["used_percent"] != 81.5 || l["models"] == nil {
				t.Errorf("limits = %v", l)
			}
		}
		admin.ok("POST", "/v1/ai/accounts/"+ids[provider]+"/check", nil)
	}
	admin.refused(400, "working_directory_missing", "POST", "/v1/ai/runs", object{"server_id": server, "account_id": ids["codex"], "working_directory": "/tidak/ada"})
	admin.ok("PATCH", "/v1/ai/accounts/"+ids["codex"], object{"models": []object{{"id": "gpt-uji"}}, "max_sessions": 2})
	admin.refused(409, "model_not_allowed", "POST", "/v1/ai/runs", object{"server_id": server, "account_id": ids["codex"], "working_directory": "/tmp", "model": "lain"})
}

// TestBuiltinAccount finds the login that a person already had on the machine.
func TestBuiltinAccount(t *testing.T) {
	admin, server := open(t, "admin"), aiMachine(t)
	if out, err := world.Machine("su jentera -c 'mkdir -p ~/.codex; printf orang@contoh.id > ~/.codex/masuk'"); err != nil {
		t.Fatal(out)
	}
	admin.ok("POST", "/v1/servers/"+server+"/check", nil)
	var found object
	eventually(t, "the login of the machine", 20*time.Second, func() bool {
		for _, a := range admin.ok("GET", "/v1/ai/accounts", nil).list(t) {
			if a["kind"] == "builtin" {
				found = a
			}
		}
		return found != nil && len(found["servers"].([]any)) == 1 && found["servers"].([]any)[0].(object)["status"] == "logged_in"
	})
	if found["email"] != "orang@contoh.id" || found["machine"].(object)["id"] != server || found["owner"] == nil || found["can_use"] != true {
		t.Errorf("account = %v", found)
	}
	path := "/v1/ai/accounts/" + found["id"].(string)
	admin.refused(409, "builtin_account", "DELETE", path, nil)
	admin.refused(409, "builtin_account", "POST", path+"/logout", object{"server_id": server})
	id := admin.ok("POST", "/v1/ai/runs", object{"server_id": server, "account_id": found["id"], "working_directory": "/tmp", "prompt": "halo"}).object(t)["id"].(string)
	admin.runState(id, "idle")
	admin.ok("POST", "/v1/sessions/"+id+"/terminate", nil)
}

// ready returns an account of a provider that is logged in on the test server.
func ready(t *testing.T, admin *browser, server, provider string) string {
	t.Helper()
	for _, a := range admin.ok("GET", "/v1/ai/accounts", nil).list(t) {
		if a["provider"] != provider || a["kind"] == "builtin" {
			continue
		}
		id := a["id"].(string)
		admin.ok("PATCH", "/v1/ai/accounts/"+id, object{"models": []object{}, "max_sessions": 1})
		eventually(t, "the end of what an earlier test ran", 20*time.Second, func() bool { return len(account(admin, id)["active"].([]any)) == 0 })
		if a["servers"].([]any)[0].(object)["status"] != "logged_in" {
			if end := loginOn(admin, id, server, "benar", true); end["status"] != "succeeded" {
				t.Fatalf("login = %v", end)
			}
		}
		return id
	}
	admin.ok("POST", "/v1/ai/accounts", object{"provider": provider, "label": provider + " tugas", "server_ids": []string{server}})
	return ready(t, admin, server, provider)
}

// startOf returns what started the agent whose prompt has a line, which is a pattern.
func startOf(t *testing.T, line string) string {
	t.Helper()
	out, err := world.Machine("cd /home/jentera/.jentera/runs && cat \"$(dirname \"$(grep -lx '" + line + "' */prompt | head -n 1)\")/start\"")
	if err != nil {
		t.Fatal(err, out)
	}
	return out
}

func TestMCPAgents(t *testing.T) {
	admin, server := open(t, "admin"), aiMachine(t)
	claude, codex := ready(t, admin, server, "claude"), ready(t, admin, server, "codex")
	a := connect(t, "admin", "Agent", object{"all_servers": true, "all_accounts": false, "account_ids": []string{claude}, "capabilities": []string{"terminal", "agent"}})
	registered := a.use("register_controller", object{"label": "Pemimpin agent", "purpose": "Menguji"})
	chat := registered["controller_id"].(string)
	if registered["your_role"] != role.Leader {
		t.Errorf("the role of the chat = %v", registered["your_role"])
	}
	if again := a.use("register_controller", object{"controller_id": chat, "summary": "Menguji"}); again["your_role"] != nil {
		t.Errorf("the chat got its role again: %v", again["your_role"])
	}
	if asked := a.use("register_controller", object{"controller_id": chat}); asked["your_role"] != role.Leader {
		t.Errorf("the chat asked for its role and got %v", asked["your_role"])
	}
	// A chat from before a change of the guide gets the new one with what it does anyway.
	if out, err := world.SQL("UPDATE connection.chats SET role_version = 'lama' WHERE id = '" + chat + "'"); err != nil {
		t.Fatal(err, out)
	}
	for i, want := range []any{role.Leader, nil} {
		if o := a.use("set_purpose", object{"controller_id": chat, "purpose": "Menguji"}); o["your_role"] != want || o["purpose"] != "Menguji" {
			t.Errorf("purpose %d = %v", i, o)
		}
	}

	accounts := a.use("list_ai_accounts", nil)["accounts"].([]any)
	if len(accounts) != 1 || accounts[0].(object)["id"] != claude || accounts[0].(object)["email"] != nil || accounts[0].(object)["limits"] == nil {
		t.Errorf("accounts = %v", accounts)
	}
	if on := a.use("get_server", object{"server_id": server})["ai"].(object); len(on["accounts_by_priority"].([]any)) != 1 || len(on["programs"].([]any)) != 2 {
		t.Errorf("agents of the server = %v", on)
	}
	if models := a.use("list_models", object{"account_id": claude})["models"].([]any); len(models) == 0 {
		t.Error("no models")
	}
	start := object{"controller_id": chat, "server_id": server, "account_id": claude, "model": "sonnet", "prompt": "satu\ndua", "purpose": "uji", "idempotency_key": "a1"}
	started := a.use("start_agent", start)
	id := started["session_id"].(string)
	if folder := started["working_directory"].(string); !strings.HasPrefix(folder, "/home/jentera/projects/_tanpa-project/") || !strings.HasSuffix(folder, "-pemimpin-agent") {
		t.Errorf("the agent works in %s", folder)
	}
	if again := a.use("start_agent", start)["session_id"]; again != id {
		t.Errorf("a repeated call started %v", again)
	}
	if told := startOf(t, "satu"); !strings.Contains(told, "'--append-system-prompt' '"+role.Worker+"\nWhat Jentera set up on this machine:") {
		t.Errorf("the agent was not told its role: %s", told)
	}
	status := func(state string) object {
		t.Helper()
		var o object
		eventually(t, "the agent "+state, 30*time.Second, func() bool {
			o = a.use("get_agent_status", object{"session_id": id, "seconds": 5})
			return o["state"] == state
		})
		return o
	}
	if o := status("idle"); !strings.HasPrefix(o["last_message"].(string), "Selesai: satu") || o["model_used"] != "claude-uji" {
		t.Errorf("status = %v", o)
	}
	// Its terminal says the same in short, and the output only when asked.
	short := a.use("read_output", object{"session_id": id})
	if agent := short["agent"].(object); short["text"] != "" || agent["state"] != "idle" || !strings.HasPrefix(agent["last_message"].(string), "Selesai: satu") {
		t.Errorf("the terminal of an agent = %v", short)
	}
	if o := a.use("read_output", object{"session_id": id, "cursor": short["cursor"], "full": true}); !strings.Contains(o["text"].(string), "Claude Code tiruan") {
		t.Errorf("its output = %v", o)
	}
	start["idempotency_key"] = "a2"
	a.fails("account_full", "start_agent", start)
	start["idempotency_key"], start["account_id"] = "a3", codex
	a.fails("account_not_allowed", "start_agent", start)

	prompt := func(text string) object {
		return object{"controller_id": chat, "session_id": id, "prompt": text, "purpose": "lanjut"}
	}
	if o := a.use("send_agent_prompt", prompt("tiga")); o["state"] != "working" || o["last_message"] != nil {
		t.Errorf("after a prompt: %v", o)
	}
	if o := status("idle"); o["last_message"] != "Selesai: tiga" {
		t.Errorf("status = %v", o)
	}
	// The question of an agent is not answered by accident.
	a.use("send_agent_prompt", prompt("TANYA"))
	status("waiting_input")
	if o := a.use("read_output", object{"session_id": id}); !strings.Contains(o["text"].(string), "Jalankan perintah ini?") {
		t.Errorf("the question = %v", o)
	}
	a.fails("agent_asks", "send_agent_prompt", prompt("ya"))
	a.use("send_keys", object{"controller_id": chat, "session_id": id, "keys": []string{"y", "Enter"}})
	status("idle")

	// The agent has an activity of its own in that of the chat, and a new one when the
	// chat gives it something else to do.
	a.use("set_purpose", object{"controller_id": chat, "purpose": "Yang lain"})
	a.use("send_agent_prompt", prompt("empat"))
	status("idle")
	doing := admin.ok("GET", "/v1/activities?session_id="+id, nil).list(t)
	if len(doing) != 2 || doing[0]["parent"].(object)["name"] != "Yang lain" || doing[0]["purpose"] != "lanjut" || doing[0]["open"] != true ||
		doing[1]["parent"].(object)["name"] != "Menguji" || doing[1]["purpose"] != "uji" || doing[1]["ended_at"] == nil || doing[1]["agent"].(object)["provider"] != "claude" {
		t.Errorf("activities of the agent = %v", doing)
	}

	link := a.use("request_login", object{"controller_id": chat, "account_id": claude, "server_id": server})
	if !strings.HasPrefix(link["url"].(string), base+"/akun-ai/login?account="+claude) {
		t.Errorf("login = %v", link)
	}
	a.use("close_session", object{"controller_id": chat, "session_id": id})
	eventually(t, "the end of the activity", 10*time.Second, func() bool {
		return admin.ok("GET", "/v1/activities/"+doing[0]["id"].(string), nil).object(t)["ended_at"] != nil
	})
	plain := a.use("open_session", object{"controller_id": chat, "server_id": server, "name": "biasa", "idempotency_key": "p"})["session_id"].(string)
	a.fails("no_agent", "get_agent_status", object{"session_id": plain})
	a.use("close_session", object{"controller_id": chat, "session_id": plain})
}

func TestMCPSkills(t *testing.T) {
	admin, server := open(t, "admin"), aiMachine(t)
	claude, codex := ready(t, admin, server, "claude"), ready(t, admin, server, "codex")
	a := connect(t, "admin", "Skill", object{"all_servers": true, "all_accounts": true, "capabilities": []string{"terminal", "agent"}})
	save := func(method, path string, in object) object {
		t.Helper()
		return admin.ok(method, "/v1/skills"+path, in).object(t)
	}
	singkat := save("POST", "", object{"name": "singkat", "about": "Cara menjawab", "needs": "", "worker": "always", "leader": true, "content": object{"text": "Jawab singkat.", "files": []object{}}})
	t.Cleanup(func() {
		for _, one := range admin.ok("GET", "/v1/skills", nil).object(t)["skills"].([]any) {
			admin.ok("DELETE", "/v1/skills/"+one.(object)["id"].(string), nil)
		}
	})

	// The chat sees only what is marked for it, and learns of the others when it asks.
	registered := a.use("register_controller", object{"label": "Penulis skill", "purpose": "Menguji"})
	if own := registered["your_skills"].([]any); len(own) != 1 || own[0].(object)["name"] != "singkat" || registered["skills_for_agents"] != nil {
		t.Errorf("registered = %v", registered)
	}
	chat := registered["controller_id"].(string)
	wanted := object{"controller_id": chat, "name": "periksa", "about": "Cara memeriksa", "text": "Jalankan scripts/periksa.sh.", "needs": "Linux", "reason": "sering diulang",
		"files": []object{{"path": "scripts/periksa.sh", "text": "#!/bin/sh\necho diperiksa\n"}}}
	if o := a.use("save_skill", wanted); o["status"] != "waits_for_user" || o["where"] != base+"/skill" {
		t.Errorf("saved = %v", o)
	}
	run := object{"controller_id": chat, "server_id": server, "account_id": claude, "model": "sonnet", "prompt": "pakai skill", "purpose": "uji", "idempotency_key": "s1", "skills": []string{"periksa"}}
	a.fails("unknown_skill", "start_agent", run)

	// The person sees every file before it counts.
	id := ""
	for _, one := range admin.ok("GET", "/v1/skills", nil).object(t)["skills"].([]any) {
		if one := one.(object); one["name"] == "periksa" {
			if id = one["id"].(string); one["active"] != false || one["proposal"].(object)["scripts"] != true {
				t.Errorf("the proposal = %v", one)
			}
		}
	}
	proposed := save("GET", "/"+id, nil)["proposed"].(object)
	if f := proposed["files"].([]any)[0].(object); f["script"] != true || f["text"] != "#!/bin/sh\necho diperiksa\n" {
		t.Errorf("the proposed file = %v", f)
	}
	save("PUT", "/"+id, object{"name": "periksa", "about": "Cara memeriksa", "needs": "Linux", "worker": "chosen", "leader": false, "content": proposed})
	if list := a.use("get_skills", nil)["skills"].([]any); len(list) != 2 || list[0].(object)["needs"] != "Linux" || list[0].(object)["has_scripts"] != true {
		t.Errorf("skills = %v", list)
	}
	if o := a.use("get_skills", object{"name": "periksa", "file": "scripts/periksa.sh"}); o["text"] != "#!/bin/sh\necho diperiksa\n" {
		t.Errorf("the file = %v", o)
	}

	session := a.use("start_agent", run)["session_id"].(string)
	told := startOf(t, "pakai skill")
	where := regexp.MustCompile(`/home/jentera/\.jentera/runs/[0-9a-f-]+/skills`).FindString(told)
	for _, text := range []string{"before you start, and follow them in the whole task:\n- singkat: Cara menjawab File: " + where + "/singkat/SKILL.md\n",
		"- periksa: Cara memeriksa Needs: Linux File: " + where + "/periksa/SKILL.md\n", "'--allowedTools' 'Read(~" + strings.TrimPrefix(where, "/home/jentera") + "/**)' 'Edit(~" + strings.TrimSuffix(strings.TrimPrefix(where, "/home/jentera"), "skills") + "new-skills/**)'"} {
		if where == "" || !strings.Contains(told, text) {
			t.Errorf("%q is missing in %s", text, told)
		}
	}
	out, err := world.Machine("cd " + where + " && cat singkat/SKILL.md periksa/SKILL.md && periksa/scripts/periksa.sh && stat -c %a ../.")
	if err != nil || out != "Jawab singkat.Jalankan scripts/periksa.sh.diperiksa\n700\n" {
		t.Errorf("on the server: %q, %v", out, err)
	}
	a.use("close_session", object{"controller_id": chat, "session_id": session})

	// What an agent writes waits for the person too, and its leader learns of it.
	session = a.use("start_agent", object{"controller_id": chat, "server_id": server, "account_id": codex, "model": "gpt-uji", "name": "Perilis", "prompt": "USUL", "purpose": "uji", "idempotency_key": "s3"})["session_id"].(string)
	eventually(t, "the skill of an agent", 20*time.Second, func() bool {
		o := a.use("get_agent_status", object{"session_id": session})
		return o["state"] == "idle" && o["last_message"] == "[Jentera: Skill rilis dari worker ini menunggu persetujuan user di halaman Skill.]\n\nSelesai: USUL"
	})
	told = startOf(t, "USUL")
	where = regexp.MustCompile(`/\.jentera/runs/[0-9a-f-]+/new-skills`).FindString(told)
	for _, text := range []string{"to /home/jentera" + where + "/NAME/SKILL.md", `'sandbox_workspace_write.writable_roots=["/opt/orang","/home/jentera` + where + `"]'`, "did not get them: periksa. "} {
		if where == "" || !strings.Contains(told, text) {
			t.Errorf("%q is missing in %s", text, told)
		}
	}
	for _, one := range admin.ok("GET", "/v1/skills", nil).object(t)["skills"].([]any) {
		one := one.(object)
		if one["name"] != "rilis" {
			continue
		}
		by := one["proposal"].(object)["agent"].(object)
		if by["session"].(object)["id"] != session || by["session"].(object)["name"] != "Perilis" || by["provider"] != "codex" || by["task"] != nil || one["active"] != false || one["proposal"].(object)["reason"] != "Sulit ditemukan" {
			t.Errorf("the skill of the agent = %v", one)
		}
		admin.ok("DELETE", "/v1/skills/"+one["id"].(string)+"/proposal", nil)
	}
	a.use("close_session", object{"controller_id": chat, "session_id": session})

	// One that is off is not there for the chat, and an agent starts without it.
	save("PUT", "/"+id+"/enabled", object{"enabled": false})
	save("PUT", "/"+singkat["id"].(string)+"/enabled", object{"enabled": false})
	if list := a.use("get_skills", nil)["skills"].([]any); len(list) != 0 {
		t.Errorf("skills that are off = %v", list)
	}
	a.fails("skill_off", "save_skill", wanted)
	save("PUT", "/"+id+"/enabled", object{"enabled": true})
	list := a.use("create_tasks", object{"controller_id": chat, "title": "Dengan skill", "idempotency_key": "s2", "tasks": []object{{"key": "x", "title": "Dengan skill", "instructions": "tugas skill", "server_id": server,
		"working_directory": "/home/jentera", "account_id": codex, "account_reason": "uji", "model": "gpt-uji", "skills": []string{"periksa"}}}})["task_list_id"].(string)
	admin.taskIs(list, "Dengan skill", "review")
	if got := admin.tasks(list)["Dengan skill"]["skills"].([]any); len(got) != 1 || got[0] != "periksa" {
		t.Errorf("the skills of the task = %v", got)
	}
	// Other tests expect that no list is left open.
	admin.ok("POST", "/v1/task-lists/"+list+"/cancel", nil)
}

// tasks returns the tasks of a list by title.
func (b *browser) tasks(list string) map[string]object {
	byTitle := map[string]object{}
	for _, x := range b.ok("GET", "/v1/task-lists/"+list, nil).object(b.t)["tasks"].([]any) {
		byTitle[x.(object)["title"].(string)] = x.(object)
	}
	return byTitle
}

func (b *browser) taskIs(list, title, status string) object {
	b.t.Helper()
	var found object
	for end := time.Now().Add(40 * time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		if found = b.tasks(list)[title]; found["status"] == status {
			return found
		}
	}
	b.t.Fatalf("not within 40s: %s %s, the task is %v", title, status, found)
	return nil
}

func TestMCPTasks(t *testing.T) {
	admin, server := open(t, "admin"), aiMachine(t)
	claude, codex := ready(t, admin, server, "claude"), ready(t, admin, server, "codex")
	a := connect(t, "admin", "Tugas", fullAccess)
	chat := a.use("register_controller", object{"label": "Pembagi tugas", "project_name": "Toko", "purpose": "Menguji"})["controller_id"].(string)
	if out, err := world.Machine("rm -rf /tmp/kerja; mkdir -p /tmp/kerja/a /tmp/kerja/b; chown -R jentera: /tmp/kerja"); err != nil {
		t.Fatal(out)
	}
	// The references that a user writes reach the chat, and below also its agents.
	for _, one := range admin.ok("GET", "/v1/projects", nil).list(t) {
		if slices.ContainsFunc(one["chats"].([]any), func(c any) bool { return c.(object)["id"] == chat }) {
			path := "/v1/projects/" + one["id"].(string)
			admin.refused(400, "validation_error", "PATCH", path, object{"references": []object{{"name": "Repo", "url": "git@github.com:uji/toko.git"}}})
			admin.ok("PATCH", path, object{"references": []object{{"name": "Repo toko", "url": "https://github.com/uji/toko"}}})
		}
	}
	if got := fmt.Sprint(a.use("get_controller", object{"controller_id": chat})["project_references"]); got != "[map[name:Repo toko url:https://github.com/uji/toko]]" {
		t.Errorf("references of the chat = %s", got)
	}
	one := func(title, account, folder, instructions, check string, after ...string) object {
		model := map[string]string{claude: "sonnet", codex: "gpt-uji"}[account]
		return object{"key": title, "title": title, "account_id": account, "model": model, "server_id": server, "working_directory": folder, "instructions": instructions, "check_command": check, "depends_on": after}
	}
	create := func(key string, tasks ...object) object {
		return object{"controller_id": chat, "title": "Uji " + key, "idempotency_key": key, "tasks": tasks}
	}
	bad := one("x", claude, "/tmp", "x", "")
	delete(bad, "model")
	a.fails("choice_missing", "create_tasks", create("pilih", bad))
	a.fails("validation_error", "create_tasks", create("urut", one("x", claude, "/tmp", "x", "", "y"), one("y", codex, "/tmp", "x", "")))

	// Two at once, and one that waits for both. It starts without the AI.
	in := create("satu", one("api", claude, "/tmp/kerja/a", "TULIS api", "test -f hasil.txt"), one("web", codex, "/tmp/kerja/b", "TULIS web", "test -f hasil.txt"),
		one("gabung", claude, "/tmp/kerja", "gabungkan", "ls a/hasil.txt b/hasil.txt; sleep 1", "api", "web"))
	made := a.use("create_tasks", in)
	list := made["task_list_id"].(string)
	if again := a.use("create_tasks", in)["task_list_id"]; again != list {
		t.Errorf("a repeated call made %v", again)
	}
	if w := admin.tasks(list)["gabung"]; w["status"] != "queued" || w["waiting_for"] != "tasks" {
		t.Errorf("the last task = %v", w)
	}
	revision, changes := made["revision"], 0
	for end := time.Now().Add(60 * time.Second); ; changes++ {
		o := a.use("wait_for_tasks", object{"task_list_id": list, "revision": revision, "seconds": 10})
		revision = o["revision"]
		if o["status"] == "done" {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("the tasks never ended: %v", o)
		}
	}
	last := admin.tasks(list)["gabung"]
	var doing []object
	eventually(t, "the end of the activity", 10*time.Second, func() bool { // with the session, which ends after the task
		doing = admin.ok("GET", "/v1/activities?task_id="+last["id"].(string), nil).list(t)
		return len(doing) != 1 || doing[0]["ended_at"] != nil
	})
	if len(doing) != 1 || doing[0]["purpose"] != "gabung" || doing[0]["parent"].(object)["name"] != "Menguji" {
		t.Errorf("activities of the last task = %v", doing)
	}
	if ran := admin.ok("GET", "/v1/audit?action=command.run&activity_id="+doing[0]["id"].(string), nil).list(t); len(ran) != 1 {
		t.Errorf("the check is recorded as %v", ran)
	}
	if check := last["check"].(object); last["status"] != "done" || check["exit_code"] != 0.0 || !strings.Contains(check["output"].(string), "b/hasil.txt") || !strings.HasPrefix(last["summary"].(string), "Selesai: gabungkan") || last["usage"] == nil {
		t.Errorf("the last task = %v", last)
	}
	// What an agent lists is kept, and the agent of the next task is told.
	wrote := a.use("get_task", object{"task_id": admin.tasks(list)["web"]["id"]})["results"].([]any)
	if len(wrote) != 2 || wrote[0].(object)["kind"] != "file" || wrote[0].(object)["text"] != "/tmp/kerja/b/hasil.txt isi uji" || len(last["results"].([]any)) != 0 {
		t.Errorf("results = %v, and of the last task %v", wrote, last["results"])
	}
	for _, folder := range []string{"a", "b"} {
		if !strings.Contains(last["summary"].(string), "folder /tmp/kerja/"+folder+"- file: /tmp/kerja/"+folder+"/hasil.txt isi uji- test: ") {
			t.Errorf("the last task was not told of %s: %v", folder, last["summary"])
		}
	}
	if o := a.use("wait_for_tasks", object{"task_list_id": list, "revision": revision, "seconds": 1}); o["changed"] != false || o["tasks"] != nil {
		t.Errorf("without a change: %v", o)
	}
	if changes < 3 {
		t.Errorf("only %d changes were told", changes)
	}
	attempts := a.use("get_task", object{"task_id": last["id"]})["attempts"].([]any)
	if len(attempts) != 1 || attempts[0].(object)["model_used"] != "claude-uji" {
		t.Errorf("attempts = %v", attempts)
	}

	if told := startOf(t, "TULIS web"); !strings.Contains(told, `'developer_instructions="Aturan orang\n\nYou are a worker`) {
		t.Errorf("Codex was not told its role besides what the person wrote: %s", told)
	}
	for _, task := range []string{"TULIS api", "TULIS web"} { // Claude Code and Codex
		if told := startOf(t, task); !strings.Contains(told, "- Repo toko: https://github.com/uji/toko") {
			t.Errorf("the agent of %s was not told the references: %s", task, told)
		}
	}

	// A failed check stops what waits for it. Without a command somebody has to look.
	in = create("dua", one("gagal", claude, "/tmp/kerja/a", "salah", "echo rusak; exit 3"), one("lihat", codex, "/tmp/kerja/b", "biasa", ""), one("akhir", claude, "", "akhir", "test \"$PWD\" = /home/jentera/projects/toko", "gagal", "lihat"))
	list = a.use("create_tasks", in)["task_list_id"].(string)
	failed := admin.taskIs(list, "gagal", "failed")
	if failed["check"].(object)["exit_code"] != 3.0 || !strings.Contains(failed["error"].(string), "kode 3") {
		t.Errorf("failed = %v", failed)
	}
	look := admin.taskIs(list, "lihat", "review")
	a.use("record_task_update", object{"controller_id": chat, "task_id": look["id"], "passed": true, "links": []string{"https://contoh.id/pr/1"}})
	if w := admin.taskIs(list, "akhir", "queued"); w["waiting_for"] != "tasks" {
		t.Errorf("the last task = %v", w)
	}
	for range 2 {
		a.use("retry_task", object{"controller_id": chat, "task_id": failed["id"], "note": "perbaiki"})
		admin.taskIs(list, "gagal", "failed")
	}
	a.fails("too_many_retries", "retry_task", object{"controller_id": chat, "task_id": failed["id"]})
	if again := admin.taskIs(list, "gagal", "failed"); again["attempt"] != 3.0 || !strings.HasPrefix(again["summary"].(string), "Selesai: perbaiki") {
		t.Errorf("after two retries: %v", again)
	}
	admin.ok("POST", "/v1/tasks/"+failed["id"].(string)+"/review", object{"passed": true})
	admin.taskIs(list, "akhir", "done")

	// A question waits for a person, and a lost login for a new one.
	in = create("tiga", one("tanya", claude, "/tmp/kerja/a", "TANYA", "true"), one("keluar", codex, "/tmp/kerja/b", "LOGOUT", "true"))
	list = a.use("create_tasks", in)["task_list_id"].(string)
	asks := admin.taskIs(list, "tanya", "waiting_input")
	out := admin.taskIs(list, "keluar", "waiting_login")
	x := admin.terminal(asks["session"].(object)["id"].(string), "")
	x.types("")
	a.use("send_keys", object{"controller_id": chat, "session_id": asks["session"].(object)["id"], "keys": []string{"y", "Enter"}})
	admin.taskIs(list, "tanya", "done")
	if end := loginOn(admin, codex, server, "", true); end["status"] != "succeeded" {
		t.Fatalf("login = %v", end)
	}
	if again := admin.taskIs(list, "keluar", "done"); again["attempt"] != 1.0 || again["session"].(object)["id"] == out["session"].(object)["id"] {
		t.Errorf("after the login: %v", again)
	}

	// So does a failed task that is tried again: its last agent is no news.
	list = a.use("create_tasks", create("ulang", one("salin", codex, "/tmp/kerja/b", "biasa", "test -f siap")))["task_list_id"].(string)
	id := admin.taskIs(list, "salin", "failed")["id"].(string)
	eventually(t, "the end of the terminal", 10*time.Second, func() bool { return len(account(admin, codex)["active"].([]any)) == 0 })
	admin.ok("POST", "/v1/ai/accounts/"+codex+"/logout", object{"server_id": server})
	admin.ok("POST", "/v1/tasks/"+id+"/retry", object{})
	admin.taskIs(list, "salin", "waiting_login")
	for range 3 { // each is a reason to look at the tasks
		admin.ok("POST", "/v1/ai/accounts/"+codex+"/check", nil)
		time.Sleep(500 * time.Millisecond)
	}
	if still := admin.tasks(list)["salin"]; still["status"] != "waiting_login" {
		t.Errorf("before the login: %v", still)
	}
	if out, err := world.Machine("touch /tmp/kerja/b/siap"); err != nil {
		t.Fatal(out)
	}
	if end := loginOn(admin, codex, server, "", true); end["status"] != "succeeded" {
		t.Fatalf("login = %v", end)
	}
	if again := admin.taskIs(list, "salin", "done"); again["attempt"] != 2.0 {
		t.Errorf("tried again after the login: %v", again)
	}

	// The emergency stop and people pause a list, and only people go on with it.
	in = create("empat", one("lama", claude, "/tmp/kerja/a", "LAMA", "true"), one("sesudah", claude, "/tmp/kerja/a", "biasa", "true"))
	list = a.use("create_tasks", in)["task_list_id"].(string)
	admin.taskIs(list, "lama", "running")
	eventually(t, "the wait for the account", 10*time.Second, func() bool { return admin.tasks(list)["sesudah"]["waiting_for"] == "account" })
	admin.ok("POST", "/v1/emergency/stop", nil)
	eventually(t, "the stop", 10*time.Second, func() bool { return admin.tasks(list)["sesudah"]["waiting_for"] == "stopped" })
	admin.ok("POST", "/v1/emergency/resume", nil)
	eventually(t, "the pause", 10*time.Second, func() bool { return admin.tasks(list)["sesudah"]["waiting_for"] == "paused" })
	a.fails("paused_by_user", "pause_tasks", object{"controller_id": chat, "task_list_id": list, "resume": true})
	admin.ok("POST", "/v1/task-lists/"+list+"/resume", nil)
	admin.ok("POST", "/v1/tasks/"+admin.tasks(list)["lama"]["id"].(string)+"/cancel", nil)
	admin.taskIs(list, "sesudah", "done")

	// Another connection sees nothing of it before the user allows that.
	b := connect(t, "admin", "Tetangga", fullAccess)
	b.fails("not_allowed", "wait_for_tasks", object{"task_list_id": list})
	b.fails("not_allowed", "get_task", object{"task_id": failed["id"]})
	chatB := b.use("register_controller", object{"label": "Lain", "purpose": "Menguji"})["controller_id"].(string)
	asked := b.use("request_access", object{"controller_id": chatB, "kind": "task_list", "id": list, "reason": "melanjutkan"})
	admin.ok("POST", "/v1/access-requests/"+asked["id"].(string)+"/approve", nil)
	b.use("wait_for_tasks", object{"task_list_id": list})
	b.fails("other_connection", "cancel_tasks", object{"controller_id": chatB, "task_list_id": list})

	// A connection that is ended starts nothing any more.
	in = create("lima", one("jalan", claude, "/tmp/kerja/a", "LAMA", "true"), one("antre", claude, "/tmp/kerja/a", "biasa", "true"))
	list = a.use("create_tasks", in)["task_list_id"].(string)
	admin.taskIs(list, "jalan", "running")
	eventually(t, "the terminal of the task", 20*time.Second, func() bool { return admin.tasks(list)["jalan"]["session"] != nil })
	admin.ok("DELETE", "/v1/connections/"+a.connection, nil)
	if l := admin.ok("GET", "/v1/task-lists/"+list, nil).object(t); l["status"] != "paused" {
		t.Errorf("the list of an ended connection is %v", l["status"])
	}
	admin.ok("POST", "/v1/task-lists/"+list+"/cancel", nil)
	if l := admin.ok("GET", "/v1/task-lists?active=true", nil).list(t); len(l) != 0 {
		t.Errorf("open lists = %v", l)
	}
}
