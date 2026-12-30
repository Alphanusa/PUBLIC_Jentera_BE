package service

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"template/internal/common"
	"template/internal/common/permission"
	authrepo "template/internal/modules/auth/repository"
	userrepo "template/internal/modules/user/repository"

	"github.com/google/uuid"
)

var testCatalog = permission.MustCatalog([]permission.Node{
	{Name: "note.note.read"},
	{Name: "note.note.delete"},
})

// root holds "*", so it passes every "not beyond your own permissions" check.
var root = testCatalog.Resolve([]permission.Grant{{Node: "*", Value: true}})

// fakeRepo keeps groups in memory and records the calls. Methods a test does not
// set up fall through to the nil embedded interface and panic.
type fakeRepo struct {
	PermissionRepository
	groups     map[uuid.UUID]*authrepo.GroupDetail
	userGroups []authrepo.MemberGroup // of every fake user
	grants     map[uuid.UUID][]permission.Grant
	version    int64
	calls      []string
	err        error    // returned by every change
	deleted    []string // the nodes DeleteGroup was given
}

func newFakeRepo(groups ...string) (*fakeRepo, map[string]uuid.UUID) {
	f := &fakeRepo{groups: map[uuid.UUID]*authrepo.GroupDetail{}, version: 1}
	ids := map[string]uuid.UUID{}
	for _, name := range groups {
		id := uuid.New()
		ids[name] = id
		f.groups[id] = &authrepo.GroupDetail{Group: authrepo.Group{ID: id, Name: name}}
	}
	return f, ids
}

func (f *fakeRepo) FindGroup(_ context.Context, id uuid.UUID) (*authrepo.GroupDetail, error) {
	g, ok := f.groups[id]
	if !ok {
		return nil, errors.New("record not found")
	}
	copy := *g
	return &copy, nil
}

func (f *fakeRepo) CountGroups(_ context.Context, ids []uuid.UUID) (int64, error) {
	var n int64
	for _, id := range ids {
		if f.groups[id] != nil {
			n++
		}
	}
	return n, nil
}

func (f *fakeRepo) change(name string) error {
	f.calls = append(f.calls, name)
	if f.err == nil {
		f.version++
	}
	return f.err
}

func (f *fakeRepo) ChainNodes(_ context.Context, ids []uuid.UUID) ([]string, error) {
	var nodes []string
	for _, id := range ids {
		g := f.groups[id]
		for _, n := range g.Permissions {
			nodes = append(nodes, n.Node)
		}
		parents, _ := f.ChainNodes(context.Background(), g.ParentIDs)
		nodes = append(nodes, parents...)
	}
	return nodes, nil
}

func (f *fakeRepo) UserGroups(context.Context, uuid.UUID) ([]authrepo.MemberGroup, error) {
	return f.userGroups, nil
}

// UserPermissions: every fake user has a permanent deny of note.note.delete.
func (f *fakeRepo) UserPermissions(context.Context, uuid.UUID) ([]authrepo.UserNode, error) {
	return []authrepo.UserNode{userNode("note.note.delete", false, nil)}, nil
}

func userNode(node string, value bool, expiresAt *time.Time) authrepo.UserNode {
	return authrepo.UserNode{NodeValue: authrepo.NodeValue{Node: node, Value: value}, ExpiresAt: expiresAt}
}

func (f *fakeRepo) FindGroupByName(_ context.Context, name string) (*authrepo.Group, error) {
	for _, g := range f.groups {
		if g.Name == name {
			return &g.Group, nil
		}
	}
	return nil, errors.New("record not found")
}

func (f *fakeRepo) SetUserPermissions(context.Context, uuid.UUID, []authrepo.UserNode, []authrepo.UserNode) error {
	return f.change("SetUserPermissions")
}

func (f *fakeRepo) CreateGroup(_ context.Context, group *authrepo.Group) error {
	f.calls = append(f.calls, "CreateGroup")
	group.ID = uuid.New()
	f.groups[group.ID] = &authrepo.GroupDetail{Group: *group}
	return nil
}

func (f *fakeRepo) UpdateGroup(context.Context, *authrepo.Group) error {
	f.calls = append(f.calls, "UpdateGroup")
	return nil
}
func (f *fakeRepo) DeleteGroup(_ context.Context, _ uuid.UUID, nodes []string) error {
	f.deleted = nodes
	return f.change("DeleteGroup")
}
func (f *fakeRepo) SetGroupPermissions(context.Context, uuid.UUID, []authrepo.NodeValue, []authrepo.NodeValue) error {
	return f.change("SetGroupPermissions")
}
func (f *fakeRepo) SetGroupParents(context.Context, uuid.UUID, []uuid.UUID, []uuid.UUID) error {
	return f.change("SetGroupParents")
}
func (f *fakeRepo) SetUserGroups(context.Context, uuid.UUID, []authrepo.Membership, []authrepo.Membership) error {
	return f.change("SetUserGroups")
}
func (f *fakeRepo) PermissionVersion(context.Context) (int64, error) {
	f.calls = append(f.calls, "PermissionVersion")
	return f.version, nil
}
func (f *fakeRepo) NearestExpiry(context.Context, uuid.UUID) (*time.Time, error) {
	f.calls = append(f.calls, "NearestExpiry")
	return nil, nil
}

// UserGrants returns the grants set for the user, or note.* for good.
func (f *fakeRepo) UserGrants(_ context.Context, userID uuid.UUID) ([]permission.Grant, error) {
	f.calls = append(f.calls, "UserGrants")
	if grants, ok := f.grants[userID]; ok {
		return grants, nil
	}
	return []permission.Grant{{Node: "note.*", Value: true, Depth: 1}}, nil
}

type fakeUsers struct{}

func (fakeUsers) FindByID(_ context.Context, id uuid.UUID) (*userrepo.User, error) {
	return &userrepo.User{BaseModel: common.BaseModel{ID: id}}, nil
}

func newTestPermissions(repo *fakeRepo) *Permissions {
	return NewPermissions(repo, fakeUsers{}, &fakeAudit{}, testCatalog, time.Hour)
}

func isConflict(err error) bool {
	var c *common.ConflictError
	return errors.As(err, &c)
}

func validationFields(err error) []string {
	var v *common.ValidationError
	if !errors.As(err, &v) {
		return nil
	}
	var out []string
	for _, f := range v.Errors {
		out = append(out, f.Field+":"+f.Rule)
	}
	return out
}

func TestBuiltInGroupsAreProtected(t *testing.T) {
	repo, ids := newFakeRepo(authrepo.AdminGroup, authrepo.DefaultGroup, "editors")
	p := newTestPermissions(repo)

	if _, err := p.SetGroupPermissions(context.Background(), root, ids[authrepo.AdminGroup], nil); !isConflict(err) {
		t.Errorf("change the admin group's nodes: err = %v, want a ConflictError", err)
	}
	if _, err := p.SetGroupParents(context.Background(), root, ids[authrepo.AdminGroup], []uuid.UUID{ids["editors"]}); !isConflict(err) {
		t.Errorf("give the admin group a parent: err = %v, want a ConflictError", err)
	}
	for _, name := range []string{authrepo.AdminGroup, authrepo.DefaultGroup} {
		if err := p.DeleteGroup(context.Background(), root, ids[name]); !isConflict(err) {
			t.Errorf("delete %s: err = %v, want a ConflictError", name, err)
		}
		if _, err := p.UpdateGroup(context.Background(), ids[name], name+"2", ""); !isConflict(err) {
			t.Errorf("rename %s: err = %v, want a ConflictError", name, err)
		}
	}
	if len(repo.calls) != 0 {
		t.Errorf("refused changes reached the repository: %v", repo.calls)
	}

	if _, err := p.UpdateGroup(context.Background(), ids[authrepo.DefaultGroup], authrepo.DefaultGroup, "new description"); err != nil {
		t.Errorf("describe the default group: err = %v, want nil", err)
	}
	if err := p.DeleteGroup(context.Background(), root, ids["editors"]); err != nil {
		t.Errorf("delete a group: err = %v, want nil", err)
	}
}

func TestSetGroupPermissionsValidatesNodes(t *testing.T) {
	repo, ids := newFakeRepo("editors")
	p := newTestPermissions(repo)

	_, err := p.SetGroupPermissions(context.Background(), root, ids["editors"], []authrepo.NodeValue{
		{Node: "note.note.reed", Value: true},
		{Node: "note.*", Value: true},
		{Node: "note.*", Value: false},
		{Node: "audit.*", Value: true},
	})
	want := []string{"permissions[0].node:permission_node", "permissions[2].node:unique", "permissions[3].node:permission_node"}
	if got := validationFields(err); !slices.Equal(got, want) {
		t.Errorf("fields = %v, want %v (err %v)", got, want, err)
	}
	if len(repo.calls) != 0 {
		t.Errorf("invalid nodes reached the repository: %v", repo.calls)
	}
}

func TestRepositoryRefusalsBecomeClientErrors(t *testing.T) {
	repo, ids := newFakeRepo("editors", "leads")
	p := newTestPermissions(repo)

	repo.err = authrepo.ErrLastAdmin
	if _, err := p.SetUserGroups(context.Background(), root, uuid.New(), nil); !isConflict(err) {
		t.Errorf("last admin: err = %v, want a ConflictError", err)
	}
	repo.err = authrepo.ErrParentCycle
	_, err := p.SetGroupParents(context.Background(), root, ids["editors"], []uuid.UUID{ids["leads"]})
	if got := validationFields(err); !slices.Equal(got, []string{"parent_ids:acyclic"}) {
		t.Errorf("parent cycle: fields = %v, want [parent_ids:acyclic] (err %v)", got, err)
	}
	repo.err = authrepo.ErrStale
	if _, err := p.SetUserGroups(context.Background(), root, uuid.New(), nil); !isConflict(err) {
		t.Errorf("stale list: err = %v, want a ConflictError", err)
	}
	if err := p.DeleteGroup(context.Background(), root, ids["leads"]); !isConflict(err) {
		t.Errorf("delete a group whose nodes changed: err = %v, want a ConflictError", err)
	}
	repo.err = authrepo.ErrParentDepth
	_, err = p.SetGroupParents(context.Background(), root, ids["editors"], []uuid.UUID{ids["leads"]})
	if got := validationFields(err); !slices.Equal(got, []string{"parent_ids:max_depth"}) {
		t.Errorf("chain too deep: fields = %v, want [parent_ids:max_depth] (err %v)", got, err)
	}
	repo.err = nil
	_, err = p.SetGroupParents(context.Background(), root, ids["editors"], []uuid.UUID{uuid.New()})
	if got := validationFields(err); !slices.Equal(got, []string{"parent_ids:exists"}) {
		t.Errorf("unknown parent: fields = %v, want [parent_ids:exists] (err %v)", got, err)
	}
}

// DeleteGroup gives the repository the nodes it checked, the group's and its
// parents', which the repository compares again under the version lock.
func TestDeleteGroupPassesTheCheckedNodes(t *testing.T) {
	repo, ids := newFakeRepo("leads", "editors")
	repo.groups[ids["leads"]].Permissions = []authrepo.NodeValue{{Node: "note.note.read", Value: true}}
	repo.groups[ids["editors"]].Permissions = []authrepo.NodeValue{{Node: "note.note.delete", Value: false}}
	repo.groups[ids["editors"]].ParentIDs = []uuid.UUID{ids["leads"]}
	p := newTestPermissions(repo)

	if err := p.DeleteGroup(context.Background(), root, ids["editors"]); err != nil {
		t.Fatal(err)
	}
	checked, _ := repo.ChainNodes(context.Background(), []uuid.UUID{ids["editors"]})
	if len(checked) != 2 || !slices.Equal(repo.deleted, checked) {
		t.Errorf("DeleteGroup gave the repository %v, want the nodes checked, %v", repo.deleted, checked)
	}
}

func TestSetUserGroupsRefusesARepeatedGroup(t *testing.T) {
	repo, ids := newFakeRepo("editors")
	p := newTestPermissions(repo)

	_, err := p.SetUserGroups(context.Background(), root, uuid.New(), []authrepo.Membership{{GroupID: ids["editors"]}, {GroupID: ids["editors"]}})
	if got := validationFields(err); !slices.Equal(got, []string{"groups[1].id:unique"}) {
		t.Errorf("fields = %v, want [groups[1].id:unique] (err %v)", got, err)
	}
	_, err = p.SetUserGroups(context.Background(), root, uuid.New(), []authrepo.Membership{{GroupID: uuid.New()}})
	if got := validationFields(err); !slices.Equal(got, []string{"groups:exists"}) {
		t.Errorf("unknown group: fields = %v, want [groups:exists] (err %v)", got, err)
	}
	if len(repo.calls) != 0 {
		t.Errorf("refused changes reached the repository: %v", repo.calls)
	}
}

func TestChangesRefreshTheCachedVersion(t *testing.T) {
	repo, ids := newFakeRepo("editors")
	p := newTestPermissions(repo)

	before, _ := p.CurrentVersion()
	if _, err := p.SetGroupPermissions(context.Background(), root, ids["editors"], []authrepo.NodeValue{{Node: "note.*", Value: true}}); err != nil {
		t.Fatal(err)
	}
	// The TTL is an hour, so only the invalidation makes this read the database.
	if after, _ := p.CurrentVersion(); after != before+1 {
		t.Errorf("version after a change = %d, want %d", after, before+1)
	}
}

func TestEffectiveReadsTheVersionAndExpiryBeforeTheGrants(t *testing.T) {
	repo, _ := newFakeRepo()
	p := newTestPermissions(repo)

	perms, version, err := p.Effective(context.Background(), uuid.New())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(repo.calls, []string{"PermissionVersion", "NearestExpiry", "UserGrants"}) {
		t.Errorf("calls = %v, want the version, then the nearest expiry, then the grants", repo.calls)
	}
	if version != repo.version || !perms.Has("note.note.read", "note.note.delete") {
		t.Errorf("Effective = %v, %d; want both nodes at version %d", perms.Names(), version, repo.version)
	}
}

func isExceeds(err error) bool {
	var f *common.ForbiddenError
	return errors.As(err, &f) && f.Code == "exceeds_own_permissions"
}

func TestNoGrantingBeyondYourOwnPermissions(t *testing.T) {
	repo, ids := newFakeRepo("readers", "deleters", authrepo.DefaultGroup)
	repo.groups[ids["readers"]].Permissions = []authrepo.NodeValue{{Node: "note.note.read", Value: true}}
	repo.groups[ids["deleters"]].Permissions = []authrepo.NodeValue{{Node: "note.note.delete", Value: true}}
	p := newTestPermissions(repo)
	reader := testCatalog.Resolve([]permission.Grant{{Node: "note.note.read", Value: true}})
	user := uuid.New() // the fake gives every user note.* (and a direct deny of delete)
	tomorrow := time.Now().Add(24 * time.Hour)

	refused := map[string]func() error{
		"flip a deny of a node they lack to an allow": func() error {
			_, err := p.SetUserPermissions(context.Background(), reader, user, []authrepo.UserNode{userNode("note.note.delete", true, nil)})
			return err
		},
		"give a deny of a node they lack an expiry": func() error {
			_, err := p.SetUserPermissions(context.Background(), reader, user, []authrepo.UserNode{userNode("note.note.delete", false, &tomorrow)})
			return err
		},
		"add a wildcard wider than theirs": func() error {
			_, err := p.SetGroupPermissions(context.Background(), reader, ids["readers"], []authrepo.NodeValue{{Node: "note.*", Value: true}})
			return err
		},
		"revoke a deny of a node they lack": func() error {
			_, err := p.SetUserPermissions(context.Background(), reader, user, nil)
			return err
		},
		"join a group with a node they lack": func() error {
			_, err := p.SetUserGroups(context.Background(), reader, user, []authrepo.Membership{{GroupID: ids["deleters"]}})
			return err
		},
		"give a membership in such a group an expiry": func() error {
			repo.userGroups = []authrepo.MemberGroup{{Group: repo.groups[ids["deleters"]].Group}}
			defer func() { repo.userGroups = nil }()
			_, err := p.SetUserGroups(context.Background(), reader, user, []authrepo.Membership{{GroupID: ids["deleters"], ExpiresAt: &tomorrow}})
			return err
		},
		"inherit from such a group": func() error {
			_, err := p.SetGroupParents(context.Background(), reader, ids["readers"], []uuid.UUID{ids["deleters"]})
			return err
		},
		"delete such a group":               func() error { return p.DeleteGroup(context.Background(), reader, ids["deleters"]) },
		"create a user in such a group":     func() error { return p.CanAssign(context.Background(), reader, []uuid.UUID{ids["deleters"]}) },
		"manage a user with more than them": func() error { return p.CanManage(context.Background(), reader, user) },
		"create a user in a default group with more than them": func() error {
			repo.groups[ids[authrepo.DefaultGroup]].Permissions = []authrepo.NodeValue{{Node: "note.*", Value: true}}
			defer func() { repo.groups[ids[authrepo.DefaultGroup]].Permissions = nil }()
			return p.CanAssign(context.Background(), reader, nil)
		},
	}
	for name, try := range refused {
		repo.calls = nil
		err := try()
		if !isExceeds(err) {
			t.Errorf("%s: err = %v, want a ForbiddenError exceeds_own_permissions", name, err)
		}
		for _, c := range repo.calls {
			if strings.HasPrefix(c, "Set") || c == "DeleteGroup" {
				t.Errorf("%s: the refused change reached the repository (%s)", name, c)
			}
		}
	}

	// Within their own permissions, the same reader may act.
	if _, err := p.SetGroupPermissions(context.Background(), reader, ids["readers"], []authrepo.NodeValue{{Node: "note.note.read", Value: true}}); err != nil {
		t.Errorf("keep a node they hold: err = %v, want nil", err)
	}
	if _, err := p.SetUserPermissions(context.Background(), reader, user, []authrepo.UserNode{userNode("note.note.delete", false, nil), userNode("note.note.read", true, &tomorrow)}); err != nil {
		t.Errorf("leave an existing deny alone and add a held node until tomorrow: err = %v, want nil", err)
	}
	if _, err := p.SetUserGroups(context.Background(), reader, user, []authrepo.Membership{{GroupID: ids["readers"], ExpiresAt: &tomorrow}}); err != nil {
		t.Errorf("join a group within their permissions until tomorrow: err = %v, want nil", err)
	}
	repo.userGroups = []authrepo.MemberGroup{{Group: repo.groups[ids["deleters"]].Group, ExpiresAt: &tomorrow}}
	sameInstant := tomorrow.UTC()
	if _, err := p.SetUserGroups(context.Background(), reader, user, []authrepo.Membership{{GroupID: ids["deleters"], ExpiresAt: &sameInstant}, {GroupID: ids["readers"]}}); err != nil {
		t.Errorf("leave a group they lack as it is and join one they hold: err = %v, want nil", err)
	}
	repo.userGroups = nil
	if err := p.CanAssign(context.Background(), reader, nil); err != nil {
		t.Errorf("create a user in a default group within their permissions: err = %v, want nil", err)
	}
}

// A grant never outlasts the access of whoever gives it: a temporary admin may
// give access until their own ends, but not for longer, nor for good, and may not
// change what never ends (a group's nodes), nor take over a user whose access
// lasts longer than theirs.
func TestNoGrantOutlastsTheGrantersAccess(t *testing.T) {
	repo, ids := newFakeRepo(authrepo.AdminGroup, "readers")
	repo.groups[ids[authrepo.AdminGroup]].Permissions = []authrepo.NodeValue{{Node: "*", Value: true}}
	repo.groups[ids["readers"]].Permissions = []authrepo.NodeValue{{Node: "note.note.read", Value: true}}
	p := newTestPermissions(repo)
	tomorrow := time.Now().Add(24 * time.Hour).Truncate(time.Second)
	nextWeek := tomorrow.Add(6 * 24 * time.Hour)
	// The caller is in the admin group until tomorrow: their access token allows
	// everything, and so do their grants, until tomorrow.
	caller, user, temporary := uuid.New(), uuid.New(), uuid.New()
	ctx := common.WithUserID(context.Background(), caller)
	repo.grants = map[uuid.UUID][]permission.Grant{
		caller:    {{Node: "*", Value: true, Depth: 1, ExpiresAt: &tomorrow}},
		temporary: {{Node: "note.*", Value: true, Depth: 1, ExpiresAt: &tomorrow}},
	}
	actor := testCatalog.Resolve(repo.grants[caller])
	adminUntil := func(until *time.Time) []authrepo.Membership {
		return []authrepo.Membership{{GroupID: ids[authrepo.AdminGroup], ExpiresAt: until}}
	}
	deny := userNode("note.note.delete", false, nil) // every fake user has it, for good

	refused := map[string]func() error{
		"make themselves an admin for good": func() error {
			repo.userGroups = []authrepo.MemberGroup{{Group: repo.groups[ids[authrepo.AdminGroup]].Group, ExpiresAt: &tomorrow}}
			defer func() { repo.userGroups = nil }()
			_, err := p.SetUserGroups(ctx, actor, caller, adminUntil(nil))
			return err
		},
		"make another user an admin for good": func() error {
			_, err := p.SetUserGroups(ctx, actor, user, adminUntil(nil))
			return err
		},
		"make another user an admin beyond their own expiry": func() error {
			_, err := p.SetUserGroups(ctx, actor, user, adminUntil(&nextWeek))
			return err
		},
		"give a node for good": func() error {
			_, err := p.SetUserPermissions(ctx, actor, user, []authrepo.UserNode{deny, userNode("note.note.read", true, nil)})
			return err
		},
		"lift a deny that is for good": func() error {
			_, err := p.SetUserPermissions(ctx, actor, user, nil)
			return err
		},
		"change a group's nodes": func() error {
			_, err := p.SetGroupPermissions(ctx, actor, ids["readers"], []authrepo.NodeValue{{Node: "note.*", Value: true}})
			return err
		},
		"give a group a parent": func() error {
			_, err := p.SetGroupParents(ctx, actor, ids["readers"], []uuid.UUID{ids[authrepo.AdminGroup]})
			return err
		},
		"delete a group":                        func() error { return p.DeleteGroup(ctx, actor, ids["readers"]) },
		"create a user in a group":              func() error { return p.CanAssign(ctx, actor, []uuid.UUID{ids["readers"]}) },
		"take over a user with access for good": func() error { return p.CanManage(ctx, actor, user) },
	}
	for name, try := range refused {
		repo.calls = nil
		if err := try(); !isExceeds(err) {
			t.Errorf("%s: err = %v, want a ForbiddenError exceeds_own_permissions", name, err)
		}
		for _, c := range repo.calls {
			if strings.HasPrefix(c, "Set") || c == "DeleteGroup" {
				t.Errorf("%s: the refused change reached the repository (%s)", name, c)
			}
		}
	}

	// Until their own access ends, they may.
	if _, err := p.SetUserGroups(ctx, actor, user, adminUntil(&tomorrow)); err != nil {
		t.Errorf("make another user an admin until their own expiry: err = %v, want nil", err)
	}
	if _, err := p.SetUserPermissions(ctx, actor, user, []authrepo.UserNode{deny, userNode("note.note.read", true, &tomorrow)}); err != nil {
		t.Errorf("give a node until their own expiry: err = %v, want nil", err)
	}
	if err := p.CanManage(ctx, actor, temporary); err != nil {
		t.Errorf("take over a user whose access ends when theirs does: err = %v, want nil", err)
	}

	// An admin for good is not limited.
	repo.grants[caller] = []permission.Grant{{Node: "*", Value: true, Depth: 1}}
	if _, err := p.SetUserGroups(ctx, actor, user, adminUntil(nil)); err != nil {
		t.Errorf("an admin for good makes another user one: err = %v, want nil", err)
	}
	if err := p.CanManage(ctx, actor, user); err != nil {
		t.Errorf("an admin for good takes over a user: err = %v, want nil", err)
	}
}
