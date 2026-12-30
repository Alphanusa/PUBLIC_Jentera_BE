package permission

import (
	"slices"
	"strings"
	"testing"
)

var testNodes = []Node{
	{Name: "user.user.read"},
	{Name: "user.user.delete"},
	{Name: "user.user.create"},
	{Name: "master.master.read"},
	{Name: "master.master.update"},
	{Name: "uploads.file.part.sign"},
}

func testCatalog(t *testing.T) *Catalog {
	t.Helper()
	c, err := NewCatalog(testNodes[:3], testNodes[3:])
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestCatalogSortsNodesAndRejectsBadNames(t *testing.T) {
	c := testCatalog(t)
	var names []string
	for _, n := range c.Nodes() {
		names = append(names, n.Name)
	}
	if !slices.IsSorted(names) || len(names) != len(testNodes) {
		t.Errorf("Nodes() = %v, want all nodes sorted by name", names)
	}

	for _, bad := range []string{"user.read", "User.user.read", "user.user.*", "user..read", "user.user.read.", "user-x.user.read"} {
		if _, err := NewCatalog([]Node{{Name: bad}}); err == nil {
			t.Errorf("NewCatalog(%q) succeeded, want an error", bad)
		}
	}
	if _, err := NewCatalog([]Node{{Name: "a.b.c"}}, []Node{{Name: "a.b.c"}}); err == nil {
		t.Error("NewCatalog with a duplicated node succeeded, want an error")
	}
}

func TestCatalogHash(t *testing.T) {
	a := testCatalog(t)
	reordered, _ := NewCatalog(testNodes[3:], testNodes[:3])
	if a.Hash() != reordered.Hash() {
		t.Error("hash depends on declaration order, want it to depend on the node list only")
	}
	if len(a.Hash()) != 8 {
		t.Errorf("hash = %q, want 8 hex characters", a.Hash())
	}
	more, _ := NewCatalog(testNodes, []Node{{Name: "audit.log.read"}})
	if a.Hash() == more.Hash() {
		t.Error("adding a node kept the hash, want a new hash")
	}
}

func TestCheckGrant(t *testing.T) {
	c := testCatalog(t)
	for _, ok := range []string{"user.user.read", "*", "user.*", "user.user.*", "uploads.file.part.*", "uploads.file.*"} {
		if err := c.CheckGrant(ok); err != nil {
			t.Errorf("CheckGrant(%q) = %v, want nil", ok, err)
		}
	}
	for _, bad := range []string{"user.user.reed", "audit.*", "user.*.read", "user*", "*.read", "", "user.user.read.*"} {
		if err := c.CheckGrant(bad); err == nil {
			t.Errorf("CheckGrant(%q) = nil, want an error", bad)
		}
	}
}

func TestResolve(t *testing.T) {
	c := testCatalog(t)
	tests := []struct {
		name   string
		grants []Grant
		allow  []string
		deny   []string
	}{
		{
			name: "nothing granted denies everything",
			deny: []string{"user.user.read", "master.master.read"},
		},
		{
			name:   "star allows everything",
			grants: []Grant{{Node: "*", Value: true, Depth: 1}},
			allow:  []string{"user.user.read", "uploads.file.part.sign"},
		},
		{
			name:   "wildcard covers its prefix only",
			grants: []Grant{{Node: "user.*", Value: true, Depth: 1}},
			allow:  []string{"user.user.read", "user.user.delete"},
			deny:   []string{"master.master.read"},
		},
		{
			name: "more specific deny beats a wildcard allow",
			grants: []Grant{
				{Node: "user.*", Value: true, Depth: 1},
				{Node: "user.user.delete", Value: false, Depth: 1},
			},
			allow: []string{"user.user.read"},
			deny:  []string{"user.user.delete"},
		},
		{
			name: "specificity wins over distance",
			grants: []Grant{
				{Node: "user.user.*", Value: false, Depth: 0},
				{Node: "user.user.read", Value: true, Depth: 3},
			},
			allow: []string{"user.user.read"},
			deny:  []string{"user.user.create"},
		},
		{
			name: "closer grant of the same node wins",
			grants: []Grant{
				{Node: "user.user.delete", Value: false, Depth: 2},
				{Node: "user.user.delete", Value: true, Depth: 0},
				{Node: "master.*", Value: true, Depth: 2},
				{Node: "master.*", Value: false, Depth: 1},
			},
			allow: []string{"user.user.delete"},
			deny:  []string{"master.master.read"},
		},
		{
			name: "deny beats allow at the same depth",
			grants: []Grant{
				{Node: "master.master.read", Value: true, Depth: 1},
				{Node: "master.master.read", Value: false, Depth: 1},
				{Node: "user.user.read", Value: true, Depth: 1},
			},
			allow: []string{"user.user.read"},
			deny:  []string{"master.master.read"},
		},
		{
			name:   "four-segment nodes match every prefix wildcard",
			grants: []Grant{{Node: "uploads.file.*", Value: true, Depth: 1}, {Node: "uploads.file.part.*", Value: false, Depth: 2}},
			deny:   []string{"uploads.file.part.sign"},
		},
		{
			name: "an admin grant allows everything, however specific or close a deny",
			grants: []Grant{
				{Node: "*", Value: true, Depth: 1, Admin: true},
				{Node: "user.user.delete", Value: false, Depth: 0},
				{Node: "master.*", Value: false, Depth: 1},
				{Node: "*", Value: false, Depth: 0},
			},
			allow: []string{"user.user.delete", "master.master.read", "uploads.file.part.sign"},
		},
		{
			name:   "grants of nodes outside the catalog are ignored",
			grants: []Grant{{Node: "audit.log.read", Value: true}},
			deny:   []string{"user.user.read"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := c.Resolve(tt.grants)
			for _, n := range tt.allow {
				if !s.Has(n) {
					t.Errorf("Has(%q) = false, want true", n)
				}
			}
			for _, n := range tt.deny {
				if s.Has(n) {
					t.Errorf("Has(%q) = true, want false", n)
				}
			}
		})
	}
}

func TestSetHasNamesAndEncoding(t *testing.T) {
	c := testCatalog(t)
	s := c.Resolve([]Grant{{Node: "user.*", Value: true}, {Node: "master.master.read", Value: true}})

	if !s.Has("user.user.read", "master.master.read") {
		t.Error("Has(two allowed nodes) = false, want true")
	}
	if s.Has("user.user.read", "master.master.update") {
		t.Error("Has(allowed, denied) = true, want false")
	}
	if s.Has("not.a.node") {
		t.Error("Has(unknown node) = true, want false")
	}
	if (Set{}).Has("user.user.read") {
		t.Error("zero Set allows a node, want none")
	}

	want := []string{"master.master.read", "user.user.create", "user.user.delete", "user.user.read"}
	if got := s.Names(); !slices.Equal(got, want) {
		t.Errorf("Names() = %v, want %v", got, want)
	}

	decoded, err := c.Decode(s.Encode())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(decoded.Names(), want) {
		t.Errorf("Decode(Encode()) = %v, want %v", decoded.Names(), want)
	}
	if strings.ContainsAny(s.Encode(), "+/=") {
		t.Errorf("Encode() = %q, want unpadded base64url", s.Encode())
	}

	if _, err := c.Decode("!!"); err == nil {
		t.Error("Decode(invalid base64) succeeded, want an error")
	}
	if _, err := c.Decode("AAAA"); err == nil {
		t.Error("Decode(wrong length) succeeded, want an error")
	}
}

func TestMissing(t *testing.T) {
	c := testCatalog(t)
	editor := c.Resolve([]Grant{{Node: "user.*", Value: true}, {Node: "user.user.delete", Value: false}, {Node: "master.master.read", Value: true}})
	admin := c.Resolve([]Grant{{Node: "*", Value: true}})

	for pattern, want := range map[string]string{
		"user.user.read":   "",
		"user.user.delete": "user.user.delete",
		"user.user.*":      "user.user.delete",
		"master.*":         "master.master.update",
		"*":                "master.master.update",
		"audit.*":          "", // matches no node
	} {
		if got := editor.Missing(pattern); got != want {
			t.Errorf("editor.Missing(%q) = %q, want %q", pattern, got, want)
		}
		if got := admin.Missing(pattern); got != "" {
			t.Errorf("admin.Missing(%q) = %q, want none", pattern, got)
		}
	}
	if got := (Set{}).Missing("user.user.read"); got == "" {
		t.Error("zero Set misses nothing, want it to miss every node")
	}

	if got := admin.MissingOf(editor); got != "" {
		t.Errorf("admin.MissingOf(editor) = %q, want none", got)
	}
	if got := editor.MissingOf(admin); got != "master.master.update" {
		t.Errorf("editor.MissingOf(admin) = %q, want master.master.update", got)
	}
}

func TestResolveSetsTheRightBitsPastOneByte(t *testing.T) {
	var nodes []Node
	for _, n := range []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j"} {
		nodes = append(nodes, Node{Name: "m.r." + n})
	}
	c := MustCatalog(nodes)
	s := c.Resolve([]Grant{{Node: "m.r.i", Value: true}, {Node: "m.r.a", Value: true}})
	if got := s.Names(); !slices.Equal(got, []string{"m.r.a", "m.r.i"}) {
		t.Errorf("Names() = %v, want [m.r.a m.r.i]", got)
	}
	if len(s.Encode()) != 3 { // 2 bytes
		t.Errorf("Encode() = %q, want 2 bytes of bitset", s.Encode())
	}
}

func BenchmarkResolve(b *testing.B) {
	c := MustCatalog(testNodes)
	grants := []Grant{{Node: "*", Value: true, Depth: 2}, {Node: "user.*", Value: false, Depth: 1}, {Node: "user.user.read", Value: true, Depth: 0}}
	for b.Loop() {
		c.Resolve(grants)
	}
}

func BenchmarkSetHas(b *testing.B) {
	c := MustCatalog(testNodes)
	s := c.Resolve([]Grant{{Node: "*", Value: true}})
	for b.Loop() {
		s.Has("user.user.read")
	}
}
