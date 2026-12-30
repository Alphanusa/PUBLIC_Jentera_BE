package router

import (
	"time"

	"template/internal/common"
	"template/internal/common/permission"
	auditcontroller "template/internal/modules/audit/controller"
	auditrepo "template/internal/modules/audit/repository"
	auditservice "template/internal/modules/audit/service"
	authcontroller "template/internal/modules/auth/controller"
	authmw "template/internal/modules/auth/middleware"
	authrepo "template/internal/modules/auth/repository"
	authservice "template/internal/modules/auth/service"
	mastercontroller "template/internal/modules/master/controller"
	masterrepo "template/internal/modules/master/repository"
	masterservice "template/internal/modules/master/service"
	realtimecontroller "template/internal/modules/realtime/controller"
	realtimeservice "template/internal/modules/realtime/service"
	templatecontroller "template/internal/modules/template/controller"
	templaterepo "template/internal/modules/template/repository"
	templateservice "template/internal/modules/template/service"
	uploadscontroller "template/internal/modules/uploads/controller"
	uploadsrepo "template/internal/modules/uploads/repository"
	uploadsservice "template/internal/modules/uploads/service"
	usercontroller "template/internal/modules/user/controller"
	userrepo "template/internal/modules/user/repository"
	userservice "template/internal/modules/user/service"

	"github.com/gofiber/fiber/v3"
)

// RouterV1 builds every module (repository → service → controller) and registers
// its routes under /v1. The built-in modules are wired here; modules made by make
// new-module wire themselves from their own file (see modules.go).
func RouterV1(app *fiber.App, deps Deps) *Modules {
	router := app.Group("/v1")
	env := common.ENV

	// Every node a module checks. A token built for another node list (by another
	// version of the API, during a deploy) has its permissions read from the
	// database instead.
	nodes := [][]permission.Node{
		authcontroller.Nodes,
		usercontroller.Nodes,
		mastercontroller.Nodes,
		templatecontroller.Nodes,
		auditcontroller.Nodes,
	}
	for _, m := range modules {
		nodes = append(nodes, m.nodes)
	}
	catalog := permission.MustCatalog(nodes...)

	audit := auditservice.New(auditrepo.New(deps.DB))
	users := userrepo.New(deps.DB)
	authRepo := authrepo.New(deps.DB)
	perms := authservice.NewPermissions(authRepo, users, audit, catalog, env.PERMISSION_VERSION_TTL_SECONDS*time.Second)
	auth := authmw.New(env.SECRET_KEY, catalog, perms, authRepo)

	rt := realtimeservice.New(realtimeservice.Config{
		Enabled:    common.CentrifugoEnabled(),
		HMACSecret: env.CENTRIFUGO_TOKEN_HMAC_SECRET_KEY,
		TokenTTL:   env.ACCESS_TOKEN_DURATION_MINUTES * time.Minute,
	})

	authSvc := authservice.New(users, authRepo, authRepo, perms, deps.Cache, deps.Mailer, audit, authservice.Config{
		SecretKey:               env.SECRET_KEY,
		AccessTokenTTL:          env.ACCESS_TOKEN_DURATION_MINUTES * time.Minute,
		RefreshTokenTTL:         env.REFRESH_TOKEN_DURATION_DAYS * 24 * time.Hour,
		RefreshTokenMaxLifetime: env.REFRESH_TOKEN_MAX_LIFETIME_DAYS * 24 * time.Hour,
		SudoTTL:                 env.SUDO_DURATION_MINUTES * time.Minute,
		FrontendURL:             env.FRONTEND_URL,
		VerifyTokenTTL:          env.EMAIL_VERIFY_TOKEN_HOURS * time.Hour,
		ResetTokenTTL:           env.PASSWORD_RESET_TOKEN_MINUTES * time.Minute,
		NoMail:                  env.MAIL_PROVIDER == "none",
	})
	uploads := uploadsservice.New(uploadsrepo.New(deps.DB), deps.S3, uploadsservice.Config{
		Bucket:        env.S3_BUCKET,
		PresignExpiry: env.S3_PRESIGN_EXPIRY_MINUTES * time.Minute,
	})

	authcontroller.Register(router, authSvc, perms, auth, deps.Cache, env.AUTH_ALLOW_REGISTER)
	mastercontroller.Register(router, masterservice.New(masterrepo.New(deps.DB)), auth)
	usercontroller.Register(router, userservice.New(users, authRepo, perms, authSvc, audit), auth)
	templatecontroller.Register(router, templateservice.New(templaterepo.New(deps.DB), deps.Centrifugo), auth, rt)
	uploadscontroller.Register(router, uploads, auth)
	realtimecontroller.Register(router, rt, auth)
	auditcontroller.Register(router, audit, auth)
	for _, m := range modules {
		m.register(moduleDeps{Deps: deps, Router: router, Auth: auth, Realtime: rt})
	}

	return &Modules{Uploads: uploads, Auth: authSvc, Audit: audit}
}
