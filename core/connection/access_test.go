package connection

import (
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/permission"
)

func TestPath(t *testing.T) {
	access, err := Access{Folders: []string{"/srv/app/", "/srv/app", `c:\Work`}}.clean()
	if err != nil || len(access.Folders) != 2 {
		t.Fatalf("%v %v", access.Folders, err)
	}
	g := &Grant{Connection: Record{Access: access}, Owner: permission.All}
	for in, want := range map[string]string{
		"/srv/app":                     "/srv/app",
		"/srv/app/a//b/":               "/srv/app/a/b",
		"/srv/app/../app/x":            "/srv/app/x",
		`C:\work\Src`:                  "/C:/work/Src",
		"/c:/WORK":                     "/C:/WORK",
		"/srv/app/../other":            "",
		"/srv/application":             "",
		"/":                            "",
		"srv/app":                      "",
		"":                             "",
		"/srv/app/\x00":                "",
		`C:\Workshop`:                  "",
		`C:\Work\..\Windows`:           "",
		`D:\Work`:                      "",
		"/srv/app/../../srv/app/../..": "",
	} {
		if got, err := g.Path(in, "/home/a/projects"); got != want || (err == nil) != (want != "") {
			t.Errorf("Path(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	g.Connection.Access.Folders = nil
	if got, err := g.Path("/etc/hosts", ""); err != nil || got != "/etc/hosts" {
		t.Errorf("without folders: %q %v", got, err)
	}
	g.Connection.Access.Folders = []string{"/"}
	if _, err := g.Path("/etc/hosts", ""); err != nil {
		t.Errorf("under the root: %v", err)
	}
	access, err = Access{Folders: []string{ProjectFolder, "/srv/app"}}.clean()
	if err != nil {
		t.Fatal(err)
	}
	g.Connection.Access = access
	for _, test := range []struct {
		path, project string
		ok            bool
	}{
		{"/home/a/projects/toko", "/home/a/projects", true},
		{"/c:/users/a/Projects/toko", "/C:/Users/a/projects", true},
		{"/srv/app/x", "/home/a/projects", true},
		{"/home/a/.ssh", "/home/a/projects", false},
		{"/home/a/projects/toko", "/home/b/projects", false},
		{"/home/a/projects/toko", "~/projects", false}, // not known yet
		{"/home/a/projects/toko", "", false},
	} {
		if _, err := g.Path(test.path, test.project); (err == nil) != test.ok {
			t.Errorf("%q with the project folder %q: %v", test.path, test.project, err)
		}
	}
	if access.Folders[0] != ProjectFolder {
		t.Errorf("a question changed the access: %v", access.Folders)
	}
}

func TestGrant(t *testing.T) {
	server, account := core.NewID(), core.NewID()
	access := Access{ServerIDs: []uuid.UUID{server}, AccountIDs: []uuid.UUID{account}, Capabilities: []string{Terminal}}
	owner := permission.Set{permission.MCPManage, permission.ServerRead, permission.SessionControl}
	g := &Grant{Connection: Record{Access: access}, Owner: owner}
	if g.Active() != nil || !g.Server(server) || g.Server(core.NewID()) || !g.Account(account) || g.Account(core.NewID()) || !g.Can(Terminal) || g.Need(Files) == nil {
		t.Error("the grant does not follow the access")
	}
	// The owner lost everything: so did the connection.
	g.Owner = permission.Set{}
	if !errors.Is(g.Active(), errBlocked) || g.Server(server) || g.Can(Terminal) {
		t.Error("the grant is more than its owner may do")
	}
	if _, err := (Access{Capabilities: []string{Agent}}).clean(); err == nil {
		t.Error("an agent without a terminal")
	}
}
