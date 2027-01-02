//go:build e2e

package e2e

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alphanusa/public_jentera_be/core"
)

// rpc sends one JSON-RPC message as an app does that speaks a version of MCP, and returns
// its result or its error.
func (a *app) rpc(version, method string, params object) (result, failure object) {
	a.t.Helper()
	if params == nil {
		params = object{}
	}
	req, _ := http.NewRequest("POST", base+"/mcp", nil)
	req.Header.Set("Mcp-Protocol-Version", version)
	if version == claudeSpeaks {
		req.Header.Set("Mcp-Method", method)
		if name, ok := params["name"].(string); ok {
			req.Header.Set("Mcp-Name", name)
		}
		params["_meta"] = object{"io.modelcontextprotocol/protocolVersion": version, "io.modelcontextprotocol/clientInfo": object{"name": "claude-code", "version": "2"},
			"io.modelcontextprotocol/clientCapabilities": object{"extensions": object{"io.modelcontextprotocol/tasks": object{}}}}
	}
	req.Body = io.NopCloser(bytes.NewReader(must(json.Marshal(object{"jsonrpc": "2.0", "id": 1, "method": method, "params": params}))))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	res, err := (&http.Client{Transport: bearer{a}}).Do(req)
	if err != nil {
		a.t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	raw := must(io.ReadAll(res.Body))
	if _, data, found := bytes.Cut(raw, []byte("data: ")); found {
		raw = data
	}
	var message struct{ Result, Error object }
	if err := json.Unmarshal(raw, &message); err != nil || message.Result == nil && message.Error == nil {
		a.t.Fatalf("%s: %s %s", method, res.Status, raw)
	}
	return message.Result, message.Error
}

const (
	chatGPTSpeaks = "2025-03-26"
	claudeSpeaks  = "2026-07-28"
)

// listener is the address where ChatGPT wants to hear of events.
func listener(t *testing.T, secret string) (address string, events chan object) {
	events = make(chan object, 20)
	key := must(base64.StdEncoding.DecodeString(strings.TrimPrefix(secret, "whsec_")))
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mac := hmac.New(sha256.New, key)
		mac.Write([]byte(r.Header.Get("webhook-id") + "." + r.Header.Get("webhook-timestamp") + "." + string(body)))
		if r.Header.Get("webhook-signature") != "v1,"+base64.StdEncoding.EncodeToString(mac.Sum(nil)) || r.Header.Get("X-MCP-Subscription-Id") == "" {
			t.Errorf("headers = %v", r.Header)
		}
		var message object
		_ = json.Unmarshal(body, &message)
		if message["type"] == "verification" {
			_ = json.NewEncoder(w).Encode(object{"challenge": message["challenge"]})
			return
		}
		events <- message
	}))
	t.Cleanup(s.Close)
	return s.URL, events
}

// told returns the next event.
func told(t *testing.T, events chan object) object {
	t.Helper()
	select {
	case e := <-events:
		return e["data"].(object)
	case <-time.After(40 * time.Second):
		t.Fatal("no event came")
	}
	return nil
}

// notices returns the notifications that the desktop app of b would show.
func (b *browser) notices() chan object {
	conn, _, err := b.dial("/v1/events")
	if err != nil {
		b.t.Fatal(err)
	}
	b.t.Cleanup(func() { _ = conn.Close() })
	notices, listening := make(chan object, 100), make(chan struct{})
	go func() {
		for {
			var e object
			if conn.ReadJSON(&e) != nil {
				return
			}
			switch e["type"] {
			case "ready":
				close(listening)
			case "notification":
				notices <- e
			}
		}
	}()
	<-listening
	return notices
}

// TestMCPWake has a chat of ChatGPT and one of Claude that go on when their work is ready.
func TestMCPWake(t *testing.T) {
	admin, server := open(t, "admin"), aiMachine(t)
	claude, codex := ready(t, admin, server, "claude"), ready(t, admin, server, "codex")
	if out, err := world.Machine("rm -rf /tmp/bangun; mkdir -p /tmp/bangun/a /tmp/bangun/b; chown -R jentera: /tmp/bangun"); err != nil {
		t.Fatal(out)
	}
	a, other := connect(t, "admin", "Bangun", fullAccess), connect(t, "admin", "Bukan dia", fullAccess)
	register := func(label string) string {
		return a.use("register_controller", object{"label": label, "purpose": "Menguji"})["controller_id"].(string)
	}
	start := func(chat, account, prompt, folder string) string {
		model := map[string]string{claude: "sonnet", codex: "gpt-uji"}[account]
		return a.use("start_agent", object{"controller_id": chat, "server_id": server, "account_id": account, "model": model, "prompt": prompt, "purpose": "uji",
			"working_directory": folder, "idempotency_key": core.RandomToken()})["session_id"].(string)
	}
	task := func(title, account, folder, instructions, check string) object {
		model := map[string]string{claude: "sonnet", codex: "gpt-uji"}[account]
		return object{"key": title, "title": title, "account_id": account, "model": model, "server_id": server, "working_directory": folder, "instructions": instructions, "check_command": check}
	}

	// ---- ChatGPT, with MCP Events
	chat := register("Obrolan ChatGPT")
	hello, _ := a.rpc(chatGPTSpeaks, "initialize", object{"protocolVersion": chatGPTSpeaks, "capabilities": object{}, "clientInfo": object{"name": "openai-mcp", "version": "1"}})
	if hello["protocolVersion"] != chatGPTSpeaks || hello["capabilities"].(object)["events"] == nil || hello["capabilities"].(object)["tools"] == nil {
		t.Errorf("initialize = %v", hello)
	}
	list, _ := a.rpc(chatGPTSpeaks, "events/list", nil)
	if e := list["events"].([]any); len(e) != 1 || e[0].(object)["name"] != "work.ready" || e[0].(object)["inputSchema"] == nil || e[0].(object)["payloadSchema"] == nil {
		t.Errorf("events = %v", list)
	}
	secret := "whsec_" + base64.StdEncoding.EncodeToString([]byte(core.RandomToken()))
	address, events := listener(t, secret)
	params := func(chat string) object {
		return object{"name": "work.ready", "arguments": object{"controller_id": chat}, "delivery": object{"mode": "webhook", "url": address, "secret": secret}, "cursor": nil}
	}
	if _, failure := other.rpc(chatGPTSpeaks, "events/subscribe", params(chat)); failure["code"] != -32024.0 {
		t.Errorf("another connection: %v", failure)
	}
	wrong := params(chat)
	wrong["delivery"] = object{"mode": "webhook", "url": base + "/healthz", "secret": secret}
	if _, failure := a.rpc(chatGPTSpeaks, "events/subscribe", wrong); failure["code"] != -32015.0 || failure["data"].(object)["reason"] == nil {
		t.Errorf("an address that does not want it: %v", failure)
	}
	sub, failure := a.rpc(chatGPTSpeaks, "events/subscribe", params(chat))
	if failure != nil || sub["id"] == nil || sub["truncated"] != false {
		t.Fatalf("subscribe = %v %v", sub, failure)
	}
	if until, err := time.Parse(time.RFC3339, sub["refreshBefore"].(string)); err != nil || time.Until(until) < 23*time.Hour {
		t.Errorf("it lasts until %v", sub["refreshBefore"])
	}
	forever := params(chat)
	forever["ttlMs"] = nil
	if again, failure := a.rpc(chatGPTSpeaks, "events/subscribe", forever); again["id"] != sub["id"] || again["refreshBefore"] != nil {
		t.Errorf("without an end: %v %v", again, failure)
	}

	hears, viewerHears := admin.notices(), open(t, "pengamat").notices()
	session := start(chat, claude, "satu STATUS", "/tmp/bangun/a")
	if d := told(t, events); d["controller_id"] != chat || d["about"] != "agent" || d["session_id"] != session || d["status"] != "idle" {
		t.Errorf("the event says %v", d)
	}
	one := a.use("wait_for_work", object{"controller_id": chat})
	const off = "subscription of this chat to work.ready is off"
	if w := one["ready"].([]any); len(w) != 1 || w[0].(object)["session_id"] != session || one["still_running"] != 0.0 || strings.Contains(one["what_next"].(string), off) {
		t.Errorf("the work is %v", one)
	}
	// The answer may have been lost on the way, so a chat that did nothing else gets it once more.
	if again := a.use("wait_for_work", object{"controller_id": chat})["ready"].([]any); len(again) != 1 || again[0].(object)["told_before"] != true {
		t.Errorf("after an answer that may be lost: %v", again)
	}
	if third := a.use("wait_for_work", object{"controller_id": chat}); len(third["ready"].([]any)) != 0 {
		t.Errorf("told a third time: %v", third)
	}
	// The person hears of it once in the desktop app too, and nobody else does.
	if n := told(t, hears); n["type"] != "agent_done" || n["title"] != "Agent selesai" || n["path"] != "/sesi/"+session {
		t.Errorf("the notification is %v", n)
	}
	time.Sleep(6 * time.Second) // the status line came again meanwhile
	a.use("send_agent_prompt", object{"controller_id": chat, "session_id": session, "prompt": "TANYA", "purpose": "uji"})
	if n := told(t, hears); n["type"] != "agent_waiting" {
		t.Errorf("after the end of a turn came %v", n)
	}
	if len(viewerHears) != 0 {
		t.Errorf("another user heard %v", <-viewerHears)
	}
	if d := told(t, events); d["status"] != "waiting_input" || d["session_id"] != session {
		t.Errorf("a question is told as %v", d)
	}
	a.use("close_session", object{"controller_id": chat, "session_id": session})

	// Two tasks: one that somebody has to look at, and then the end of all.
	ready(t, admin, server, "claude")
	made := a.use("create_tasks", object{"controller_id": chat, "title": "Bangun", "idempotency_key": "bangun", "tasks": []object{
		task("periksa", claude, "/tmp/bangun/a", "biasa", "true"), task("lihat", codex, "/tmp/bangun/b", "biasa", "")}})["task_list_id"]
	look := told(t, events)
	if look["about"] != "task" || look["status"] != "review" || look["title"] != "lihat" || look["task_list_id"] != made {
		t.Errorf("a task to look at is told as %v", look)
	}
	admin.taskIs(made.(string), "periksa", "done")
	admin.ok("POST", "/v1/tasks/"+look["task_id"].(string)+"/review", object{"passed": true})
	if d := told(t, events); d["about"] != "task_list" || d["status"] != "done" || d["task_list_id"] != made {
		t.Errorf("the end of the list is told as %v", d)
	}
	if w := a.use("wait_for_work", object{"controller_id": chat})["ready"].([]any); len(w) != 1 || w[0].(object)["about"] != "task_list" {
		t.Errorf("after the list: %v", w) // that the task had to be looked at is over
	}
	// One that cannot even start.
	ready(t, admin, server, "claude")
	a.use("create_tasks", object{"controller_id": chat, "title": "Tanpa folder", "tasks": []object{task("hilang", claude, "/tmp/bangun/tidak-ada", "biasa", "true")}})
	if d := told(t, events); d["about"] != "task" || d["status"] != "failed" || d["title"] != "hilang" {
		t.Errorf("a task that did not start is told as %v", d)
	}
	for range 2 { // ending it twice is fine
		if _, failure := a.rpc(chatGPTSpeaks, "events/unsubscribe", params(chat)); failure != nil {
			t.Errorf("unsubscribe: %v", failure)
		}
	}
	if w := a.use("wait_for_work", object{"controller_id": chat}); !strings.Contains(w["what_next"].(string), off) {
		t.Errorf("without its subscription the chat hears %v", w["what_next"])
	}

	// ---- Claude, with MCP Tasks
	chat = register("Obrolan Claude")
	found, _ := a.rpc(claudeSpeaks, "server/discover", nil)
	if can := found["capabilities"].(object); can["extensions"].(object)["io.modelcontextprotocol/tasks"] == nil || can["events"] == nil || found["resultType"] != "complete" {
		t.Errorf("discover = %v", found)
	}
	wait := func() object {
		t.Helper()
		result, failure := a.rpc(claudeSpeaks, "tools/call", object{"name": "wait_for_work", "arguments": object{"controller_id": chat}})
		if failure != nil {
			t.Fatal(failure)
		}
		return result
	}
	if r := wait(); r["resultType"] != "complete" || r["structuredContent"] == nil && r["content"] == nil {
		t.Errorf("without work: %v", r) // no task when the answer is known
	}
	ready(t, admin, server, "claude")
	session = start(chat, claude, "LAMA", "/tmp/bangun/a")
	handed := wait()
	if handed["resultType"] != "task" || handed["status"] != "working" || handed["pollIntervalMs"] != 10000.0 {
		t.Fatalf("the wait is %v", handed)
	}
	poll := func(by *app) (object, object) {
		return by.rpc(claudeSpeaks, "tasks/get", object{"taskId": handed["taskId"]})
	}
	if s, failure := poll(a); s["status"] != "working" || s["createdAt"] != handed["createdAt"] {
		t.Errorf("while it works: %v %v", s, failure)
	}
	if _, failure := poll(other); failure["code"] != -32602.0 {
		t.Errorf("another connection reads the wait: %v", failure)
	}
	admin.ok("POST", "/v1/emergency/stop", nil)
	if s, failure := poll(a); s["status"] != "working" {
		t.Errorf("while all AI is stopped: %v %v", s, failure)
	}
	admin.ok("POST", "/v1/emergency/resume", nil)
	var end object
	eventually(t, "the end of the wait", 40*time.Second, func() bool {
		end, _ = poll(a)
		return end["status"] != "working"
	})
	result, _ := end["result"].(object)
	if end["status"] != "completed" || result == nil || len(result["structuredContent"].(object)["ready"].([]any)) != 1 {
		t.Errorf("the wait ended as %v", end)
	}
	if again, _ := poll(a); again["status"] != "completed" || len(again["result"].(object)["structuredContent"].(object)["ready"].([]any)) != 1 {
		t.Errorf("a second look: %v", again)
	}
	if _, failure := a.rpc(claudeSpeaks, "tasks/cancel", object{"taskId": handed["taskId"]}); failure != nil {
		t.Errorf("cancel: %v", failure)
	}
	if _, failure := a.rpc(claudeSpeaks, "tasks/get", object{"taskId": "x"}); failure["code"] != -32602.0 {
		t.Errorf("an unknown wait: %v", failure)
	}

	// ---- another chat goes on with the work
	heir := register("Lanjutan")
	ready(t, admin, server, "claude")
	session = start(chat, claude, "TANYA", "/tmp/bangun/a")
	a.fails("validation_error", "request_handover", object{"controller_id": heir})
	if given := a.use("request_handover", object{"controller_id": heir, "from_controller_id": chat}); given["sessions"] != 1.0 {
		t.Errorf("the handover of a chat: %v", given)
	}
	var news []any
	eventually(t, "the question at the new chat", 40*time.Second, func() bool {
		news = a.use("wait_for_work", object{"controller_id": heir})["ready"].([]any)
		return len(news) > 0
	})
	if d := news[0].(object); len(news) != 1 || d["session_id"] != session || d["status"] != "waiting_input" {
		t.Errorf("the new chat hears %v", news)
	}
	if left := a.use("wait_for_work", object{"controller_id": chat}); len(left["ready"].([]any)) != 0 || left["still_running"] != 0.0 {
		t.Errorf("the chat before hears %v", left)
	}
	var notices []struct {
		Chat          struct{ Name string }
		Status, State string
		History       []struct{ Event string }
	}
	if err := json.Unmarshal(admin.ok("GET", "/v1/connections/"+a.connection+"/notices", nil).Data, &notices); err != nil {
		t.Fatal(err)
	}
	if len(notices) < 5 || notices[0].Chat.Name != "Lanjutan" || notices[0].Status != "waiting_input" || notices[0].State != "taken" || len(notices[0].History) == 0 {
		t.Errorf("the history of the notices: %+v", notices)
	}
	open(t, "pengamat").refused(403, "forbidden", "GET", "/v1/connections/"+a.connection+"/notices", nil)
	admin.call("POST", "/v1/sessions/"+session+"/terminate", nil)
	admin.ok("DELETE", "/v1/connections/"+a.connection, nil)
	admin.ok("DELETE", "/v1/connections/"+other.connection, nil)
}
