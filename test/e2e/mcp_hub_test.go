//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// TestMCPHub gives an MCP server that a user added once to a leading chat and to its agents,
// which call it on their own.
func TestMCPHub(t *testing.T) {
	const key = "kunci-uji-rahasia"
	design := mcp.NewServer(&mcp.Implementation{Name: "desain", Version: "1"}, nil)
	calls := make(chan string, 20)
	for name, reads := range map[string]bool{"read_shape": true, "edit_shape": false} {
		design.AddTool(&mcp.Tool{Name: name, Description: "Uji", InputSchema: json.RawMessage(`{"type":"object","properties":{"text":{"type":"string"}}}`), Annotations: &mcp.ToolAnnotations{ReadOnlyHint: reads}},
			func(_ context.Context, r *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				calls <- name + string(r.Params.Arguments)
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: `{"did":"` + name + `"}`}}}, nil
			})
	}
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return design }, nil)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Kunci") != key {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	defer upstream.CloseClientConnections()
	did := func(want string) {
		t.Helper()
		select {
		case got := <-calls:
			if got != want {
				t.Errorf("the server was asked for %s, want %s", got, want)
			}
		case <-time.After(20 * time.Second):
			t.Fatalf("the server was never asked for %s", want)
		}
	}

	admin, server := open(t, "admin"), aiMachine(t)
	hub := admin.ok("POST", "/v1/mcps", object{"name": "Desain", "url": upstream.URL + "/mcp", "header": "X-Kunci", "key": key}).object(t)
	id := hub["id"].(string)
	if hub["status"] != "ready" || len(hub["tools"].([]any)) != 2 || hub["auth"] != "header" {
		t.Fatalf("mcp = %v", hub)
	}
	defer admin.ok("DELETE", "/v1/mcps/"+id, nil)
	if raw := string(must(json.Marshal([]any{hub, admin.ok("GET", "/v1/audit?size=20", nil).list(t)}))); strings.Contains(raw, key) {
		t.Error("the key can be read")
	}
	open(t, "operator").refused(403, "forbidden", "GET", "/v1/mcps/"+id, nil)

	claude, codex := ready(t, admin, server, "claude"), ready(t, admin, server, "codex")
	a := connect(t, "admin", "Desainer", object{"all_servers": true, "all_accounts": true, "mcp_ids": []string{id}, "capabilities": []string{"terminal", "agent"}})
	chat := a.use("register_controller", object{"label": "Desain", "purpose": "Desain halaman login"})["controller_id"].(string)
	if list := a.use("list_mcps", nil)["mcps"].([]any); len(list) != 1 || list[0].(object)["mcp_id"] != id {
		t.Errorf("mcps = %v", list)
	}
	if tools := a.use("get_mcp_tools", object{"mcp_id": id, "tools": []string{"edit_shape"}})["tools"].([]any); len(tools) != 1 || tools[0].(object)["asks_user"] != true {
		t.Errorf("tools = %v", tools)
	}
	if got := a.use("use_mcp_tool", object{"controller_id": chat, "mcp_id": id, "tool": "read_shape", "arguments": object{"text": "satu"}, "step": "Lihat dulu"}); got["did"] != "read_shape" {
		t.Errorf("answer = %v", got)
	}
	did(`read_shape{"text":"satu"}`)

	asked := func() object {
		t.Helper()
		var found object
		eventually(t, "the question", 20*time.Second, func() bool {
			for _, r := range admin.ok("GET", "/v1/access-requests", nil).list(t) {
				if r["kind"] == "mcp_call" && r["status"] == "pending" {
					found = r
				}
			}
			return found != nil
		})
		return found
	}
	for provider, account := range map[string]string{"claude": claude, "codex": codex} {
		session := a.use("start_agent", object{"controller_id": chat, "server_id": server, "account_id": account, "model": map[string]string{"claude": "sonnet", "codex": "gpt-uji"}[provider], "working_directory": "/tmp", "mcps": []string{id}, "purpose": "Bikin halaman login",
			"prompt": `MCP {"name":"read_shape","arguments":{"text":"` + provider + `","jentera_step":"Baca navbar"}}`, "idempotency_key": provider})["session_id"].(string)
		did(`read_shape{"text":"` + provider + `"}`)
		admin.runState(session, "idle")

		// The first change waits for the user, longer than one answer of the API may take.
		a.use("send_agent_prompt", object{"controller_id": chat, "session_id": session, "prompt": `MCP {"name":"edit_shape","arguments":{"text":"` + provider + `","jentera_step":"Bikin navbar"}}`, "purpose": "lanjut"})
		r := asked()
		if r["mcp"].(object)["id"] != id || r["tool"] != "edit_shape" || r["arguments"] != `{"text":"`+provider+`"}` || r["step"].(string) != "Bikin navbar" {
			t.Errorf("request = %v", r)
		}
		time.Sleep(3 * time.Second)
		if len(calls) > 0 {
			t.Error("it did not wait")
		}
		admin.ok("POST", "/v1/access-requests/"+r["id"].(string)+"/approve", nil)
		did(`edit_shape{"text":"` + provider + `"}`)
		admin.terminal(session, "").shows(`Jawaban: {\"did\":\"edit_shape\"}`)
		admin.runState(session, "idle")

		doing := admin.ok("GET", "/v1/activities?session_id="+session, nil).list(t)
		if len(doing) != 1 || doing[0]["parent"].(object)["name"] != "Desain halaman login" {
			t.Fatalf("activities = %v", doing)
		}
		detail := admin.ok("GET", "/v1/activities/"+doing[0]["id"].(string), nil).object(t)
		if steps := string(must(json.Marshal(detail["steps"]))); !strings.Contains(steps, "Baca navbar") || !strings.Contains(steps, "Bikin navbar") {
			t.Errorf("steps = %s", steps)
		}
		a.use("close_session", object{"controller_id": chat, "session_id": session})
	}

	// An app without the server cannot use it, and an agent gets only what the chat names.
	other := connect(t, "admin", "Tanpa MCP", fullAccess)
	otherChat := other.use("register_controller", object{"label": "Lain", "purpose": "Menguji"})["controller_id"].(string)
	other.fails("mcp_not_allowed", "use_mcp_tool", object{"controller_id": otherChat, "mcp_id": id, "tool": "read_shape"})
	other.fails("mcp_not_allowed", "start_agent", object{"controller_id": otherChat, "server_id": server, "account_id": claude, "model": "sonnet", "mcps": []string{id}, "prompt": "halo", "purpose": "uji", "idempotency_key": "x"})
}
