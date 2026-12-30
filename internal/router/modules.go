package router

import (
	"template/internal/common/permission"
	authmw "template/internal/modules/auth/middleware"
	realtimeservice "template/internal/modules/realtime/service"

	"github.com/gofiber/fiber/v3"
)

// module is a module that registers itself from its own file in this package, as
// make new-module writes them (module_<name>.go): an init function appends it to
// modules, so adding a module changes no shared file. RouterV1 adds its nodes to
// the permission catalog and registers its routes after the built-in modules.
type module struct {
	nodes    []permission.Node
	register func(moduleDeps)
}

// moduleDeps is what a module's register function gets to build its service.
type moduleDeps struct {
	Deps
	Router   fiber.Router // the /v1 group
	Auth     *authmw.Auth
	Realtime *realtimeservice.Service
}

// modules is filled by init functions, which all run before RouterV1.
var modules []module
