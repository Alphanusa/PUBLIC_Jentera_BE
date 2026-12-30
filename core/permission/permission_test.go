package permission

import (
	"slices"
	"testing"
)

func TestFromScopes(t *testing.T) {
	for _, tc := range []struct {
		scopes []string
		want   Set
	}{
		{nil, Set{}},
		{[]string{"openid", "profile"}, Set{}},
		{[]string{"server:write"}, Set{ServerWrite}}, // does not imply server:read
		{[]string{"*", "server:*", "Admin", "admin:x"}, Set{}},
		{[]string{"session:read", "bogus", "server:read"}, Set{ServerRead, SessionRead}},
		{[]string{"admin"}, All},
	} {
		if got := FromScopes(tc.scopes); !slices.Equal(got, tc.want) {
			t.Errorf("FromScopes(%q) = %q, want %q", tc.scopes, got, tc.want)
		}
	}
}
