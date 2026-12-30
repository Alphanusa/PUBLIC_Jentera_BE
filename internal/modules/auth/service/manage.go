package service

import (
	"context"
	"fmt"
	"slices"
	"time"

	"template/internal/common"
	"template/internal/common/permission"
	"template/internal/common/types"
	authrepo "template/internal/modules/auth/repository"

	"github.com/google/uuid"
)

// UserAccess is what decides a user's permissions: their groups, the nodes given
// to them directly, and the result. Expired groups and nodes are left out.
type UserAccess struct {
	Groups      []authrepo.MemberGroup `json:"groups"`
	Permissions []authrepo.UserNode    `json:"permissions"`
	Effective   []string               `json:"effective"`
}

func builtin(name string) bool {
	return name == authrepo.AdminGroup || name == authrepo.DefaultGroup
}

// The permission API lets a user grant or revoke only what they hold themselves,
// like Kubernetes RBAC, and only for as long as they hold it: a temporary admin
// cannot make anyone, themselves included, a permanent one. actor is the caller's
// permissions now (from their access token); how long the caller keeps them is
// read from their grants. Permanent members of the admin group pass every check.

// change is a node or wildcard whose grant a change adds, removes, or alters, and
// until when the change has an effect: the later of the grant's expiries before
// and after it, nil when either is permanent (as group nodes always are).
type change struct {
	node  string
	until *time.Time
}

// later returns the later of two expiries; nil (permanent) is later than any.
func later(a, b *time.Time) *time.Time {
	if a == nil || b == nil {
		return nil
	}
	if a.After(*b) {
		return a
	}
	return b
}

// lasting returns the nodes as changes that last until until.
func lasting(nodes []string, until *time.Time) []change {
	out := make([]change, len(nodes))
	for i, n := range nodes {
		out[i] = change{node: n, until: until}
	}
	return out
}

// heldUntil resolves what the grants still allow right before until: the grants
// that end at until or later, or never. With until nil it keeps only the grants
// that never end, so the result is what is held for good.
//
// Dropping the grants that end before until is safe because grants have no start
// time: a grant kept here counts from now until then. A deny that is dropped is
// one that counts now, so a node it denies is already refused by the check of the
// caller's current permissions (the first loop of exceeds, and the first check of
// CanManage); a node allowed both now and right before until passes. It does not
// see a node that is lost and regained in between (an allow that ends before a
// deny does), which needs two grants of the caller ending at different times.
func (p *Permissions) heldUntil(grants []permission.Grant, until *time.Time) permission.Set {
	var kept []permission.Grant
	for _, g := range grants {
		if g.ExpiresAt == nil || until != nil && !g.ExpiresAt.Before(*until) {
			kept = append(kept, g)
		}
	}
	return p.catalog.Resolve(kept)
}

func exceedsError(reason string) error {
	return &common.ForbiddenError{Code: "exceeds_own_permissions", Reason: reason}
}

// exceeds returns a *common.ForbiddenError when the caller lacks a node that one
// of the changes matches (a wildcard matches several), now (actor) or right
// before the change stops having an effect (their grants): a change until E needs
// the node until E, and a permanent one needs it for good.
func (p *Permissions) exceeds(ctx context.Context, actor permission.Set, changes []change) error {
	for _, c := range changes {
		if node := actor.Missing(c.node); node != "" {
			return exceedsError(fmt.Sprintf("You cannot grant or revoke %s because you do not have it", node))
		}
	}
	if len(changes) == 0 {
		return nil
	}
	grants, err := p.repo.UserGrants(ctx, common.UserID(ctx))
	if err != nil {
		return err
	}
	for _, c := range changes {
		if node := p.heldUntil(grants, c.until).Missing(c.node); node != "" {
			return exceedsError(fmt.Sprintf("You cannot grant or revoke %s for longer than you have it", node))
		}
	}
	return nil
}

// changedNodes returns the nodes whose grant is added, removed, or flipped
// between a group's old and new nodes. Revoking a deny can grant as much as adding
// an allow, so every change counts, not only new allows. A group's nodes never
// expire, so every change is permanent.
func changedNodes(old, new []authrepo.NodeValue) []change {
	before := make(map[string]bool, len(old))
	for _, n := range old {
		before[n.Node] = n.Value
	}
	var changed []string
	after := make(map[string]bool, len(new))
	for _, n := range new {
		after[n.Node] = n.Value
		if v, ok := before[n.Node]; !ok || v != n.Value {
			changed = append(changed, n.Node)
		}
	}
	for _, n := range old {
		if _, ok := after[n.Node]; !ok {
			changed = append(changed, n.Node)
		}
	}
	return lasting(changed, nil)
}

// changedUserNodes is changedNodes for a user's own nodes, where a new expiry
// also counts: extending a node grants it for longer, shortening it revokes it.
// Each change lasts until the later of the node's old and new expiry.
func changedUserNodes(old, new []authrepo.UserNode) []change {
	before := make(map[string]authrepo.UserNode, len(old))
	for _, n := range old {
		before[n.Node] = n
	}
	var changed []change
	after := make(map[string]bool, len(new))
	for _, n := range new {
		after[n.Node] = true
		o, ok := before[n.Node]
		switch {
		case !ok:
			changed = append(changed, change{n.Node, n.ExpiresAt})
		case o.Value != n.Value || !authrepo.SameExpiry(o.ExpiresAt, n.ExpiresAt):
			changed = append(changed, change{n.Node, later(o.ExpiresAt, n.ExpiresAt)})
		}
	}
	for _, n := range old {
		if !after[n.Node] {
			changed = append(changed, change{n.Node, n.ExpiresAt})
		}
	}
	return changed
}

// changedGroups returns the groups in only one of old and new.
func changedGroups(old, new []uuid.UUID) []uuid.UUID {
	var changed []uuid.UUID
	for _, id := range new {
		if !slices.Contains(old, id) {
			changed = append(changed, id)
		}
	}
	for _, id := range old {
		if !slices.Contains(new, id) {
			changed = append(changed, id)
		}
	}
	return changed
}

// changedMemberships returns the groups joined, left, or given another expiry
// between old and new, each with the later of its old and new expiry: until then
// the change has an effect.
func changedMemberships(old, new []authrepo.Membership) []authrepo.Membership {
	before := make(map[uuid.UUID]*time.Time, len(old))
	for _, g := range old {
		before[g.GroupID] = g.ExpiresAt
	}
	var changed []authrepo.Membership
	after := make(map[uuid.UUID]bool, len(new))
	for _, g := range new {
		after[g.GroupID] = true
		expiresAt, ok := before[g.GroupID]
		switch {
		case !ok:
			changed = append(changed, g)
		case !authrepo.SameExpiry(expiresAt, g.ExpiresAt):
			changed = append(changed, authrepo.Membership{GroupID: g.GroupID, ExpiresAt: later(expiresAt, g.ExpiresAt)})
		}
	}
	for _, g := range old {
		if !after[g.GroupID] {
			changed = append(changed, g)
		}
	}
	return changed
}

// groupChanges returns the nodes of the groups, with their parents' nodes, as
// changes that last until until: what a user gains or loses by joining or leaving
// them.
func (p *Permissions) groupChanges(ctx context.Context, groupIDs []uuid.UUID, until *time.Time) ([]change, error) {
	nodes, err := p.repo.ChainNodes(ctx, groupIDs)
	if err != nil {
		return nil, err
	}
	return lasting(nodes, until), nil
}

// exceedsGroups refuses when a permanent change to the groups (their nodes, their
// parents, or joining them for good) would change a node the actor does not hold
// for good, counting the groups' parents.
func (p *Permissions) exceedsGroups(ctx context.Context, actor permission.Set, groupIDs []uuid.UUID) error {
	changes, err := p.groupChanges(ctx, groupIDs, nil)
	if err != nil {
		return err
	}
	return p.exceeds(ctx, actor, changes)
}

// CanAssign refuses (*common.ForbiddenError) when the groups hold a node, directly
// or through their parents, that actor does not hold for good. For creating users,
// who join groupIDs or, when it is empty, the default group, for good: the creator
// sets their password, so the new user must not have more than the creator.
func (p *Permissions) CanAssign(ctx context.Context, actor permission.Set, groupIDs []uuid.UUID) error {
	groupIDs, err := p.NewUserGroups(ctx, groupIDs)
	if err != nil {
		return err
	}
	return p.exceedsGroups(ctx, actor, groupIDs)
}

// CanManage refuses (*common.ForbiddenError) when the user holds a permission
// that actor does not, now or later: actor may not delete them or replace their
// password or email, which would give actor the user's access for as long as the
// user has it. The user's access only changes when one of their grants ends, so
// the caller must hold what the user holds right before each of those ends, and
// what the user holds for good.
func (p *Permissions) CanManage(ctx context.Context, actor permission.Set, userID uuid.UUID) error {
	target, err := p.repo.UserGrants(ctx, userID)
	if err != nil {
		return err
	}
	if node := actor.MissingOf(p.catalog.Resolve(target)); node != "" {
		return exceedsError(fmt.Sprintf("You cannot manage this user because they have %s and you do not", node))
	}
	caller, err := p.repo.UserGrants(ctx, common.UserID(ctx))
	if err != nil {
		return err
	}
	ends := []*time.Time{nil}
	for _, g := range target {
		if g.ExpiresAt != nil {
			ends = append(ends, g.ExpiresAt)
		}
	}
	for _, until := range ends {
		if node := p.heldUntil(caller, until).MissingOf(p.heldUntil(target, until)); node != "" {
			return exceedsError(fmt.Sprintf("You cannot manage this user because they have %s for longer than you do", node))
		}
	}
	return nil
}

// Nodes returns the catalog: every node a module checks, with its description.
func (p *Permissions) Nodes() []permission.Node {
	return p.catalog.Nodes()
}

// ListGroups returns every group with its nodes and parents.
func (p *Permissions) ListGroups(ctx context.Context) ([]authrepo.GroupDetail, error) {
	return p.repo.ListGroups(ctx)
}

// GetGroup returns a group with its nodes and parents.
func (p *Permissions) GetGroup(ctx context.Context, id uuid.UUID) (*authrepo.GroupDetail, error) {
	return p.repo.FindGroup(ctx, id)
}

// record writes an audit entry of a change made by the caller of the request;
// target is the user it affected, or uuid.Nil for a group.
func (p *Permissions) record(ctx context.Context, action string, target uuid.UUID, details map[string]any) {
	p.audit.Record(ctx, action, common.UserID(ctx), target, details)
}

// CreateGroup creates an empty group.
func (p *Permissions) CreateGroup(ctx context.Context, name, description string) (*authrepo.GroupDetail, error) {
	group := authrepo.Group{Name: name, Description: description}
	if err := p.repo.CreateGroup(ctx, &group); err != nil {
		return nil, err
	}
	p.record(ctx, "auth.group_created", uuid.Nil, map[string]any{"group_id": group.ID, "name": name})
	return p.repo.FindGroup(ctx, group.ID)
}

// UpdateGroup renames a group or changes its description. Built-in groups keep
// their names. An update that changes neither is not recorded.
func (p *Permissions) UpdateGroup(ctx context.Context, id uuid.UUID, name, description string) (*authrepo.GroupDetail, error) {
	group, err := p.repo.FindGroup(ctx, id)
	if err != nil {
		return nil, err
	}
	if builtin(group.Name) && name != group.Name {
		return nil, &common.ConflictError{Reason: fmt.Sprintf("the built-in group %q cannot be renamed", group.Name)}
	}
	details := map[string]any{"group_id": id, "name": name}
	var changed []string
	if name != group.Name {
		changed = append(changed, "name")
		details["old_name"] = group.Name
	}
	if description != group.Description {
		changed = append(changed, "description")
	}
	details["changed"] = changed
	group.Name, group.Description = name, description
	if err := p.repo.UpdateGroup(ctx, &group.Group); err != nil {
		return nil, err
	}
	if len(changed) > 0 {
		p.record(ctx, "auth.group_updated", uuid.Nil, details)
	}
	return p.repo.FindGroup(ctx, id)
}

// DeleteGroup deletes a group; its members and child groups lose its nodes and
// its parents' nodes, so actor must hold them all for good. When those nodes
// change between the check and the delete, the delete is refused
// (*common.ConflictError). Built-in groups cannot be deleted.
func (p *Permissions) DeleteGroup(ctx context.Context, actor permission.Set, id uuid.UUID) error {
	group, err := p.repo.FindGroup(ctx, id)
	if err != nil {
		return err
	}
	if builtin(group.Name) {
		return &common.ConflictError{Reason: fmt.Sprintf("the built-in group %q cannot be deleted", group.Name)}
	}
	nodes, err := p.repo.ChainNodes(ctx, []uuid.UUID{id})
	if err != nil {
		return err
	}
	if err := p.exceeds(ctx, actor, lasting(nodes, nil)); err != nil {
		return err
	}
	if err := p.changed(p.repo.DeleteGroup(ctx, id, nodes)); err != nil {
		return err
	}
	p.record(ctx, "auth.group_deleted", uuid.Nil, map[string]any{"group_id": id, "name": group.Name})
	return nil
}

// checkNodes returns a *common.ValidationError for nodes that are not in the
// catalog, wildcards that match nothing, and repeated nodes.
func (p *Permissions) checkNodes(nodes []authrepo.NodeValue) error {
	var fields []types.FieldError
	seen := map[string]bool{}
	for i, n := range nodes {
		field := fmt.Sprintf("permissions[%d].node", i)
		switch {
		case p.catalog.CheckGrant(n.Node) != nil:
			fields = append(fields, types.FieldError{Field: field, Rule: "permission_node"})
		case seen[n.Node]:
			fields = append(fields, types.FieldError{Field: field, Rule: "unique"})
		}
		seen[n.Node] = true
	}
	if fields != nil {
		return &common.ValidationError{Errors: fields}
	}
	return nil
}

// SetGroupPermissions replaces a group's nodes; actor must hold every node that
// is added, removed, or flipped, for good, as a group's nodes do not expire. The
// admin group always holds exactly "*", so its nodes cannot be changed.
func (p *Permissions) SetGroupPermissions(ctx context.Context, actor permission.Set, id uuid.UUID, nodes []authrepo.NodeValue) (*authrepo.GroupDetail, error) {
	group, err := p.repo.FindGroup(ctx, id)
	if err != nil {
		return nil, err
	}
	if group.Name == authrepo.AdminGroup {
		return nil, &common.ConflictError{Reason: `the admin group always holds "*"; its permissions cannot be changed`}
	}
	if err := p.checkNodes(nodes); err != nil {
		return nil, err
	}
	if err := p.exceeds(ctx, actor, changedNodes(group.Permissions, nodes)); err != nil {
		return nil, err
	}
	if err := p.changed(p.repo.SetGroupPermissions(ctx, id, group.Permissions, nodes)); err != nil {
		return nil, err
	}
	p.record(ctx, "auth.group_nodes_set", uuid.Nil, map[string]any{"group_id": id, "name": group.Name, "permissions": nodes})
	return p.repo.FindGroup(ctx, id)
}

// SetGroupParents replaces the groups a group inherits from; actor must hold the
// nodes of every parent added or removed (with their own parents) for good. Unknown
// groups, parents that would make the group inherit from itself, chains longer
// than authrepo.MaxGroupDepth, and parents for the admin group are refused.
func (p *Permissions) SetGroupParents(ctx context.Context, actor permission.Set, id uuid.UUID, parentIDs []uuid.UUID) (*authrepo.GroupDetail, error) {
	group, err := p.repo.FindGroup(ctx, id)
	if err != nil {
		return nil, err
	}
	// The admin group holds "*" and nothing else; its members hold every node
	// whatever a parent would deny, so it inherits nothing.
	if group.Name == authrepo.AdminGroup {
		return nil, &common.ConflictError{Reason: "the admin group cannot inherit from other groups"}
	}
	parentIDs = unique(parentIDs)
	if err := p.checkGroupIDs(ctx, parentIDs, "parent_ids"); err != nil {
		return nil, err
	}
	if err := p.exceedsGroups(ctx, actor, changedGroups(group.ParentIDs, parentIDs)); err != nil {
		return nil, err
	}
	if err := p.changed(p.repo.SetGroupParents(ctx, id, group.ParentIDs, parentIDs)); err != nil {
		return nil, err
	}
	p.record(ctx, "auth.group_parents_set", uuid.Nil, map[string]any{"group_id": id, "name": group.Name, "parent_ids": parentIDs})
	return p.repo.FindGroup(ctx, id)
}

// UserAccess returns a user's groups, direct nodes, and effective permissions.
func (p *Permissions) UserAccess(ctx context.Context, userID uuid.UUID) (*UserAccess, error) {
	if _, err := p.users.FindByID(ctx, userID); err != nil {
		return nil, err
	}
	groups, err := p.repo.UserGroups(ctx, userID)
	if err != nil {
		return nil, err
	}
	nodes, err := p.repo.UserPermissions(ctx, userID)
	if err != nil {
		return nil, err
	}
	effective, _, err := p.Effective(ctx, userID)
	if err != nil {
		return nil, err
	}
	return &UserAccess{Groups: groups, Permissions: nodes, Effective: effective.Names()}, nil
}

// SetUserGroups replaces a user's groups; actor must hold the nodes of every
// group joined, left, or given another expiry (with their parents), until the
// later of the membership's old and new expiry (for good when either is
// permanent). Expiries must be in the future; the controller checks them. The admin group's last
// permanent member cannot leave it or give their membership an expiry.
func (p *Permissions) SetUserGroups(ctx context.Context, actor permission.Set, userID uuid.UUID, groups []authrepo.Membership) (*UserAccess, error) {
	if _, err := p.users.FindByID(ctx, userID); err != nil {
		return nil, err
	}
	ids := make([]uuid.UUID, len(groups))
	for i, g := range groups {
		if slices.Contains(ids[:i], g.GroupID) {
			return nil, &common.ValidationError{Errors: []types.FieldError{{Field: fmt.Sprintf("groups[%d].id", i), Rule: "unique"}}}
		}
		ids[i] = g.GroupID
	}
	if err := p.checkGroupIDs(ctx, ids, "groups"); err != nil {
		return nil, err
	}
	current, err := p.repo.UserGroups(ctx, userID)
	if err != nil {
		return nil, err
	}
	before := make([]authrepo.Membership, len(current))
	for i, g := range current {
		before[i] = authrepo.Membership{GroupID: g.ID, ExpiresAt: g.ExpiresAt}
	}
	var changes []change
	for _, m := range changedMemberships(before, groups) {
		c, err := p.groupChanges(ctx, []uuid.UUID{m.GroupID}, m.ExpiresAt)
		if err != nil {
			return nil, err
		}
		changes = append(changes, c...)
	}
	if err := p.exceeds(ctx, actor, changes); err != nil {
		return nil, err
	}
	if err := p.changed(p.repo.SetUserGroups(ctx, userID, before, groups)); err != nil {
		return nil, err
	}
	memberships := make([]map[string]any, len(groups))
	for i, g := range groups {
		memberships[i] = map[string]any{"group_id": g.GroupID, "expires_at": g.ExpiresAt}
	}
	p.record(ctx, "auth.user_groups_set", userID, map[string]any{"groups": memberships})
	return p.UserAccess(ctx, userID)
}

// SetUserPermissions replaces the nodes given to a user directly; actor must
// hold every node that is added, removed, flipped, or given another expiry,
// until the later of the node's old and new expiry (for good when either is
// permanent). Expiries must be in the future; the controller checks them.
func (p *Permissions) SetUserPermissions(ctx context.Context, actor permission.Set, userID uuid.UUID, nodes []authrepo.UserNode) (*UserAccess, error) {
	if _, err := p.users.FindByID(ctx, userID); err != nil {
		return nil, err
	}
	values := make([]authrepo.NodeValue, len(nodes))
	for i, n := range nodes {
		values[i] = n.NodeValue
	}
	if err := p.checkNodes(values); err != nil {
		return nil, err
	}
	current, err := p.repo.UserPermissions(ctx, userID)
	if err != nil {
		return nil, err
	}
	if err := p.exceeds(ctx, actor, changedUserNodes(current, nodes)); err != nil {
		return nil, err
	}
	if err := p.changed(p.repo.SetUserPermissions(ctx, userID, current, nodes)); err != nil {
		return nil, err
	}
	p.record(ctx, "auth.user_nodes_set", userID, map[string]any{"permissions": nodes})
	return p.UserAccess(ctx, userID)
}
