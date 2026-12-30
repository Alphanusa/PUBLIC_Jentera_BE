package service

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"time"

	"template/internal/common"
	"template/internal/common/permission"
	"template/internal/common/types"
	authrepo "template/internal/modules/auth/repository"
	userrepo "template/internal/modules/user/repository"

	"github.com/google/uuid"
)

// PermissionRepository is the group and permission queries Permissions uses.
// *authrepo.Repository satisfies it.
type PermissionRepository interface {
	FindGroupByName(ctx context.Context, name string) (*authrepo.Group, error)
	CountGroups(ctx context.Context, ids []uuid.UUID) (int64, error)
	LeaveAll(ctx context.Context, userID uuid.UUID) error
	BumpVersion(ctx context.Context) error
	PermissionVersion(ctx context.Context) (int64, error)
	UserGrants(ctx context.Context, userID uuid.UUID) ([]permission.Grant, error)
	NearestExpiry(ctx context.Context, userID uuid.UUID) (*time.Time, error)
	DeleteExpiredGrants(ctx context.Context) (int64, error)

	ListGroups(ctx context.Context) ([]authrepo.GroupDetail, error)
	FindGroup(ctx context.Context, id uuid.UUID) (*authrepo.GroupDetail, error)
	CreateGroup(ctx context.Context, group *authrepo.Group) error
	UpdateGroup(ctx context.Context, group *authrepo.Group) error
	DeleteGroup(ctx context.Context, id uuid.UUID, nodes []string) error
	SetGroupPermissions(ctx context.Context, groupID uuid.UUID, before, nodes []authrepo.NodeValue) error
	SetGroupParents(ctx context.Context, groupID uuid.UUID, before, parentIDs []uuid.UUID) error
	SetUserGroups(ctx context.Context, userID uuid.UUID, before, groups []authrepo.Membership) error
	SetUserPermissions(ctx context.Context, userID uuid.UUID, before, nodes []authrepo.UserNode) error
	UserGroups(ctx context.Context, userID uuid.UUID) ([]authrepo.MemberGroup, error)
	UserPermissions(ctx context.Context, userID uuid.UUID) ([]authrepo.UserNode, error)
	ChainNodes(ctx context.Context, groupIDs []uuid.UUID) ([]string, error)
}

// UserFinder finds active users. *userrepo.Repository satisfies it.
type UserFinder interface {
	FindByID(ctx context.Context, id uuid.UUID) (*userrepo.User, error)
}

// Permissions resolves users' permissions and manages groups and memberships.
// Every change raises the permission version, which makes every access token
// built before it answer 401 "permissions_changed" until the client refreshes.
// Every change through the permission API is also recorded in the audit log, with
// the caller of the request (common.UserID) as the actor.
type Permissions struct {
	repo     PermissionRepository
	users    UserFinder
	audit    Recorder
	catalog  *permission.Catalog
	versions *versionCache
}

// NewPermissions creates Permissions for the node catalog. versionTTL is how long
// the permission version read from the database is trusted
// (PERMISSION_VERSION_TTL_SECONDS).
func NewPermissions(repo PermissionRepository, users UserFinder, audit Recorder, catalog *permission.Catalog, versionTTL time.Duration) *Permissions {
	// The cached version is shared by every request, so it is read with its own
	// context: one request's deadline must not fail the read for the others.
	load := func() (int64, error) { return repo.PermissionVersion(context.Background()) }
	return &Permissions{repo: repo, users: users, audit: audit, catalog: catalog, versions: newVersionCache(load, versionTTL)}
}

// Catalog returns the node catalog.
func (p *Permissions) Catalog() *permission.Catalog {
	return p.catalog
}

// CurrentVersion returns the permission version, read from the database at most
// once per versionTTL.
func (p *Permissions) CurrentVersion() (int64, error) {
	return p.versions.current()
}

// Effective resolves the user's permissions and returns them with the version
// they were built from.
func (p *Permissions) Effective(ctx context.Context, userID uuid.UUID) (permission.Set, int64, error) {
	perms, version, _, err := p.effectiveUntil(ctx, userID)
	return perms, version, err
}

// effectiveUntil is Effective that also returns when the first of the user's
// grants that expire ends (nil when none does): an access token built from the
// result must not live longer. The version is read first: if a change lands in
// between, the token gets the older version and is refreshed again, instead of
// carrying outdated permissions under the new version. The expiry is read before
// the grants, so a grant that expires in between is left out of the set while
// the token still ends no later than it would have.
func (p *Permissions) effectiveUntil(ctx context.Context, userID uuid.UUID) (permission.Set, int64, *time.Time, error) {
	version, err := p.repo.PermissionVersion(ctx)
	if err != nil {
		return permission.Set{}, 0, nil, err
	}
	until, err := p.repo.NearestExpiry(ctx, userID)
	if err != nil {
		return permission.Set{}, 0, nil, err
	}
	grants, err := p.repo.UserGrants(ctx, userID)
	if err != nil {
		return permission.Set{}, 0, nil, err
	}
	return p.catalog.Resolve(grants), version, until, nil
}

// changed is called after every change that raised the permission version. It
// also turns the repository's refusals into errors the controllers answer.
func (p *Permissions) changed(err error) error {
	switch {
	case err == nil:
		p.versions.invalidate()
	case errors.Is(err, authrepo.ErrStale):
		return &common.ConflictError{Reason: "Changed by someone else meanwhile; reload and try again"}
	case errors.Is(err, authrepo.ErrLastAdmin):
		return &common.ConflictError{Reason: authrepo.ErrLastAdmin.Error()}
	case errors.Is(err, authrepo.ErrParentCycle):
		return &common.ValidationError{Errors: []types.FieldError{{Field: "parent_ids", Rule: "acyclic"}}}
	case errors.Is(err, authrepo.ErrParentDepth):
		return &common.ValidationError{Errors: []types.FieldError{{Field: "parent_ids", Rule: "max_depth", Param: strconv.Itoa(authrepo.MaxGroupDepth)}}}
	}
	return err
}

// CheckGroups returns a *common.ValidationError when one of the IDs is not a group.
func (p *Permissions) CheckGroups(ctx context.Context, ids []uuid.UUID) error {
	return p.checkGroupIDs(ctx, unique(ids), "group_ids")
}

// checkGroupIDs returns a *common.ValidationError on field when one of the
// (unique) IDs is not a group.
func (p *Permissions) checkGroupIDs(ctx context.Context, ids []uuid.UUID, field string) error {
	if len(ids) == 0 {
		return nil
	}
	n, err := p.repo.CountGroups(ctx, ids)
	if err != nil {
		return err
	}
	if n != int64(len(ids)) {
		return &common.ValidationError{Errors: []types.FieldError{{Field: field, Rule: "exists"}}}
	}
	return nil
}

// NewUserGroups returns the groups a new user joins: groupIDs without repeats, or
// the default group when none is given. The user repository stores the user with
// them in one transaction. A new user has no access token yet, so the version
// stays.
func (p *Permissions) NewUserGroups(ctx context.Context, groupIDs []uuid.UUID) ([]uuid.UUID, error) {
	groupIDs = unique(groupIDs)
	if len(groupIDs) > 0 {
		return groupIDs, nil
	}
	group, err := p.repo.FindGroupByName(ctx, authrepo.DefaultGroup)
	if err != nil {
		return nil, err
	}
	return []uuid.UUID{group.ID}, nil
}

// LeaveAll removes a user that is being deleted from every group and drops the
// user's own nodes. The version goes up, so the user's access tokens stop
// working within PERMISSION_VERSION_TTL_SECONDS. The admin group's last member
// cannot be removed (*common.ConflictError).
func (p *Permissions) LeaveAll(ctx context.Context, userID uuid.UUID) error {
	return p.changed(p.repo.LeaveAll(ctx, userID))
}

// InvalidateTokens raises the version without a permission change, for example
// after an admin replaced a user's password and ended their sessions: that
// user's access tokens then fail and cannot be refreshed.
func (p *Permissions) InvalidateTokens(ctx context.Context) error {
	return p.changed(p.repo.BumpVersion(ctx))
}

func unique(ids []uuid.UUID) []uuid.UUID {
	out := slices.Clone(ids)
	slices.SortFunc(out, func(a, b uuid.UUID) int { return slices.Compare(a[:], b[:]) })
	return slices.Compact(out)
}
