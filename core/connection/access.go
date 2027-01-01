package connection

import (
	"net/http"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/permission"
)

// What a connection may do on its servers.
const (
	Terminal = "terminal" // open terminals, type, and run commands
	Files    = "files"    // read, write, and delete files
	Agent    = "agent"    // run Codex and Claude Code; needs Terminal
)

// ProjectFolder among the folders of an Access is the project folder of each server.
const ProjectFolder = "project_folder"

// Access is what the owner gave a connection.
type Access struct {
	AllServers   bool        `json:"all_servers"`
	ServerIDs    []uuid.UUID `json:"server_ids"`
	Folders      []string    `json:"folders"` // empty: every folder
	Capabilities []string    `json:"capabilities"`
	AllAccounts  bool        `json:"all_accounts"`
	AccountIDs   []uuid.UUID `json:"account_ids"`
	AllMCPs      bool        `json:"all_mcps"` // of the owner, in the hub
	MCPIDs       []uuid.UUID `json:"mcp_ids"`
	AllRepos     bool        `json:"all_repos"` // that the owner connected (package git)
	Repos        []string    `json:"repos"`     // OWNER/NAME
}

var repoName = regexp.MustCompile(`^[A-Za-z0-9-]{1,39}/[A-Za-z0-9._-]{1,100}$`)

// hasRepo tells no case apart, as GitHub does.
func (a Access) hasRepo(name string) bool {
	return slices.ContainsFunc(a.Repos, func(repo string) bool { return strings.EqualFold(repo, name) })
}

// clean puts the access in one form: no nil lists, no doubles, and plain paths.
func (a Access) clean() (Access, error) {
	if a.AllServers || a.ServerIDs == nil {
		a.ServerIDs = []uuid.UUID{}
	}
	if a.AllAccounts || a.AccountIDs == nil {
		a.AccountIDs = []uuid.UUID{}
	}
	if a.AllMCPs || a.MCPIDs == nil {
		a.MCPIDs = []uuid.UUID{}
	}
	repos := a.Repos
	a.Repos = []string{}
	for _, repo := range repos {
		if !repoName.MatchString(repo) {
			return a, core.NewError(http.StatusBadRequest, "bad_repo", "Repo harus ditulis pemilik/nama, seperti acme/web")
		}
		if !a.AllRepos && !a.hasRepo(repo) {
			a.Repos = append(a.Repos, repo)
		}
	}
	folders := []string{}
	for _, folder := range a.Folders {
		plain, ok := cleanPath(folder)
		if folder == ProjectFolder {
			plain, ok = folder, true
		}
		if !ok {
			return a, core.NewError(http.StatusBadRequest, "bad_folder", "Folder harus berupa path lengkap, seperti /srv/proyek")
		}
		if !slices.Contains(folders, plain) {
			folders = append(folders, plain)
		}
	}
	a.Folders = folders
	capabilities := []string{}
	for _, c := range []string{Terminal, Files, Agent} {
		if slices.Contains(a.Capabilities, c) {
			capabilities = append(capabilities, c)
		}
	}
	if slices.Contains(capabilities, Agent) && !slices.Contains(capabilities, Terminal) {
		return a, core.NewError(http.StatusBadRequest, "agent_needs_terminal", "Menjalankan agent butuh izin terminal")
	}
	a.Capabilities = capabilities
	return a, nil
}

// cleanPath returns an absolute path without "..", doubled slashes, or a slash at the
// end. A Windows path becomes /C:/like/this, as SFTP and the agent of the PC write it.
func cleanPath(p string) (string, bool) {
	if strings.ContainsRune(p, 0) {
		return "", false
	}
	if drive, rest, ok := cutDrive(p); ok {
		return "/" + drive + path.Clean("/"+strings.ReplaceAll(rest, `\`, "/")), true
	}
	if !strings.HasPrefix(p, "/") {
		return "", false
	}
	return path.Clean(p), true
}

// CleanPath is cleanPath for a path that an AI sent.
func CleanPath(p string) (string, error) {
	p, ok := cleanPath(p)
	if !ok {
		return "", core.NewError(http.StatusBadRequest, "bad_path", "Path harus lengkap, seperti /srv/proyek")
	}
	return p, nil
}

// cutDrive splits "c:\work" and "/c:/work" into "C:" and the rest.
func cutDrive(p string) (drive, rest string, ok bool) {
	p = strings.TrimPrefix(p, "/")
	if len(p) < 3 || p[1] != ':' || (p[2] != '\\' && p[2] != '/') {
		return "", "", false
	}
	letter := strings.ToUpper(p[:1])
	return letter + ":", p[2:], letter >= "A" && letter <= "Z"
}

func within(p, folder string) bool {
	if folder == "" { // a project folder that is not known
		return false
	}
	if _, _, ok := cutDrive(folder); ok { // Windows does not tell case apart
		p, folder = strings.ToLower(p), strings.ToLower(folder)
	}
	return p == folder || strings.HasPrefix(p, strings.TrimSuffix(folder, "/")+"/")
}

// Grant is what a connection may do at this moment: what its owner gave it, as far as
// the owner may do it too.
type Grant struct {
	Connection Record
	Owner      permission.Set
}

var (
	errBlocked = core.NewError(http.StatusForbidden, "connection_blocked", "Koneksi ini diblokir, karena pemiliknya tidak lagi punya izin di Jentera")
	// ErrServer is the same for a server that does not exist, so that ids cannot be tried.
	ErrServer = core.NewError(http.StatusForbidden, "server_not_allowed", "Koneksi ini tidak punya akses ke server itu. Minta dengan request_access")
	ErrFolder = core.NewError(http.StatusForbidden, "folder_not_allowed", "Folder itu di luar akses koneksi ini. Minta dengan request_access")
	// ErrObject is the same for a session or task list that does not exist.
	ErrObject = core.NewError(http.StatusForbidden, "not_allowed", "Itu tidak ada atau milik koneksi lain. Minta dengan request_access")
)

// Active returns why the connection may do nothing at all.
func (g *Grant) Active() error {
	if !g.Owner.Has(permission.MCPManage) {
		return errBlocked
	}
	return nil
}

// Can reports whether the connection has a capability.
func (g *Grant) Can(capability string) bool {
	return slices.Contains(g.Connection.Access.Capabilities, capability) && g.Owner.Has(permission.SessionControl)
}

// Need is Can as an error.
func (g *Grant) Need(capability string) error {
	if g.Can(capability) {
		return nil
	}
	return core.NewError(http.StatusForbidden, "capability_not_allowed", "Koneksi ini tidak punya izin \""+capability+"\". User bisa mengubahnya di halaman Koneksi MCP")
}

// Server reports whether the connection may use a server.
func (g *Grant) Server(id uuid.UUID) bool {
	a := g.Connection.Access
	return g.Owner.Has(permission.ServerRead) && (a.AllServers || slices.Contains(a.ServerIDs, id))
}

// Folders returns the folders that the connection may use on a server with this project
// folder. None means all.
func (g *Grant) Folders(project string) []string {
	folders := slices.Clone(g.Connection.Access.Folders)
	if at := slices.Index(folders, ProjectFolder); at >= 0 {
		folders[at] = project
	}
	return folders
}

// Path returns p in its plain form if it lies in a folder of the connection on a server
// with this project folder. Links on the server are for the caller to look at.
func (g *Grant) Path(p, project string) (string, error) {
	p, err := CleanPath(p)
	if err != nil {
		return "", err
	}
	folders := g.Folders(project)
	if len(folders) > 0 && !slices.ContainsFunc(folders, func(folder string) bool { return within(p, folder) }) {
		return "", ErrFolder
	}
	return p, nil
}

// Account reports whether the connection may use an AI account. Whether the owner may is
// for the accounts to say.
func (g *Grant) Account(id uuid.UUID) bool {
	a := g.Connection.Access
	return a.AllAccounts || slices.Contains(a.AccountIDs, id)
}

// MCP reports whether the connection may use an MCP server of the hub. That it belongs to
// the owner is for the hub to say.
func (g *Grant) MCP(id uuid.UUID) bool {
	a := g.Connection.Access
	return a.AllMCPs || slices.Contains(a.MCPIDs, id)
}

// Repo reports whether git may use a repo for the connection. That the owner connected it
// is for package git to say.
func (g *Grant) Repo(name string) bool {
	return g.Connection.Access.AllRepos || g.Connection.Access.hasRepo(name)
}
