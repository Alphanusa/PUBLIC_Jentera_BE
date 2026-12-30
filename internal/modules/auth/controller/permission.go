package controller

import (
	"time"

	"template/internal/common"
	"template/internal/common/permission"
	"template/internal/common/types"
	authmw "template/internal/modules/auth/middleware"
	authrepo "template/internal/modules/auth/repository"
	"template/internal/modules/auth/service"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
)

// Nodes are the permission nodes this module checks; the router adds them to the
// catalog.
var Nodes = []permission.Node{
	{Name: "auth.group.read", Description: "List groups and the permission catalog"},
	{Name: "auth.group.create", Description: "Create groups"},
	{Name: "auth.group.update", Description: "Rename groups and set their permissions and parents"},
	{Name: "auth.group.delete", Description: "Delete groups"},
	{Name: "auth.user.read", Description: "See a user's groups and permissions"},
	{Name: "auth.user.update", Description: "Set a user's groups and permissions, and unlock their login and sudo"},
}

type GroupBody struct {
	Name        string `json:"name" validate:"required,max=100"`
	Description string `json:"description" validate:"max=1000"`
}

// NodesBody replaces every node of a group. A node is a catalog node or a
// wildcard at the end ("user.*", "*"); value false denies it. permissions is
// required (an empty list clears them), so {} or a misspelled key gets a 400
// instead of removing every node of the group.
type NodesBody struct {
	Permissions []NodeBody `json:"permissions" validate:"required,dive"`
}

type NodeBody struct {
	Node  string `json:"node" validate:"required"`
	Value *bool  `json:"value" validate:"required"`
}

// UserNodesBody replaces every node given to a user directly. Unlike a group's
// nodes, a user's node can expire: expires_at (in the future) ends it, and
// without it the node is permanent. permissions is required (an empty list
// clears them), so {} or a misspelled key gets a 400 instead of removing every
// node of the user.
type UserNodesBody struct {
	Permissions []UserNodeBody `json:"permissions" validate:"required,dive"`
}

type UserNodeBody struct {
	Node      string     `json:"node" validate:"required"`
	Value     *bool      `json:"value" validate:"required"`
	ExpiresAt *time.Time `json:"expires_at" validate:"omitempty,gt"`
}

// ParentsBody replaces the parents of a group. parent_ids is required (an empty
// list clears them), like the other lists the permission API replaces.
type ParentsBody struct {
	ParentIDs []uuid.UUID `json:"parent_ids" validate:"required"`
}

// UserGroupsBody replaces a user's groups. A membership can expire: expires_at
// (in the future) ends it, and without it the membership is permanent. groups
// is required, so a client still sending the old {"group_ids": [...]} gets a
// 400 instead of taking the user out of every group.
type UserGroupsBody struct {
	Groups []UserGroupBody `json:"groups" validate:"required,dive"`
}

type UserGroupBody struct {
	ID        uuid.UUID  `json:"id" validate:"required"`
	ExpiresAt *time.Time `json:"expires_at" validate:"omitempty,gt"`
}

func (b UserGroupsBody) memberships() []authrepo.Membership {
	out := make([]authrepo.Membership, len(b.Groups))
	for i, g := range b.Groups {
		out[i] = authrepo.Membership{GroupID: g.ID, ExpiresAt: g.ExpiresAt}
	}
	return out
}

func (b NodesBody) nodes() []authrepo.NodeValue {
	out := make([]authrepo.NodeValue, len(b.Permissions))
	for i, n := range b.Permissions {
		out[i] = authrepo.NodeValue{Node: n.Node, Value: *n.Value}
	}
	return out
}

func (b UserNodesBody) nodes() []authrepo.UserNode {
	out := make([]authrepo.UserNode, len(b.Permissions))
	for i, n := range b.Permissions {
		out[i] = authrepo.UserNode{NodeValue: authrepo.NodeValue{Node: n.Node, Value: *n.Value}, ExpiresAt: n.ExpiresAt}
	}
	return out
}

var errorGroupHandler = common.ErrorHandler{
	RecordNotFound: &types.Response{Message: "Group not found"},
	DuplicateKey:   &types.Response{Message: "Group name already used", Error: "Duplicate entry"},
}

var errorUserAccessHandler = common.ErrorHandler{
	RecordNotFound: &types.Response{Message: "User not found"},
}

// registerPermissions adds the permission management routes: the node catalog,
// groups (with their nodes and parents), and the groups and nodes of users. Every
// change needs sudo (a recent password confirmation) on top of its node.
func registerPermissions(router fiber.Router, perms *service.Permissions, auth *authmw.Auth) {

	router.Get("/permissions", auth.Authenticate(), auth.Require("auth.group.read"), func(c fiber.Ctx) error {
		return c.JSON(types.Response{Message: "Get permissions success", Data: perms.Nodes()})
	})

	router.Get("/groups", auth.Authenticate(), auth.Require("auth.group.read"), func(c fiber.Ctx) error {
		list, err := perms.ListGroups(c.Context())
		if err != nil {
			return errorGroupHandler.Handle(c, err)
		}
		return c.JSON(types.Response{Message: "Get groups success", Data: list})
	})

	router.Post("/groups", auth.Authenticate(), auth.Require("auth.group.create"), auth.RequireSudo(), func(c fiber.Ctx) error {
		var body GroupBody
		if err := c.Bind().Body(&body); err != nil {
			return err
		}
		group, err := perms.CreateGroup(c.Context(), body.Name, body.Description)
		if err != nil {
			return errorGroupHandler.Handle(c, err)
		}
		return c.Status(fiber.StatusCreated).JSON(types.Response{Message: "Create group success", Data: group})
	})

	router.Get("/groups/:id", auth.Authenticate(), auth.Require("auth.group.read"), func(c fiber.Ctx) error {
		var params types.ParamId
		if err := c.Bind().URI(&params); err != nil {
			return err
		}
		group, err := perms.GetGroup(c.Context(), params.Id)
		if err != nil {
			return errorGroupHandler.Handle(c, err)
		}
		return c.JSON(types.Response{Message: "Get group success", Data: group})
	})

	router.Put("/groups/:id", auth.Authenticate(), auth.Require("auth.group.update"), auth.RequireSudo(), func(c fiber.Ctx) error {
		var params types.ParamId
		if err := c.Bind().URI(&params); err != nil {
			return err
		}
		var body GroupBody
		if err := c.Bind().Body(&body); err != nil {
			return err
		}
		group, err := perms.UpdateGroup(c.Context(), params.Id, body.Name, body.Description)
		if err != nil {
			return errorGroupHandler.Handle(c, err)
		}
		return c.JSON(types.Response{Message: "Update group success", Data: group})
	})

	router.Delete("/groups/:id", auth.Authenticate(), auth.Require("auth.group.delete"), auth.RequireSudo(), func(c fiber.Ctx) error {
		var params types.ParamId
		if err := c.Bind().URI(&params); err != nil {
			return err
		}
		if err := perms.DeleteGroup(c.Context(), authmw.Permissions(c), params.Id); err != nil {
			return errorGroupHandler.Handle(c, err)
		}
		return c.JSON(types.Response{Message: "Delete group success"})
	})

	router.Put("/groups/:id/permissions", auth.Authenticate(), auth.Require("auth.group.update"), auth.RequireSudo(), func(c fiber.Ctx) error {
		var params types.ParamId
		if err := c.Bind().URI(&params); err != nil {
			return err
		}
		var body NodesBody
		if err := c.Bind().Body(&body); err != nil {
			return err
		}
		group, err := perms.SetGroupPermissions(c.Context(), authmw.Permissions(c), params.Id, body.nodes())
		if err != nil {
			return errorGroupHandler.Handle(c, err)
		}
		return c.JSON(types.Response{Message: "Set group permissions success", Data: group})
	})

	router.Put("/groups/:id/parents", auth.Authenticate(), auth.Require("auth.group.update"), auth.RequireSudo(), func(c fiber.Ctx) error {
		var params types.ParamId
		if err := c.Bind().URI(&params); err != nil {
			return err
		}
		var body ParentsBody
		if err := c.Bind().Body(&body); err != nil {
			return err
		}
		group, err := perms.SetGroupParents(c.Context(), authmw.Permissions(c), params.Id, body.ParentIDs)
		if err != nil {
			return errorGroupHandler.Handle(c, err)
		}
		return c.JSON(types.Response{Message: "Set group parents success", Data: group})
	})

	router.Get("/users/:id/permissions", auth.Authenticate(), auth.Require("auth.user.read"), func(c fiber.Ctx) error {
		var params types.ParamId
		if err := c.Bind().URI(&params); err != nil {
			return err
		}
		access, err := perms.UserAccess(c.Context(), params.Id)
		if err != nil {
			return errorUserAccessHandler.Handle(c, err)
		}
		return c.JSON(types.Response{Message: "Get user permissions success", Data: access})
	})

	router.Put("/users/:id/permissions", auth.Authenticate(), auth.Require("auth.user.update"), auth.RequireSudo(), func(c fiber.Ctx) error {
		var params types.ParamId
		if err := c.Bind().URI(&params); err != nil {
			return err
		}
		var body UserNodesBody
		if err := c.Bind().Body(&body); err != nil {
			return err
		}
		access, err := perms.SetUserPermissions(c.Context(), authmw.Permissions(c), params.Id, body.nodes())
		if err != nil {
			return errorUserAccessHandler.Handle(c, err)
		}
		return c.JSON(types.Response{Message: "Set user permissions success", Data: access})
	})

	router.Put("/users/:id/groups", auth.Authenticate(), auth.Require("auth.user.update"), auth.RequireSudo(), func(c fiber.Ctx) error {
		var params types.ParamId
		if err := c.Bind().URI(&params); err != nil {
			return err
		}
		var body UserGroupsBody
		if err := c.Bind().Body(&body); err != nil {
			return err
		}
		access, err := perms.SetUserGroups(c.Context(), authmw.Permissions(c), params.Id, body.memberships())
		if err != nil {
			return errorUserAccessHandler.Handle(c, err)
		}
		return c.JSON(types.Response{Message: "Set user groups success", Data: access})
	})
}
