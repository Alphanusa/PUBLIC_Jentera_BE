// Package permission lists the permissions that the login provider can give a user.
package permission

import "slices"

const (
	ServerRead     = "server:read"
	ServerWrite    = "server:write"
	SessionRead    = "session:read"
	SessionControl = "session:control"
	SudoApprove    = "sudo:approve"
	MCPManage      = "mcp:manage"
	SettingsManage = "settings:manage"
	// Admin holds every permission, also the ones added in a later version.
	Admin = "admin"
)

// All is every permission Jentera asks the login provider for.
var All = []string{ServerRead, ServerWrite, SessionRead, SessionControl, SudoApprove, MCPManage, SettingsManage, Admin}

// Set is what one user may do.
type Set []string

// FromScopes keeps the scopes that are permissions of Jentera. Names must match
// exactly: there are no wildcards, and an unknown name gives nothing.
func FromScopes(scopes []string) Set {
	if slices.Contains(scopes, Admin) {
		return slices.Clone(All)
	}
	set := Set{}
	for _, p := range All {
		if slices.Contains(scopes, p) {
			set = append(set, p)
		}
	}
	return set
}

// Has reports whether the set holds p.
func (s Set) Has(p string) bool { return slices.Contains(s, p) }
