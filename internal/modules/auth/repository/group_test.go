package repository

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"template/internal/common/permission"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// sortGrants orders grants by node, then value, then depth, then expiry
// (permanent first), for comparing.
func sortGrants(grants []permission.Grant) []permission.Grant {
	slices.SortFunc(grants, func(a, b permission.Grant) int {
		if c := strings.Compare(a.Node, b.Node); c != 0 {
			return c
		}
		if a.Value != b.Value {
			if a.Value {
				return 1
			}
			return -1
		}
		if a.Depth != b.Depth {
			return a.Depth - b.Depth
		}
		if a.ExpiresAt == nil || b.ExpiresAt == nil {
			return boolInt(b.ExpiresAt == nil) - boolInt(a.ExpiresAt == nil)
		}
		return a.ExpiresAt.Compare(*b.ExpiresAt)
	})
	return grants
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// sameGrant compares two grants, their expiries by instant.
func sameGrant(a, b permission.Grant) bool {
	return a.Node == b.Node && a.Value == b.Value && a.Depth == b.Depth && SameExpiry(a.ExpiresAt, b.ExpiresAt) && a.Admin == b.Admin
}

// An expired membership or user node has no effect: it is not listed, grants
// nothing, does not end an access token, and is not part of the list a change
// must be based on.
func TestExpiredGrantsDoNotCount(t *testing.T) {
	ctx := t.Context()
	repo, db := setup(t)
	userID, _ := createUser(t, db)
	soon, past := at(time.Hour), at(-time.Hour)
	active := createGroup(t, repo, NodeValue{Node: "shop.active.read", Value: true})
	expired := createGroup(t, repo, NodeValue{Node: "shop.expired.read", Value: true})
	permanent := createGroup(t, repo, NodeValue{Node: "shop.permanent.read", Value: true})

	memberships := []Membership{{active.ID, &soon}, {expired.ID, &past}, {permanent.ID, nil}}
	if err := repo.SetUserGroups(ctx, userID, nil, memberships); err != nil {
		t.Fatal(err)
	}
	nodes := []UserNode{
		{NodeValue{Node: "shop.order.read", Value: true}, &soon},
		{NodeValue{Node: "shop.order.write", Value: true}, &past},
		{NodeValue{Node: "shop.order.delete", Value: true}, nil},
	}
	if err := repo.SetUserPermissions(ctx, userID, nil, nodes); err != nil {
		t.Fatal(err)
	}

	groups, err := repo.UserGroups(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	var listed []Membership
	for _, g := range groups {
		listed = append(listed, Membership{g.ID, g.ExpiresAt})
	}
	if want := []Membership{{active.ID, &soon}, {permanent.ID, nil}}; !sameMemberships(listed, want) {
		t.Errorf("UserGroups = %+v, want the active and the permanent membership", groups)
	}

	userNodes, err := repo.UserPermissions(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	if want := []UserNode{nodes[2], nodes[0]}; !slices.EqualFunc(userNodes, want, func(a, b UserNode) bool {
		return a.NodeValue == b.NodeValue && SameExpiry(a.ExpiresAt, b.ExpiresAt)
	}) {
		t.Errorf("UserPermissions = %+v, want shop.order.delete and shop.order.read, by node", userNodes)
	}

	grants, err := repo.UserGrants(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	want := []permission.Grant{
		{Node: "shop.active.read", Value: true, Depth: 1, ExpiresAt: &soon},
		{Node: "shop.order.delete", Value: true, Depth: 0},
		{Node: "shop.order.read", Value: true, Depth: 0, ExpiresAt: &soon},
		{Node: "shop.permanent.read", Value: true, Depth: 1},
	}
	if got := sortGrants(grants); !slices.EqualFunc(got, want, sameGrant) {
		t.Errorf("UserGrants = %+v, want %+v", got, want)
	}

	until, err := repo.NearestExpiry(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	if until == nil || !until.Equal(soon) {
		t.Errorf("NearestExpiry = %v, want %v (the expired grants do not count)", until, soon)
	}

	// A change is based on the active memberships and nodes only; a list with the
	// expired one does not match.
	if err := repo.SetUserGroups(ctx, userID, memberships, nil); !errors.Is(err, ErrStale) {
		t.Errorf("SetUserGroups based on the expired membership: %v, want ErrStale", err)
	}
	if err := repo.SetUserGroups(ctx, userID, []Membership{{active.ID, &soon}, {permanent.ID, nil}}, nil); err != nil {
		t.Errorf("SetUserGroups based on the active memberships: %v", err)
	}
	if err := repo.SetUserPermissions(ctx, userID, []UserNode{nodes[0], nodes[2]}, nil); err != nil {
		t.Errorf("SetUserPermissions based on the active nodes: %v", err)
	}
}

func TestDeleteExpiredGrants(t *testing.T) {
	ctx := t.Context()
	repo, db := setup(t)
	userID, _ := createUser(t, db)
	soon, past := at(time.Hour), at(-time.Hour)
	active, expired := createGroup(t, repo), createGroup(t, repo)
	if err := repo.SetUserGroups(ctx, userID, nil, []Membership{{active.ID, &soon}, {expired.ID, &past}}); err != nil {
		t.Fatal(err)
	}
	nodes := []UserNode{
		{NodeValue{Node: "shop.order.read", Value: true}, &soon},
		{NodeValue{Node: "shop.order.write", Value: false}, &past},
		{NodeValue{Node: "shop.order.delete", Value: true}, nil},
	}
	if err := repo.SetUserPermissions(ctx, userID, nil, nodes); err != nil {
		t.Fatal(err)
	}

	n, err := repo.DeleteExpiredGrants(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n < 2 {
		t.Errorf("DeleteExpiredGrants = %d, want at least this user's 2 expired rows", n)
	}
	var groupIDs []uuid.UUID
	if err := db.Model(&UserGroup{}).Where("user_id = ?", userID).Pluck("group_id", &groupIDs).Error; err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(groupIDs, []uuid.UUID{active.ID}) {
		t.Errorf("memberships left = %v, want only %v", groupIDs, active.ID)
	}
	var left []string
	if err := db.Model(&UserPermission{}).Where("user_id = ?", userID).Order("node").Pluck("node", &left).Error; err != nil {
		t.Fatal(err)
	}
	if want := []string{"shop.order.delete", "shop.order.read"}; !slices.Equal(left, want) {
		t.Errorf("user nodes left = %v, want %v", left, want)
	}
}

// The user's grants follow the groups' parents, keep the closest depth of each
// grant, and leave out expired memberships and nodes; resolving them gives the
// most specific grant, with denies.
func TestUserGrantsFollowNestedGroups(t *testing.T) {
	ctx := t.Context()
	repo, db := setup(t)
	userID, _ := createUser(t, db)
	past := at(-time.Hour)

	// leaf -> mid -> grand and side -> grand; the user joins leaf and side, so grand
	// is 3 groups away through leaf and 2 through side.
	grand := createGroup(t, repo, NodeValue{Node: "shop.*", Value: true})
	mid := createGroup(t, repo, NodeValue{Node: "shop.order.*", Value: false})
	leaf := createGroup(t, repo, NodeValue{Node: "shop.order.read", Value: true})
	side := createGroup(t, repo, NodeValue{Node: "shop.stock.write", Value: false})
	gone := createGroup(t, repo, NodeValue{Node: "shop.order.delete", Value: true})
	for child, parent := range map[*Group]*Group{mid: grand, leaf: mid, side: grand} {
		if err := repo.SetGroupParents(ctx, child.ID, nil, []uuid.UUID{parent.ID}); err != nil {
			t.Fatal(err)
		}
	}
	if err := repo.SetUserGroups(ctx, userID, nil, []Membership{{leaf.ID, nil}, {side.ID, nil}, {gone.ID, &past}}); err != nil {
		t.Fatal(err)
	}
	nodes := []UserNode{
		{NodeValue{Node: "shop.order.write", Value: true}, nil},
		{NodeValue{Node: "shop.stock.read", Value: false}, &past},
	}
	if err := repo.SetUserPermissions(ctx, userID, nil, nodes); err != nil {
		t.Fatal(err)
	}

	grants, err := repo.UserGrants(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	want := []permission.Grant{
		{Node: "shop.*", Value: true, Depth: 2},
		{Node: "shop.order.*", Value: false, Depth: 2},
		{Node: "shop.order.read", Value: true, Depth: 1},
		{Node: "shop.order.write", Value: true, Depth: 0},
		{Node: "shop.stock.write", Value: false, Depth: 1},
	}
	if got := sortGrants(grants); !slices.EqualFunc(got, want, sameGrant) {
		t.Errorf("UserGrants = %+v, want %+v", got, want)
	}

	catalog := permission.MustCatalog([]permission.Node{
		{Name: "shop.order.read"}, {Name: "shop.order.write"}, {Name: "shop.order.delete"},
		{Name: "shop.stock.read"}, {Name: "shop.stock.write"},
	})
	set := catalog.Resolve(grants)
	for node, allowed := range map[string]bool{
		"shop.order.read":   true,  // leaf allows the node itself
		"shop.order.write":  true,  // given to the user
		"shop.order.delete": false, // mid denies shop.order.*; the expired group's allow does not count
		"shop.stock.read":   true,  // grand allows shop.*; the user's expired deny does not count
		"shop.stock.write":  false, // side denies it
	} {
		if set.Has(node) != allowed {
			t.Errorf("Has(%s) = %v, want %v", node, !allowed, allowed)
		}
	}

	chain, err := repo.ChainNodes(ctx, []uuid.UUID{leaf.ID})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"shop.*", "shop.order.*", "shop.order.read"}; !slices.Equal(chain, want) {
		t.Errorf("ChainNodes(leaf) = %v, want %v", chain, want)
	}
}

// Each grant carries when it stops counting: a user node its own expiry, and the
// nodes of a group and of its parents the expiry of the membership that brings
// them. A node that comes through a permanent and an expiring membership is
// listed for each, so a check of what the user holds for good finds it.
func TestUserGrantsCarryTheirExpiry(t *testing.T) {
	ctx := t.Context()
	repo, db := setup(t)
	userID, _ := createUser(t, db)
	soon, later := at(time.Hour), at(2*time.Hour)
	parent := createGroup(t, repo, NodeValue{Node: "shop.*", Value: true})
	child := createGroup(t, repo, NodeValue{Node: "shop.order.read", Value: true})
	sibling := createGroup(t, repo)
	for _, g := range []*Group{child, sibling} {
		if err := repo.SetGroupParents(ctx, g.ID, nil, []uuid.UUID{parent.ID}); err != nil {
			t.Fatal(err)
		}
	}
	if err := repo.SetUserGroups(ctx, userID, nil, []Membership{{child.ID, &soon}, {sibling.ID, nil}}); err != nil {
		t.Fatal(err)
	}
	if err := repo.SetUserPermissions(ctx, userID, nil, []UserNode{{NodeValue{Node: "shop.order.write", Value: true}, &later}}); err != nil {
		t.Fatal(err)
	}

	grants, err := repo.UserGrants(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	want := []permission.Grant{
		{Node: "shop.*", Value: true, Depth: 2},                   // the parent, through the permanent sibling
		{Node: "shop.*", Value: true, Depth: 2, ExpiresAt: &soon}, // the parent, through the child
		{Node: "shop.order.read", Value: true, Depth: 1, ExpiresAt: &soon},
		{Node: "shop.order.write", Value: true, Depth: 0, ExpiresAt: &later},
	}
	if got := sortGrants(grants); !slices.EqualFunc(got, want, sameGrant) {
		t.Errorf("UserGrants = %+v, want %+v", got, want)
	}
}

func TestGroupParentsRefuseCyclesAndDeepChains(t *testing.T) {
	ctx := t.Context()
	repo, _ := setup(t)

	// A chain of MaxGroupDepth groups: chain[i] inherits from chain[i-1].
	chain := make([]*Group, MaxGroupDepth+1)
	for i := range chain {
		chain[i] = createGroup(t, repo)
	}
	for i := 1; i < MaxGroupDepth; i++ {
		if err := repo.SetGroupParents(ctx, chain[i].ID, nil, []uuid.UUID{chain[i-1].ID}); err != nil {
			t.Fatalf("chain of %d groups: %v", i+1, err)
		}
	}

	last := chain[MaxGroupDepth-1].ID
	if err := repo.SetGroupParents(ctx, chain[MaxGroupDepth].ID, nil, []uuid.UUID{last}); !errors.Is(err, ErrParentDepth) {
		t.Errorf("chain of %d groups: %v, want ErrParentDepth", MaxGroupDepth+1, err)
	}
	if err := repo.SetGroupParents(ctx, chain[0].ID, nil, []uuid.UUID{last}); !errors.Is(err, ErrParentCycle) {
		t.Errorf("first group inheriting from the last: %v, want ErrParentCycle", err)
	}
	if err := repo.SetGroupParents(ctx, chain[1].ID, nil, []uuid.UUID{chain[0].ID}); !errors.Is(err, ErrStale) {
		t.Errorf("parents changed by someone else: %v, want ErrStale", err)
	}
}

// DeleteGroup compares the nodes its members and child groups lose, the group's
// and its parents', with the ones the caller checked, under the version row lock:
// a delete checked against nodes that changed meanwhile is refused and undone.
func TestDeleteGroupRefusesChangedNodes(t *testing.T) {
	ctx := t.Context()
	repo, _ := setup(t)
	read := NodeValue{Node: "note.note.read", Value: true}
	parent, group := createGroup(t, repo, read), createGroup(t, repo, NodeValue{Node: "note.note.update", Value: true})
	if err := repo.SetGroupParents(ctx, group.ID, nil, []uuid.UUID{parent.ID}); err != nil {
		t.Fatal(err)
	}
	checked, err := repo.ChainNodes(ctx, []uuid.UUID{group.ID})
	if err != nil {
		t.Fatal(err)
	}

	// Someone gives the parent another node after the caller's check.
	if err := repo.SetGroupPermissions(ctx, parent.ID, []NodeValue{read}, []NodeValue{read, {Node: "note.note.delete", Value: true}}); err != nil {
		t.Fatal(err)
	}
	if err := repo.DeleteGroup(ctx, group.ID, checked); !errors.Is(err, ErrStale) {
		t.Fatalf("delete checked against outdated nodes: %v, want ErrStale", err)
	}
	if _, err := repo.FindGroup(ctx, group.ID); err != nil {
		t.Fatalf("the refused delete removed the group: %v", err)
	}

	current, err := repo.ChainNodes(ctx, []uuid.UUID{group.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.DeleteGroup(ctx, group.ID, current); err != nil {
		t.Fatalf("delete checked against the current nodes: %v", err)
	}
	if err := repo.DeleteGroup(ctx, group.ID, nil); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Errorf("delete a deleted group: %v, want gorm.ErrRecordNotFound", err)
	}
}

// A member of the admin group holds every node, whatever denies them a node, so a
// deny can neither strip an admin nor lock everyone out of the permission API.
// The admin grant ends with the membership.
func TestAdminMembersHoldEveryNode(t *testing.T) {
	ctx := t.Context()
	repo, db := setup(t)
	admin, err := repo.FindGroupByName(ctx, AdminGroup)
	if err != nil {
		t.Fatal(err)
	}
	userID, _ := createUser(t, db)
	soon := at(time.Hour)
	deny := createGroup(t, repo, NodeValue{Node: "shop.order.*", Value: false})
	if err := repo.SetUserGroups(ctx, userID, nil, []Membership{{admin.ID, &soon}, {deny.ID, nil}}); err != nil {
		t.Fatal(err)
	}
	if err := repo.SetUserPermissions(ctx, userID, nil, []UserNode{{NodeValue{Node: "shop.order.read", Value: false}, nil}}); err != nil {
		t.Fatal(err)
	}
	catalog := permission.MustCatalog([]permission.Node{{Name: "shop.order.read"}, {Name: "shop.order.write"}, {Name: "shop.stock.read"}})

	grants, err := repo.UserGrants(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(grants, func(g permission.Grant) bool {
		return sameGrant(g, permission.Grant{Node: "*", Value: true, Depth: 1, ExpiresAt: &soon, Admin: true})
	}) {
		t.Errorf("UserGrants = %+v, want an admin grant until the membership ends", grants)
	}
	if set := catalog.Resolve(grants); !set.Has("shop.order.read", "shop.order.write", "shop.stock.read") {
		t.Errorf("an admin with denies holds %v, want every node", set.Names())
	}

	// Without the membership, the denies apply.
	if err := repo.SetUserGroups(ctx, userID, []Membership{{admin.ID, &soon}, {deny.ID, nil}}, []Membership{{deny.ID, nil}}); err != nil {
		t.Fatal(err)
	}
	grants, err = repo.UserGrants(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	if set := catalog.Resolve(grants); set.Has("shop.order.read") || set.Has("shop.stock.read") {
		t.Errorf("a user who left the admin group holds %v, want nothing", set.Names())
	}
}

// The admin group keeps a permanent member: one whose membership expires, or who
// is deleted, does not count.
func TestLastAdminMustBePermanent(t *testing.T) {
	ctx := t.Context()
	repo, db := setup(t)
	admin, err := repo.FindGroupByName(ctx, AdminGroup)
	if err != nil {
		t.Fatal(err)
	}
	// Start from an admin group without members (the seeded admin, say); the test's
	// transaction is rolled back, so they come back.
	if err := db.Where("group_id = ?", admin.ID).Delete(&UserGroup{}).Error; err != nil {
		t.Fatal(err)
	}
	first, _ := createUser(t, db)
	second, _ := createUser(t, db)
	soon := at(time.Hour)
	permanent := []Membership{{GroupID: admin.ID}}
	if err := repo.SetUserGroups(ctx, first, nil, permanent); err != nil {
		t.Fatal(err)
	}
	if err := repo.SetUserGroups(ctx, second, nil, []Membership{{admin.ID, &soon}}); err != nil {
		t.Fatal(err)
	}

	if err := repo.SetUserGroups(ctx, first, permanent, nil); !errors.Is(err, ErrLastAdmin) {
		t.Errorf("last permanent admin leaves, another one expires: %v, want ErrLastAdmin", err)
	}
	if err := repo.SetUserGroups(ctx, first, permanent, []Membership{{admin.ID, &soon}}); !errors.Is(err, ErrLastAdmin) {
		t.Errorf("last permanent admin made to expire: %v, want ErrLastAdmin", err)
	}
	if err := repo.LeaveAll(ctx, first); !errors.Is(err, ErrLastAdmin) {
		t.Errorf("LeaveAll of the last permanent admin: %v, want ErrLastAdmin", err)
	}

	if err := repo.SetUserGroups(ctx, second, []Membership{{admin.ID, &soon}}, permanent); err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`UPDATE "user".users SET deleted_at = now() WHERE id = ?`, second).Error; err != nil {
		t.Fatal(err)
	}
	if err := repo.SetUserGroups(ctx, first, permanent, nil); !errors.Is(err, ErrLastAdmin) {
		t.Errorf("the other permanent admin is deleted: %v, want ErrLastAdmin", err)
	}

	if err := db.Exec(`UPDATE "user".users SET deleted_at = NULL WHERE id = ?`, second).Error; err != nil {
		t.Fatal(err)
	}
	if err := repo.SetUserGroups(ctx, first, permanent, nil); err != nil {
		t.Errorf("another permanent admin remains: %v", err)
	}
}
