package router

import (
	"strings"
	"testing"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/connection"
	"github.com/alphanusa/public_jentera_be/core/permission"
)

func TestAccessNotification(t *testing.T) {
	ref := func(name string) *core.Ref { return &core.Ref{ID: core.NewID(), Name: name} }
	folder, repo := "/srv/toko", "acme/web"
	for want, r := range map[string]connection.AccessRequest{
		"ChatGPT meminta akses: Server web-1, diminta dari chat Toko":    {Kind: connection.KindServer, Server: ref("web-1"), Chat: ref("Toko")},
		"ChatGPT meminta akses: Folder /srv/toko":                        {Kind: connection.KindFolder, Folder: &folder},
		"ChatGPT meminta akses: Repo acme/web, diminta dari chat Toko":   {Kind: connection.KindRepo, Repo: &repo, Chat: ref("Toko")},
		"ChatGPT meminta akses: Sesi build, diminta dari chat Toko":      {Kind: connection.KindSession, Session: ref("build"), Chat: ref("Toko")},
		"ChatGPT meminta akses: Daftar tugas Rilis":                      {Kind: connection.KindTaskList, TaskList: ref("Rilis")},
		"ChatGPT meminta kendali: Sesi build, diminta dari chat a b c d": {Kind: connection.KindHandover, Session: ref("build"), Chat: ref("a\nb\u202ec d")},
		"ChatGPT meminta akses: Server " + strings.Repeat("é", 79) + "…": {Kind: connection.KindServer, Server: ref(strings.Repeat("é", 200))},
	} {
		r.ID, r.Connection, r.Reason = core.NewID(), *ref("ChatGPT"), "alasan"
		owner := core.NewID()
		n := accessNotification(owner, &r)
		if got := n.Title + ": " + n.Body; got != want {
			t.Errorf("%q, want %q", got, want)
		}
		if n.UserID != owner || n.Permission != permission.MCPManage || n.ID != r.ID || n.Path != "/izin" {
			t.Errorf("notification = %+v", n)
		}
	}
}
