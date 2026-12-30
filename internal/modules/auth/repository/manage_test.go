package repository

import (
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestSameNodesAndIDsIgnoreOrderOnly(t *testing.T) {
	a := []NodeValue{{Node: "user.*", Value: true}, {Node: "user.user.delete", Value: false}}
	for name, tc := range map[string]struct {
		b    []NodeValue
		want bool
	}{
		"same, other order": {[]NodeValue{{Node: "user.user.delete", Value: false}, {Node: "user.*", Value: true}}, true},
		"a node removed":    {[]NodeValue{{Node: "user.*", Value: true}}, false},
		"a value flipped":   {[]NodeValue{{Node: "user.*", Value: true}, {Node: "user.user.delete", Value: true}}, false},
		"a node swapped":    {[]NodeValue{{Node: "user.*", Value: true}, {Node: "user.user.create", Value: false}}, false},
	} {
		if got := sameNodes(a, tc.b); got != tc.want {
			t.Errorf("sameNodes, %s: %v, want %v", name, got, tc.want)
		}
	}

	x, y, z := uuid.New(), uuid.New(), uuid.New()
	if !sameIDs([]uuid.UUID{x, y}, []uuid.UUID{y, x}) || sameIDs([]uuid.UUID{x, y}, []uuid.UUID{x, z}) || sameIDs([]uuid.UUID{x}, nil) {
		t.Error("sameIDs must compare sets")
	}
}

func TestSameUserNodesComparesTheExpiry(t *testing.T) {
	soon := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	sameInstant := soon.In(time.FixedZone("WIB", 7*60*60))
	later := soon.Add(time.Hour)
	node := func(expiresAt *time.Time) []UserNode {
		return []UserNode{{NodeValue: NodeValue{Node: "user.*", Value: true}, ExpiresAt: expiresAt}}
	}
	for name, tc := range map[string]struct {
		a, b *time.Time
		want bool
	}{
		"both permanent":            {nil, nil, true},
		"same instant, other zone":  {&soon, &sameInstant, true},
		"expiry moved":              {&soon, &later, false},
		"made permanent":            {&soon, nil, false},
		"permanent given an expiry": {nil, &soon, false},
	} {
		if got := sameUserNodes(node(tc.a), node(tc.b)); got != tc.want {
			t.Errorf("sameUserNodes, %s: %v, want %v", name, got, tc.want)
		}
	}
}

func TestSameMembershipsComparesTheExpiry(t *testing.T) {
	soon := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	later := soon.Add(time.Hour)
	x, y := uuid.New(), uuid.New()
	a := []Membership{{GroupID: x}, {GroupID: y, ExpiresAt: &soon}}
	for name, tc := range map[string]struct {
		b    []Membership
		want bool
	}{
		"same, other order": {[]Membership{{GroupID: y, ExpiresAt: &soon}, {GroupID: x}}, true},
		"expiry moved":      {[]Membership{{GroupID: x}, {GroupID: y, ExpiresAt: &later}}, false},
		"made permanent":    {[]Membership{{GroupID: x}, {GroupID: y}}, false},
		"a group left":      {[]Membership{{GroupID: x}}, false},
		"a group swapped":   {[]Membership{{GroupID: x}, {GroupID: uuid.New(), ExpiresAt: &soon}}, false},
	} {
		if got := sameMemberships(a, tc.b); got != tc.want {
			t.Errorf("sameMemberships, %s: %v, want %v", name, got, tc.want)
		}
	}
}
