package repository

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

var (
	// ErrLastAdmin means the change would leave the admin group without members,
	// locking everyone out of the permission API.
	ErrLastAdmin = errors.New("the admin group must keep at least one permanent member")
	// ErrParentCycle means the parents would make a group inherit from itself.
	ErrParentCycle = errors.New("a group cannot inherit from itself")
	// ErrParentDepth means the parents would make a chain of more than
	// MaxGroupDepth groups.
	ErrParentDepth = errors.New("group inheritance is too deep")
	// ErrStale means the nodes, groups, or parents being replaced changed after
	// the caller read them (and checked the change against them).
	ErrStale = errors.New("changed by someone else meanwhile")
)

// The Set* methods below replace a whole list and take the list the caller read
// before (before). They compare it with the list in the database under the
// version row lock, so a change checked against an outdated list (say, a node an
// admin removed meanwhile, sent back by someone who may not grant it) is refused
// with ErrStale instead of being written.

func sameNodes(a, b []NodeValue) bool {
	if len(a) != len(b) {
		return false
	}
	m := make(map[string]bool, len(a))
	for _, n := range a {
		m[n.Node] = n.Value
	}
	for _, n := range b {
		if v, ok := m[n.Node]; !ok || v != n.Value {
			return false
		}
	}
	return true
}

func sameUserNodes(a, b []UserNode) bool {
	if len(a) != len(b) {
		return false
	}
	m := make(map[string]UserNode, len(a))
	for _, n := range a {
		m[n.Node] = n
	}
	for _, n := range b {
		if o, ok := m[n.Node]; !ok || o.Value != n.Value || !SameExpiry(o.ExpiresAt, n.ExpiresAt) {
			return false
		}
	}
	return true
}

// SameExpiry reports whether two expiries are the same instant; nil (permanent)
// equals only nil.
func SameExpiry(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}

func sameMemberships(a, b []Membership) bool {
	if len(a) != len(b) {
		return false
	}
	m := make(map[uuid.UUID]*time.Time, len(a))
	for _, g := range a {
		m[g.GroupID] = g.ExpiresAt
	}
	for _, g := range b {
		if expiresAt, ok := m[g.GroupID]; !ok || !SameExpiry(expiresAt, g.ExpiresAt) {
			return false
		}
	}
	return true
}

func sameIDs(a, b []uuid.UUID) bool {
	if len(a) != len(b) {
		return false
	}
	for _, id := range b {
		if !slices.Contains(a, id) {
			return false
		}
	}
	return true
}

// MaxGroupDepth is the longest chain of groups (a group, its parent, its parent's
// parent, ...) that SetGroupParents accepts. UserGrants reads exactly this deep,
// so no grant is ever left out.
const MaxGroupDepth = 16

// NodeValue is a node of a group or a user; Value false denies it.
type NodeValue struct {
	Node  string `json:"node"`
	Value bool   `json:"value"`
}

// UserNode is a node given to (or denied to) a user directly. Unlike a group's
// nodes it can expire: it counts until ExpiresAt, and nil means permanent.
type UserNode struct {
	NodeValue
	ExpiresAt *time.Time `json:"expires_at"`
}

// Membership puts a user in a group until ExpiresAt; nil means permanent.
type Membership struct {
	GroupID   uuid.UUID
	ExpiresAt *time.Time
}

// MemberGroup is a group of a user, with when the user's membership ends (nil:
// never).
type MemberGroup struct {
	Group
	ExpiresAt *time.Time `json:"expires_at"`
}

// GroupDetail is a group with its nodes and the IDs of its parent groups.
type GroupDetail struct {
	Group
	Permissions []NodeValue `json:"permissions"`
	ParentIDs   []uuid.UUID `json:"parent_ids"`
}

// ListGroups returns every group with its nodes and parents, by name.
func (r *Repository) ListGroups(ctx context.Context) ([]GroupDetail, error) {
	var groups []Group
	if err := r.db.WithContext(ctx).Order("name").Find(&groups).Error; err != nil {
		return nil, err
	}
	return r.details(ctx, groups)
}

// FindGroup returns one group with its nodes and parents.
func (r *Repository) FindGroup(ctx context.Context, id uuid.UUID) (*GroupDetail, error) {
	var group Group
	if err := r.db.WithContext(ctx).Where("id = ?", id).First(&group).Error; err != nil {
		return nil, err
	}
	details, err := r.details(ctx, []Group{group})
	if err != nil {
		return nil, err
	}
	return &details[0], nil
}

func (r *Repository) details(ctx context.Context, groups []Group) ([]GroupDetail, error) {
	out := make([]GroupDetail, len(groups))
	index := make(map[uuid.UUID]int, len(groups))
	ids := make([]uuid.UUID, len(groups))
	for i, g := range groups {
		out[i] = GroupDetail{Group: g, Permissions: []NodeValue{}, ParentIDs: []uuid.UUID{}}
		index[g.ID] = i
		ids[i] = g.ID
	}
	if len(ids) == 0 {
		return out, nil
	}

	var nodes []GroupPermission
	if err := r.db.WithContext(ctx).Where("group_id IN ?", ids).Order("node").Find(&nodes).Error; err != nil {
		return nil, err
	}
	for _, n := range nodes {
		d := &out[index[n.GroupID]]
		d.Permissions = append(d.Permissions, NodeValue{Node: n.Node, Value: n.Value})
	}

	var parents []GroupParent
	if err := r.db.WithContext(ctx).Where("group_id IN ?", ids).Find(&parents).Error; err != nil {
		return nil, err
	}
	for _, p := range parents {
		d := &out[index[p.GroupID]]
		d.ParentIDs = append(d.ParentIDs, p.ParentID)
	}
	return out, nil
}

// CreateGroup saves a new group. It has no members yet, so the version stays.
func (r *Repository) CreateGroup(ctx context.Context, group *Group) error {
	return r.db.WithContext(ctx).Create(group).Error
}

// UpdateGroup saves a group's name and description, which do not affect
// permissions, so the version stays.
func (r *Repository) UpdateGroup(ctx context.Context, group *Group) error {
	return r.db.WithContext(ctx).Model(group).Select("name", "description", "updated_at").Updates(group).Error
}

// DeleteGroup deletes a group with its nodes, parents, and memberships. nodes is
// what the caller checked the delete against: ChainNodes of the group, which its
// members and child groups lose. When the group's nodes or its parents' nodes
// differ under the version row lock, it returns ErrStale (see the Set* methods).
func (r *Repository) DeleteGroup(ctx context.Context, id uuid.UUID, nodes []string) error {
	return r.change(ctx, func(tx *gorm.DB) error {
		var current []string
		if err := tx.Raw(chainNodesSQL, sql.Named("groups", []uuid.UUID{id}), sql.Named("max", MaxGroupDepth)).Scan(&current).Error; err != nil {
			return err
		}
		result := tx.Where("id = ?", id).Delete(&Group{})
		if result.Error != nil {
			return result.Error
		}
		// A group deleted meanwhile is not found rather than stale; a stale delete is
		// rolled back with the transaction.
		if result.RowsAffected == 0 {
			return gorm.ErrRecordNotFound
		}
		if !slices.Equal(current, nodes) {
			return ErrStale
		}
		return nil
	})
}

// SetGroupPermissions replaces the nodes of a group (before: see ErrStale).
func (r *Repository) SetGroupPermissions(ctx context.Context, groupID uuid.UUID, before, nodes []NodeValue) error {
	return r.change(ctx, func(tx *gorm.DB) error {
		var current []NodeValue
		if err := tx.Model(&GroupPermission{}).Where("group_id = ?", groupID).Find(&current).Error; err != nil {
			return err
		}
		if !sameNodes(current, before) {
			return ErrStale
		}
		if err := tx.Where("group_id = ?", groupID).Delete(&GroupPermission{}).Error; err != nil {
			return err
		}
		for _, n := range nodes {
			if err := tx.Create(&GroupPermission{GroupID: groupID, Node: n.Node, Value: n.Value}).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

// ancestorsSQL tells whether @group is one of @parents or one of their ancestors.
const ancestorsSQL = `
WITH RECURSIVE a (id) AS (
    SELECT id FROM auth.groups WHERE id IN @parents
    UNION
    SELECT gp.parent_id FROM auth.group_parents gp JOIN a ON gp.group_id = a.id
)
SELECT EXISTS (SELECT 1 FROM a WHERE id = @group)`

// SetGroupParents replaces the parents of a group (before: see ErrStale). It
// returns ErrParentCycle when the group would inherit from itself.
func (r *Repository) SetGroupParents(ctx context.Context, groupID uuid.UUID, before, parentIDs []uuid.UUID) error {
	return r.change(ctx, func(tx *gorm.DB) error {
		var current []uuid.UUID
		if err := tx.Model(&GroupParent{}).Where("group_id = ?", groupID).Pluck("parent_id", &current).Error; err != nil {
			return err
		}
		if !sameIDs(current, before) {
			return ErrStale
		}
		if len(parentIDs) > 0 {
			var cycle bool
			if err := tx.Raw(ancestorsSQL, sql.Named("parents", parentIDs), sql.Named("group", groupID)).Scan(&cycle).Error; err != nil {
				return err
			}
			if cycle {
				return ErrParentCycle
			}
		}
		if err := tx.Where("group_id = ?", groupID).Delete(&GroupParent{}).Error; err != nil {
			return err
		}
		for _, id := range parentIDs {
			if err := tx.Create(&GroupParent{GroupID: groupID, ParentID: id}).Error; err != nil {
				return err
			}
		}
		var deepest int
		if err := tx.Raw(deepestChainSQL, sql.Named("max", MaxGroupDepth)).Scan(&deepest).Error; err != nil {
			return err
		}
		if deepest > MaxGroupDepth {
			return ErrParentDepth
		}
		return nil
	})
}

// deepestChainSQL returns the length of the longest chain of groups, or
// MaxGroupDepth+1 when one is longer.
const deepestChainSQL = `
WITH RECURSIVE c (id, depth) AS (
    SELECT id, 1 FROM auth.groups
    UNION
    SELECT gp.parent_id, c.depth + 1
    FROM auth.group_parents gp JOIN c ON gp.group_id = c.id
    WHERE c.depth <= @max
)
SELECT coalesce(max(depth), 0) FROM c`

// keepAnAdmin returns ErrLastAdmin when the user is the admin group's only
// permanent member and groups (the user's groups after the change) does not keep
// them one. A membership that expires does not count: once it ends, nobody
// would be left to manage permissions.
func keepAnAdmin(tx *gorm.DB, userID uuid.UUID, groups []Membership) error {
	var admin Group
	if err := tx.Where("name = ?", AdminGroup).First(&admin).Error; err != nil {
		return err
	}
	if slices.Contains(groups, Membership{GroupID: admin.ID}) { // with no ExpiresAt
		return nil
	}
	var member bool
	if err := tx.Raw("SELECT EXISTS (SELECT 1 FROM auth.user_groups WHERE user_id = ? AND group_id = ? AND expires_at IS NULL)", userID, admin.ID).Scan(&member).Error; err != nil {
		return err
	}
	if !member {
		return nil
	}
	var others int64
	err := tx.Raw(`SELECT count(*) FROM auth.user_groups ug JOIN "user".users u ON u.id = ug.user_id
		WHERE ug.group_id = ? AND ug.user_id <> ? AND u.deleted_at IS NULL AND ug.expires_at IS NULL`, admin.ID, userID).Scan(&others).Error
	if err != nil {
		return err
	}
	if others == 0 {
		return ErrLastAdmin
	}
	return nil
}

// SetUserGroups replaces the groups of a user (before: see ErrStale; expired
// memberships are not part of it, and are removed too). It returns ErrLastAdmin
// when the user is the admin group's only permanent member and groups does not
// keep them one.
func (r *Repository) SetUserGroups(ctx context.Context, userID uuid.UUID, before, groups []Membership) error {
	return r.change(ctx, func(tx *gorm.DB) error {
		var current []Membership
		if err := tx.Model(&UserGroup{}).Where("user_id = ? AND "+activeSQL, userID).Find(&current).Error; err != nil {
			return err
		}
		if !sameMemberships(current, before) {
			return ErrStale
		}
		if err := keepAnAdmin(tx, userID, groups); err != nil {
			return err
		}
		if err := tx.Where("user_id = ?", userID).Delete(&UserGroup{}).Error; err != nil {
			return err
		}
		for _, g := range groups {
			if err := tx.Create(&UserGroup{UserID: userID, GroupID: g.GroupID, ExpiresAt: g.ExpiresAt}).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

// SetUserPermissions replaces the nodes given to a user directly (before: see
// ErrStale; expired nodes are not part of it, and are removed too).
func (r *Repository) SetUserPermissions(ctx context.Context, userID uuid.UUID, before, nodes []UserNode) error {
	return r.change(ctx, func(tx *gorm.DB) error {
		var current []UserNode
		if err := tx.Model(&UserPermission{}).Where("user_id = ? AND "+activeSQL, userID).Find(&current).Error; err != nil {
			return err
		}
		if !sameUserNodes(current, before) {
			return ErrStale
		}
		if err := tx.Where("user_id = ?", userID).Delete(&UserPermission{}).Error; err != nil {
			return err
		}
		for _, n := range nodes {
			if err := tx.Create(&UserPermission{UserID: userID, Node: n.Node, Value: n.Value, ExpiresAt: n.ExpiresAt}).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

// UserGroups returns the groups of a user that have not expired, by name.
func (r *Repository) UserGroups(ctx context.Context, userID uuid.UUID) ([]MemberGroup, error) {
	groups := []MemberGroup{}
	err := r.db.WithContext(ctx).Select("groups.*, ug.expires_at").Joins("JOIN auth.user_groups ug ON ug.group_id = groups.id").
		Where("ug.user_id = ? AND (ug.expires_at IS NULL OR ug.expires_at > now())", userID).Order("name").Find(&groups).Error
	return groups, err
}

// UserPermissions returns the nodes given to a user directly that have not
// expired, by node.
func (r *Repository) UserPermissions(ctx context.Context, userID uuid.UUID) ([]UserNode, error) {
	nodes := []UserNode{}
	err := r.db.WithContext(ctx).Model(&UserPermission{}).Where("user_id = ? AND "+activeSQL, userID).Order("node").Find(&nodes).Error
	return nodes, err
}

// chainNodesSQL lists the nodes (allowed or denied) of @groups and of all their
// ancestors.
const chainNodesSQL = `
WITH RECURSIVE a (id, depth) AS (
    SELECT id, 1 FROM auth.groups WHERE id IN @groups
    UNION
    SELECT gp.parent_id, a.depth + 1
    FROM auth.group_parents gp JOIN a ON gp.group_id = a.id
    WHERE a.depth < @max
)
SELECT DISTINCT node FROM auth.group_permissions WHERE group_id IN (SELECT id FROM a) ORDER BY node`

// ChainNodes returns every node the groups hold, directly or through their
// parents: what a user gains or loses by joining or leaving them.
func (r *Repository) ChainNodes(ctx context.Context, groupIDs []uuid.UUID) ([]string, error) {
	nodes := []string{}
	if len(groupIDs) == 0 {
		return nodes, nil
	}
	err := r.db.WithContext(ctx).Raw(chainNodesSQL, sql.Named("groups", groupIDs), sql.Named("max", MaxGroupDepth)).Scan(&nodes).Error
	return nodes, err
}
