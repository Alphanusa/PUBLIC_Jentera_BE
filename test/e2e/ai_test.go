//go:build e2e

package e2e

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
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
		return clis["clis"].([]any)[0].(object)["installed"] != nil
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
		admin.ok("POST", "/v1/ai/accounts/"+ids[provider]+"/check", nil)
	}
	if l := account(admin, ids["claude"])["limits"].(object)["five_hour"].(object); l["used_percent"] != 81.5 {
		t.Errorf("limits = %v", l)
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

// ready returns the account of a provider, logged in on the test server.
func ready(t *testing.T, admin *browser, server, provider string) string {
	t.Helper()
	for _, a := range admin.ok("GET", "/v1/ai/accounts", nil).list(t) {
		if a["provider"] != provider || a["kind"] == "builtin" {
			continue
		}
		id := a["id"].(string)
		admin.ok("PATCH", "/v1/ai/accounts/"+id, object{"models": []object{}, "max_sessions": 1})
		if a["servers"].([]any)[0].(object)["status"] != "logged_in" {
			if end := loginOn(admin, id, server, "benar", true); end["status"] != "done" {
				t.Fatalf("login = %v", end)
			}
		}
		return id
	}
	t.Fatal("no account of " + provider)
	return ""
}

func TestMCPAgents(t *testing.T) {
	admin, server := open(t, "admin"), aiMachine(t)
	claude, codex := ready(t, admin, server, "claude"), ready(t, admin, server, "codex")
	a := connect(t, "admin", "Agent", object{"all_servers": true, "account_ids": []string{claude}, "capabilities": []string{"terminal", "agent"}})
	chat := a.use("register_controller", object{"label": "Pemimpin agent"})["controller_id"].(string)

	accounts := a.use("list_ai_accounts", nil)["accounts"].([]any)
	if len(accounts) != 1 || accounts[0].(object)["id"] != claude || accounts[0].(object)["email"] != nil || accounts[0].(object)["limits"].(object)["five_hour"] == nil {
		t.Errorf("accounts = %v", accounts)
	}
	if on := a.use("get_server", object{"server_id": server})["agents"].(object); len(on["accounts_by_priority"].([]any)) != 1 || len(on["programs"].([]any)) != 2 {
		t.Errorf("agents of the server = %v", on)
	}
	if models := a.use("list_models", object{"account_id": claude})["models"].([]any); len(models) == 0 {
		t.Error("no models")
	}
	start := object{"controller_id": chat, "server_id": server, "account_id": claude, "working_directory": "/tmp", "prompt": "satu\ndua", "purpose": "uji", "idempotency_key": "a1"}
	id := a.use("start_agent", start)["session_id"].(string)
	if again := a.use("start_agent", start)["session_id"]; again != id {
		t.Errorf("a repeated call started %v", again)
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
	start["idempotency_key"] = "a2"
	a.fails("account_full", "start_agent", start)
	start["idempotency_key"], start["account_id"] = "a3", codex
	a.fails("account_not_allowed", "start_agent", start)

	prompt := func(text string) object {
		return object{"controller_id": chat, "session_id": id, "prompt": text, "purpose": "lanjut"}
	}
	if o := a.use("send_agent_prompt", prompt("tiga")); o["state"] != "working" {
		t.Errorf("after a prompt: %v", o)
	}
	if o := status("idle"); o["last_message"] != "Selesai: tiga" {
		t.Errorf("status = %v", o)
	}
	// The question of an agent is not answered by accident.
	a.use("send_agent_prompt", prompt("TANYA"))
	status("waiting_input")
	a.fails("agent_asks", "send_agent_prompt", prompt("ya"))
	a.use("send_keys", object{"controller_id": chat, "session_id": id, "keys": []string{"y", "Enter"}})
	status("idle")

	link := a.use("request_login", object{"controller_id": chat, "account_id": claude, "server_id": server})
	if !strings.HasPrefix(link["url"].(string), base+"/akun-ai/login?account="+claude) {
		t.Errorf("login = %v", link)
	}
	a.use("close_session", object{"controller_id": chat, "session_id": id})
	plain := a.use("open_session", object{"controller_id": chat, "server_id": server, "idempotency_key": "p"})["session_id"].(string)
	a.fails("no_agent", "get_agent_status", object{"session_id": plain})
	a.use("close_session", object{"controller_id": chat, "session_id": plain})
}
