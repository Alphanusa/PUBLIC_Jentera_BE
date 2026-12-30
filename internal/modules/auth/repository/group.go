package repository

import (
	"context"
	"database/sql"
	"time"

	"template/internal/common/permission"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// Group is a named set of permission nodes that users join. Groups are deleted
// permanently (no deleted_at); their nodes, parents, and memberships go with them.
type Group struct {
	ID          uuid.UUID `gorm:"type:uuid;primaryKey" json:"id"`
	Name        string    `gorm:"type:varchar(100)" json:"name"`
	Description string    `gorm:"type:text" json:"description"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// TableName places the table in the auth module's Postgres schema.
func (Group) TableName() string {
	return "auth.groups"
}

// BeforeCreate gives a new group a UUIDv7.
func (g *Group) BeforeCreate(*gorm.DB) (err error) {
	if g.ID == uuid.Nil {
		g.ID, err = uuid.NewV7()
	}
	return err
}

// GroupPermission is one node of a group; Value false denies it.
type GroupPermission struct {
	GroupID uuid.UUID `gorm:"type:uuid;primaryKey"`
	Node    string    `gorm:"primaryKey"`
	Value   bool
}

// TableName places the table in the auth module's Postgres schema.
func (GroupPermission) TableName() string {
	return "auth.group_permissions"
}

// GroupParent makes GroupID inherit the nodes of ParentID.
type GroupParent struct {
	GroupID  uuid.UUID `gorm:"type:uuid;primaryKey"`
	ParentID uuid.UUID `gorm:"type:uuid;primaryKey"`
}

// TableName places the table in the auth module's Postgres schema.
func (GroupParent) TableName() string {
	return "auth.group_parents"
}

// UserGroup is the membership of a user in a group, until ExpiresAt (nil:
// permanent).
type UserGroup struct {
	UserID    uuid.UUID `gorm:"type:uuid;primaryKey"`
	GroupID   uuid.UUID `gorm:"type:uuid;primaryKey"`
	ExpiresAt *time.Time
}

// TableName places the table in the auth module's Postgres schema.
func (UserGroup) TableName() string {
	return "auth.user_groups"
}

// UserPermission is a node given to (or denied to) one user directly, until
// ExpiresAt (nil: permanent).
type UserPermission struct {
	UserID    uuid.UUID `gorm:"type:uuid;primaryKey"`
	Node      string    `gorm:"primaryKey"`
	Value     bool
	ExpiresAt *time.Time
}

// TableName places the table in the auth module's Postgres schema.
func (UserPermission) TableName() string {
	return "auth.user_permissions"
}

// Built-in groups, created by the auth migrations.
const (
	// AdminGroup holds "*" and must keep at least one member. Its members hold
	// every node: no deny applies to them (see UserGrants).
	AdminGroup = "admin"
	// DefaultGroup is joined by every new user that is not given other groups.
	DefaultGroup = "default"
)

// bumpVersion marks every issued access token as outdated. Call it in the same
// transaction as the change it announces.
func bumpVersion(tx *gorm.DB) error {
	return tx.Exec("UPDATE auth.permission_state SET version = version + 1").Error
}

// change runs fn in a transaction that first raises the permission version. The
// lock on the version row makes permission changes run one at a time, so the
// checks inside fn (parent cycles, the last admin) cannot race with each other.
func (r *Repository) change(ctx context.Context, fn func(tx *gorm.DB) error) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := bumpVersion(tx); err != nil {
			return err
		}
		return fn(tx)
	})
}

// FindGroupByName returns the group with that name.
func (r *Repository) FindGroupByName(ctx context.Context, name string) (*Group, error) {
	var group Group
	if err := r.db.WithContext(ctx).Where("name = ?", name).First(&group).Error; err != nil {
		return nil, err
	}
	return &group, nil
}

// CountGroups returns how many of the given group IDs exist. ids must not repeat.
func (r *Repository) CountGroups(ctx context.Context, ids []uuid.UUID) (int64, error) {
	var n int64
	err := r.db.WithContext(ctx).Model(&Group{}).Where("id IN ?", ids).Count(&n).Error
	return n, err
}

// LeaveAll removes the user from every group and drops the user's own nodes. It
// returns ErrLastAdmin when the user is the admin group's only member.
func (r *Repository) LeaveAll(ctx context.Context, userID uuid.UUID) error {
	return r.change(ctx, func(tx *gorm.DB) error {
		if err := keepAnAdmin(tx, userID, nil); err != nil {
			return err
		}
		if err := tx.Where("user_id = ?", userID).Delete(&UserGroup{}).Error; err != nil {
			return err
		}
		return tx.Where("user_id = ?", userID).Delete(&UserPermission{}).Error
	})
}

// BumpVersion marks every issued access token as outdated, for changes outside
// the permission tables (such as an admin replacing a user's password).
func (r *Repository) BumpVersion(ctx context.Context) error {
	return bumpVersion(r.db.WithContext(ctx))
}

// PermissionVersion returns the current permission version.
func (r *Repository) PermissionVersion(ctx context.Context) (int64, error) {
	var version int64
	err := r.db.WithContext(ctx).Raw("SELECT version FROM auth.permission_state").Scan(&version).Error
	return version, err
}

// activeSQL keeps the rows of auth.user_groups and auth.user_permissions that
// have not expired. An expired row has no effect and is not listed; it stays in
// the table until the user's list is replaced or DeleteExpiredGrants removes it.
const activeSQL = "(expires_at IS NULL OR expires_at > now())"

// DeleteExpiredGrants deletes the memberships and user nodes whose expires_at has
// passed and returns how many rows it deleted. They have no effect any more, so
// the permission version stays.
func (r *Repository) DeleteExpiredGrants(ctx context.Context) (int64, error) {
	var n int64
	for _, model := range []any{&UserGroup{}, &UserPermission{}} {
		result := r.db.WithContext(ctx).Where("expires_at <= now()").Delete(model)
		if result.Error != nil {
			return n, result.Error
		}
		n += result.RowsAffected
	}
	return n, nil
}

// userGrantsSQL collects the user's own nodes (depth 0) and the nodes of the
// user's groups (depth 1), their parents (depth 2), and so on, keeping the
// closest depth of each node. Each grant carries when it stops counting: a user
// node's own expires_at, or for a group's node the expires_at of the membership
// that brings it. Expired memberships and nodes are left out. SetGroupParents
// keeps chains within MaxGroupDepth and free of cycles, so the depth limit leaves
// nothing out; it only stops a cycle written to the database by hand. A
// membership of the admin group (@admin) also gives an admin grant, which no
// deny overrides.
const userGrantsSQL = `
WITH RECURSIVE g (id, depth, expires_at) AS (
    SELECT group_id, 1, expires_at FROM auth.user_groups WHERE user_id = @user AND ` + activeSQL + `
    UNION
    SELECT gp.parent_id, g.depth + 1, g.expires_at
    FROM auth.group_parents gp JOIN g ON gp.group_id = g.id
    WHERE g.depth < @max
)
SELECT p.node, p.value, MIN(g.depth) AS depth, g.expires_at, false AS admin
FROM g JOIN auth.group_permissions p ON p.group_id = g.id
GROUP BY p.node, p.value, g.expires_at
UNION ALL
SELECT node, value, 0, expires_at, false FROM auth.user_permissions WHERE user_id = @user AND ` + activeSQL + `
UNION ALL
SELECT '*', true, 1, ug.expires_at, true
FROM auth.user_groups ug JOIN auth.groups a ON a.id = ug.group_id
WHERE ug.user_id = @user AND a.name = @admin AND (ug.expires_at IS NULL OR ug.expires_at > now())`

// UserGrants returns every node that applies to the user, with its depth and
// when it stops counting, and an admin grant for a member of the admin group.
func (r *Repository) UserGrants(ctx context.Context, userID uuid.UUID) ([]permission.Grant, error) {
	var grants []permission.Grant
	err := r.db.WithContext(ctx).Raw(userGrantsSQL, sql.Named("user", userID), sql.Named("max", MaxGroupDepth), sql.Named("admin", AdminGroup)).Scan(&grants).Error
	return grants, err
}

// nearestExpirySQL returns the first future expires_at of the user's memberships
// and own nodes, or NULL when none of them expires.
const nearestExpirySQL = `
SELECT min(expires_at) FROM (
    SELECT expires_at FROM auth.user_groups WHERE user_id = @user AND expires_at > now()
    UNION ALL
    SELECT expires_at FROM auth.user_permissions WHERE user_id = @user AND expires_at > now()
) e`

// NearestExpiry returns when the first of the user's memberships and own nodes
// that expire ends, or nil when none of them expires. An access token must not
// outlive it, or it would keep a grant that has ended.
func (r *Repository) NearestExpiry(ctx context.Context, userID uuid.UUID) (*time.Time, error) {
	var until sql.NullTime
	if err := r.db.WithContext(ctx).Raw(nearestExpirySQL, sql.Named("user", userID)).Scan(&until).Error; err != nil {
		return nil, err
	}
	if !until.Valid {
		return nil, nil
	}
	return &until.Time, nil
}
