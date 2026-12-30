// Package permission compiles permission nodes into a compact bitset.
//
// Every module declares the nodes it checks ("<module>.<resource>.<action>",
// at least three segments). The catalog sorts them by name, so each node gets a
// bit number, and hashes the list so a token built for another catalog can be
// detected. Grants (from groups, parent groups, and the user itself) are
// resolved once, at login and refresh, into a Set that is stored in the access
// token; a request check is then a bit lookup.
package permission

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Node is one permission a module checks, with a description for the admin UI.
type Node struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

// Grant gives (Value true) or denies (Value false) a node or a wildcard to a
// user. Depth is how far the grant is from the user: 0 for a node given to the
// user directly, 1 for a group of the user, 2 for a parent of that group, and so on.
// ExpiresAt is when the grant stops counting (nil: never); Resolve does not look at
// it, so the caller passes only grants that count at the time it resolves for.
// Admin marks the grant of an admin (the auth module gives it to the members of
// its admin group): it allows every node, and no deny takes any away, so a deny
// can neither strip an admin nor lock everyone out of the permission API.
type Grant struct {
	Node      string
	Value     bool
	Depth     int
	ExpiresAt *time.Time
	Admin     bool
}

var (
	nodePattern     = regexp.MustCompile(`^[a-z0-9_]+(\.[a-z0-9_]+){2,}$`)
	wildcardPattern = regexp.MustCompile(`^([a-z0-9_]+\.)*\*$`)
)

// Catalog is the sorted list of every node the API knows. A node's position is
// its bit number.
type Catalog struct {
	nodes []Node
	index map[string]int
	hash  string
}

// NewCatalog builds the catalog from the nodes of every module. It fails on an
// invalid or duplicated node name.
func NewCatalog(modules ...[]Node) (*Catalog, error) {
	var nodes []Node
	for _, m := range modules {
		nodes = append(nodes, m...)
	}
	slices.SortFunc(nodes, func(a, b Node) int { return strings.Compare(a.Name, b.Name) })

	c := &Catalog{nodes: nodes, index: make(map[string]int, len(nodes))}
	names := make([]string, len(nodes))
	for i, n := range nodes {
		if !nodePattern.MatchString(n.Name) {
			return nil, fmt.Errorf("permission node %q: want <module>.<resource>.<action> in lowercase letters, digits, and underscores", n.Name)
		}
		if _, dup := c.index[n.Name]; dup {
			return nil, fmt.Errorf("permission node %q is declared twice", n.Name)
		}
		c.index[n.Name] = i
		names[i] = n.Name
	}
	sum := sha256.Sum256([]byte(strings.Join(names, "\n")))
	c.hash = hex.EncodeToString(sum[:4])
	return c, nil
}

// MustCatalog is NewCatalog for startup code: it panics on an invalid catalog.
func MustCatalog(modules ...[]Node) *Catalog {
	c, err := NewCatalog(modules...)
	if err != nil {
		panic(err)
	}
	return c
}

// Nodes returns the catalog in bit order (sorted by name).
func (c *Catalog) Nodes() []Node {
	return slices.Clone(c.nodes)
}

// Hash identifies the node list: 8 hex characters of its SHA-256. A token whose
// hash differs was built for another list, so its bit numbers mean other nodes.
func (c *Catalog) Hash() string {
	return c.hash
}

// Contains reports whether name is a node of the catalog.
func (c *Catalog) Contains(name string) bool {
	_, ok := c.index[name]
	return ok
}

// CheckGrant reports whether node can be granted: an existing node, or a
// wildcard at the end ("*", "user.*", "user.user.*") that matches at least one
// node, so a typo is refused instead of silently granting nothing.
func (c *Catalog) CheckGrant(node string) error {
	if c.Contains(node) {
		return nil
	}
	if !wildcardPattern.MatchString(node) {
		return fmt.Errorf("unknown permission node %q", node)
	}
	prefix := strings.TrimSuffix(node, "*")
	for _, n := range c.nodes {
		if strings.HasPrefix(n.Name, prefix) {
			return nil
		}
	}
	return fmt.Errorf("wildcard %q matches no permission node", node)
}

// Resolve computes the effective permissions from the grants. An admin grant
// allows every node. Otherwise, for each node, the most specific matching grant
// wins (the node itself, then "a.b.*", then "a.*", then "*"). Among grants of the
// same node or wildcard, the one closest to the user wins, and at equal depth a
// deny beats an allow. A node that no grant matches is denied.
func (c *Catalog) Resolve(grants []Grant) Set {
	s := Set{catalog: c, bits: make([]byte, (len(c.nodes)+7)/8)}
	for _, g := range grants {
		if g.Admin {
			for i := range c.nodes {
				s.bits[i/8] |= 1 << (i % 8)
			}
			return s
		}
	}

	type closest struct {
		depth       int
		allow, deny bool
	}
	byNode := make(map[string]*closest, len(grants))
	for _, g := range grants {
		b := byNode[g.Node]
		if b == nil || g.Depth < b.depth {
			b = &closest{depth: g.Depth}
			byNode[g.Node] = b
		} else if g.Depth > b.depth {
			continue
		}
		if g.Value {
			b.allow = true
		} else {
			b.deny = true
		}
	}

	for i, n := range c.nodes {
		for _, pattern := range candidates(n.Name) {
			if b := byNode[pattern]; b != nil {
				if !b.deny {
					s.bits[i/8] |= 1 << (i % 8)
				}
				break
			}
		}
	}
	return s
}

// candidates lists the grants that can match name, most specific first:
// "a.b.c", "a.b.*", "a.*", "*".
func candidates(name string) []string {
	out := []string{name}
	for i := len(name) - 1; i >= 0; i-- {
		if name[i] == '.' {
			out = append(out, name[:i+1]+"*")
		}
	}
	return append(out, "*")
}

// Decode reads a Set from its Encode form. The caller has already checked that
// the token's catalog hash matches.
func (c *Catalog) Decode(encoded string) (Set, error) {
	bits, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return Set{}, fmt.Errorf("invalid permission bitset: %w", err)
	}
	if len(bits) != (len(c.nodes)+7)/8 {
		return Set{}, fmt.Errorf("permission bitset has %d bytes, want %d", len(bits), (len(c.nodes)+7)/8)
	}
	return Set{catalog: c, bits: bits}, nil
}

// Set is the compiled permissions of one user. The zero Set has no permission.
type Set struct {
	catalog *Catalog
	bits    []byte
}

// Has reports whether the set allows every given node. An unknown node is denied.
func (s Set) Has(nodes ...string) bool {
	if s.catalog == nil {
		return false
	}
	for _, n := range nodes {
		i, ok := s.catalog.index[n]
		if !ok || s.bits[i/8]&(1<<(i%8)) == 0 {
			return false
		}
	}
	return true
}

// Encode returns the bitset as base64url, for the access token's "perm" claim.
func (s Set) Encode() string {
	return base64.RawURLEncoding.EncodeToString(s.bits)
}

// matches reports whether grant pattern (a node or a wildcard at the end) applies
// to node name.
func matches(pattern, name string) bool {
	if prefix, ok := strings.CutSuffix(pattern, "*"); ok {
		return strings.HasPrefix(name, prefix)
	}
	return pattern == name
}

// Missing returns the first catalog node that grant pattern matches and s does
// not allow, or "" when s allows all of them. It is how the permission API
// refuses to let a user grant or revoke what they do not hold.
func (s Set) Missing(pattern string) string {
	if s.catalog == nil {
		return pattern
	}
	for i, n := range s.catalog.nodes {
		if matches(pattern, n.Name) && s.bits[i/8]&(1<<(i%8)) == 0 {
			return n.Name
		}
	}
	return ""
}

// MissingOf returns the first node other allows and s does not, or "" when s
// allows everything other does.
func (s Set) MissingOf(other Set) string {
	for _, n := range other.Names() {
		if !s.Has(n) {
			return n
		}
	}
	return ""
}

// Names lists the allowed nodes, sorted, for /v1/auth/me and the admin UI.
func (s Set) Names() []string {
	names := []string{}
	if s.catalog == nil {
		return names
	}
	for i, n := range s.catalog.nodes {
		if s.bits[i/8]&(1<<(i%8)) != 0 {
			names = append(names, n.Name)
		}
	}
	return names
}
