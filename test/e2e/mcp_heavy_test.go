//go:build e2e

package e2e

import (
	"strings"
	"testing"
	"time"
)

// TestMCPHeavy lets an agent of one project and the commands of two others share a server
// that runs one heavy command at a time.
func TestMCPHeavy(t *testing.T) {
	admin, server := open(t, "admin"), aiMachine(t)
	path, claude := "/v1/servers/"+server, ready(t, admin, server, "claude")
	machine := func(script string) string {
		t.Helper()
		out, err := world.Machine(script)
		if err != nil {
			t.Fatal(out)
		}
		return strings.TrimSpace(out)
	}
	admin.refused(400, "validation_error", "PATCH", path, object{"heavy_limit": 21})
	if on := admin.ok("PATCH", path, object{"heavy_limit": 1}).object(t); on["heavy_limit"] != 1.0 {
		t.Errorf("limit = %v", on["heavy_limit"])
	}
	// occupy is an agent that builds until free is called.
	occupy := func() (free func()) {
		machine("rm -f /tmp/lepas /tmp/mulai")
		machine(`su jentera -c 'cd; export JENTERA_ID=$(ls .jentera/heavy.d | sed -n "s/^limit-//p"); ` +
			`setsid ~/.jentera/heavy sh -c ": > /tmp/mulai; until [ -e /tmp/lepas ]; do sleep 0.1; done" >/dev/null 2>&1 &'`)
		eventually(t, "the build of the agent", 10*time.Second, func() bool { return machine("ls /tmp/mulai 2>/dev/null || true") != "" })
		return func() { machine("touch /tmp/lepas") }
	}
	waiting := func(list, title string) {
		t.Helper()
		defer func() { // says more when it fails
			if t.Failed() {
				t.Log(admin.tasks(list)[title])
			}
		}()
		eventually(t, "the check of "+title+" in the line", 60*time.Second, func() bool {
			x := admin.tasks(list)[title]
			return x["status"] == "checking" && x["waiting_for"] == "heavy"
		})
	}

	a, b := connect(t, "admin", "Toko", fullAccess), connect(t, "admin", "Gudang", fullAccess)
	chatA := a.use("register_controller", object{"label": "Toko", "project_name": "Toko", "purpose": "Menguji"})["controller_id"].(string)
	chatB := b.use("register_controller", object{"label": "Gudang", "project_name": "Gudang", "purpose": "Menguji"})["controller_id"].(string)
	create := func(key string, checks ...string) string {
		tasks := []object{}
		for _, check := range checks {
			tasks = append(tasks, object{"title": check, "account_id": claude, "model": "sonnet", "server_id": server, "instructions": "BERAT " + check, "check_command": check})
		}
		return a.use("create_tasks", object{"controller_id": chatA, "title": key, "tasks": tasks})["task_list_id"].(string)
	}

	free := occupy()
	machine("rm -f /tmp/batal")
	list := create("berat", "touch /tmp/batal", "~/.jentera/heavy echo lolos")
	waiting(list, "touch /tmp/batal")
	waiting(list, "~/.jentera/heavy echo lolos")
	if told := startOf(t, "BERAT touch /tmp/batal"); !strings.Contains(told, "at most 1 heavy commands") || !strings.Contains(told, "BASH_MAX_TIMEOUT_MS") {
		t.Errorf("the agent was not told about the limit: %s", told)
	}
	admin.ok("POST", "/v1/tasks/"+admin.tasks(list)["touch /tmp/batal"]["id"].(string)+"/cancel", nil)

	// The time in the line does not count, and work that is not heavy does not wait.
	if o := b.use("exec_command", object{"controller_id": chatB, "server_id": server, "command": "echo ringan"}); o["stdout"] != "ringan\n" {
		t.Errorf("light work = %v", o)
	}
	build := b.use("exec_command", object{"controller_id": chatB, "server_id": server, "command": "echo jalan", "heavy": true, "timeout_seconds": 1})
	if build["status"] != "queued" {
		t.Errorf("a heavy command beside another = %v", build)
	}
	free()
	if o := b.use("get_command", object{"command_id": build["command_id"], "seconds": 20}); o["status"] != "success" || o["stdout"] != "jalan\n" {
		t.Errorf("after its turn came: %v", o)
	}
	if done := admin.taskIs(list, "~/.jentera/heavy echo lolos", "done"); done["waiting_for"] != nil || done["check"].(object)["output"] != "lolos" {
		t.Errorf("after its turn came: %v", done)
	}
	if out := machine("ls /tmp/batal 2>/dev/null || true"); out != "" {
		t.Error("the check of a cancelled task ran")
	}

	// A new Jentera goes on with what had not begun.
	free = occupy()
	list = create("mulai ulang", "echo lanjut")
	waiting(list, "echo lanjut")
	if err := world.StopAPI(false); err != nil {
		t.Fatalf("Jentera did not stop cleanly: %v", err)
	}
	if err := world.StartAPI(); err != nil {
		t.Fatal(err)
	}
	waiting(list, "echo lanjut")
	free()
	if done := admin.taskIs(list, "echo lanjut", "done"); done["attempt"] != 1.0 {
		t.Errorf("after the restart: %v", done)
	}

	// Without a limit nothing waits, also not what still asks for its turn.
	free = occupy()
	defer free()
	admin.ok("PATCH", path, object{"heavy_limit": 0})
	if o := b.use("exec_command", object{"controller_id": chatB, "server_id": server, "command": "echo bebas; ls ~/.jentera/heavy.d | grep limit", "heavy": true}); o["stdout"] != "bebas\n" {
		t.Errorf("without a limit = %v", o)
	}
}
