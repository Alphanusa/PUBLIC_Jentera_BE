package main

import (
	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/server"
	authservice "github.com/alphanusa/public_jentera_be/internal/modules/auth/service"

	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"runtime/debug"
	"strings"
	"syscall"
	"time"

	"github.com/alphanusa/public_jentera_be/db"
	"github.com/alphanusa/public_jentera_be/internal/common"
	commonmw "github.com/alphanusa/public_jentera_be/internal/common/middleware"
	"github.com/alphanusa/public_jentera_be/internal/router"

	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/log"
	"github.com/gofiber/fiber/v3/middleware/helmet"
	"github.com/gofiber/fiber/v3/middleware/recover"
	"github.com/gofiber/fiber/v3/middleware/requestid"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

func main() {
	// First, so every line from here on (env, DB, migrations) is logfmt.
	common.InitLogger()

	if err := common.EnvInit(); err != nil {
		log.Fatal(err)
	}
	if err := common.SetLogLevel(common.ENV.LOG_LEVEL); err != nil {
		log.Fatal(err)
	}
	// Checked here, not in EnvInit, so the migration CLI still runs without them.
	if err := common.ValidateSecretKey("SECRET_KEY", common.ENV.SECRET_KEY); err != nil {
		log.Fatal(err)
	}
	if err := common.ValidateLogin(common.ENV); err != nil {
		log.Fatal(err)
	}
	if err := common.ValidateAuditRetentionDays(common.ENV.AUDIT_RETENTION_DAYS); err != nil {
		log.Fatal(err)
	}
	if err := common.ValidateCacheProvider(common.ENV.CACHE_PROVIDER); err != nil {
		log.Fatal(err)
	}
	if err := common.ValidateTrustedProxies(common.ENV.TRUSTED_PROXIES); err != nil {
		log.Fatal(err)
	}
	agent, err := server.LoadAgentFiles(common.ENV.AGENT_DIR)
	if err != nil {
		log.Fatal(err)
	}
	vault, err := core.NewVault(common.ENV.SECRET_KEY)
	if err != nil {
		log.Fatal(err)
	}
	cache := common.NewCache()
	gormDB, err := common.OpenDB()
	if err != nil {
		log.Fatal(err)
	}
	sqlDB, err := gormDB.DB()
	if err != nil {
		log.Fatal(err)
	}
	db.RunMigrations()

	metricsServer := startMetricsServer(sqlDB)

	fiberConfig := fiber.Config{
		// Without these a client that sends or reads slowly (slowloris) holds a
		// connection open forever.
		ReadTimeout:  time.Duration(common.ENV.HTTP_READ_TIMEOUT_SECONDS) * time.Second,
		WriteTimeout: time.Duration(common.ENV.HTTP_WRITE_TIMEOUT_SECONDS) * time.Second,
		IdleTimeout:  time.Duration(common.ENV.HTTP_IDLE_TIMEOUT_SECONDS) * time.Second,
		// c.Bind() validates the structs it fills; AppErrorHandler answers the errors
		// that handlers return, including failed validation (400).
		StructValidator: common.NewValidator(),
		ErrorHandler:    common.AppErrorHandler,
	}
	if common.ENV.TRUSTED_PROXY_HEADER != "" {
		fiberConfig.ProxyHeader = common.ENV.TRUSTED_PROXY_HEADER
		// Without validation c.IP() returns the raw header, so any string (or a whole
		// "a, b, c" chain) would become the rate-limit key and the stored session IP.
		// With it, the chain is read from the right and the trusted proxies skipped.
		fiberConfig.EnableIPValidation = true
		// The client IP header is only honoured on connections from these proxies.
		fiberConfig.TrustProxy = true
		proxies := common.ENV.TRUSTED_PROXIES
		if len(proxies) == 0 {
			proxies = []string{"0.0.0.0/0", "::/0"}
			log.Warnf("TRUSTED_PROXY_HEADER=%s is trusted from any client, so the client IP (rate limits, session IPs) can be spoofed. Set TRUSTED_PROXIES to the proxy's IP or CIDR.", common.ENV.TRUSTED_PROXY_HEADER)
		}
		fiberConfig.TrustProxyConfig = fiber.TrustProxyConfig{Proxies: proxies}
	}

	app := fiber.New(fiberConfig)

	// First in the chain: a panic in any later middleware or handler becomes a 500
	// instead of killing the process. The stack trace is logged as one entry.
	app.Use(recover.New(recover.Config{
		EnableStackTrace: true,
		StackTraceHandler: func(c fiber.Ctx, e interface{}) {
			slog.Error("panic",
				"request_id", c.GetRespHeader(fiber.HeaderXRequestID),
				"panic", fmt.Sprint(e),
				"stack", string(debug.Stack()),
			)
		},
	}))

	// Behind a proxy that the settings do not name, every client gets the proxy's
	// IP; say so once in the log.
	if common.ENV.TRUSTED_PROXY_HEADER == "" {
		app.Use(commonmw.WarnUntrustedProxyHeader())
	}

	// Sets X-Request-ID on every response; the same ID appears in the access log
	// and in the body of 500 responses. Only a proxy that TRUSTED_PROXIES names may
	// hand in its own.
	app.Use(commonmw.TrustedRequestID(len(common.ENV.TRUSTED_PROXIES) > 0), requestid.New())
	// Puts the client IP, user agent, and request ID in the request's context for
	// the audit log.
	app.Use(commonmw.RequestInfo())

	app.Use(commonmw.AccessLog())
	app.Use(commonmw.RequestTimeout(time.Duration(common.ENV.REQUEST_TIMEOUT_SECONDS) * time.Second))

	// Security headers (X-Content-Type-Options, X-Frame-Options, Referrer-Policy, ...).
	// HSTS is left to the reverse proxy that terminates TLS. In development the API
	// docs are skipped: Cross-Origin-Embedder-Policy would block Swagger UI from its CDN.
	devDocs := common.IsDevelopment()
	app.Use(helmet.New(helmet.Config{
		Next: func(c fiber.Ctx) bool {
			return devDocs && (c.Path() == "/docs" || c.Path() == "/docs/openapi.yaml")
		},
	}))

	lifetime, stop := context.WithCancel(context.Background())
	defer stop()
	modules := router.Init(app, router.Deps{
		Lifetime: lifetime,
		DB:       gormDB,
		Cache:    cache,
		Vault:    vault,
		Agent:    agent,
		Provider: authservice.NewProvider(common.ENV.OIDC_ISSUER, common.ENV.OIDC_CLIENT_ID, common.ENV.OIDC_CLIENT_SECRET, common.ENV.OIDC_RESOURCE, common.ENV.PUBLIC_URL+"/v1/auth/callback"),
	})

	// Delete audit log entries older than AUDIT_RETENTION_DAYS, at start and every
	// hour; 0 keeps them all.
	if days := common.ENV.AUDIT_RETENTION_DAYS; days > 0 {
		modules.Audit.StartCleanup(lifetime, time.Hour, days)
	}
	modules.Logins.StartChecks(lifetime)
	modules.Apps.StartCleanup(lifetime)
	// Before anything that could hand out a permit.
	if err := modules.Emergency.Start(lifetime); err != nil {
		log.Fatal(err)
	}
	modules.Approvals.Start(lifetime)
	// The terminals first: they wait for their servers to connect.
	if err := modules.Terminals.Start(lifetime); err != nil {
		log.Fatal(err)
	}
	if err := modules.Actions.Start(lifetime); err != nil {
		log.Fatal(err)
	}
	// Ctrl+C may not have reached every session before Jentera stopped.
	if modules.Emergency.Check() != nil {
		_ = modules.Terminals.Halt(lifetime)
	}
	if err := modules.Servers.Start(lifetime); err != nil {
		log.Fatal(err)
	}

	// A route, not app.Use: when Fiber refuses a request before routing (body too
	// large, malformed request), it replays only the Use middleware to answer it,
	// so the access log then records that status instead of this 404.
	app.All("/*", func(c fiber.Ctx) error {
		return fiber.ErrNotFound
	})

	// Graceful shutdown
	go func() {
		addr := listenAddr(common.ENV.BIND_ADDRESS, common.ENV.BIND_PORT)
		log.Infow("Server listening", "addr", addr)
		if err := app.Listen(addr, listenConfig(common.ENV.BIND_ADDRESS)); err != nil {
			log.Fatalf("Failed to start server: %v", err)
		}
	}()

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, os.Interrupt, syscall.SIGTERM)
	<-quit

	log.Info("Shutting down server...")
	// On a timeout keep going: the remaining resources are still closed, then the
	// process exits with status 1.
	stop() // also closes the WebSockets, which would otherwise hold up the shutdown
	requestWait := shutdownTimeout(time.Duration(common.ENV.REQUEST_TIMEOUT_SECONDS) * time.Second)
	shutdownErr := app.ShutdownWithTimeout(requestWait)
	if shutdownErr != nil {
		log.Errorw("Requests still running at the shutdown timeout, closing anyway", "timeout", requestWait, "error", shutdownErr)
	}
	// Terminals and cleanup rounds may be in the middle of a query and still need the
	// database. Wait for them before closing
	// it, but not forever. From here on no new background work starts, also from
	// requests still running after the timeout above.
	backgroundDone := core.Background.Wait(10 * time.Second)
	if !backgroundDone {
		log.Error("Background work still running after 10s, closing anyway")
	}
	if metricsServer != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = metricsServer.Shutdown(ctx)
		cancel()
	}
	if err := sqlDB.Close(); err != nil {
		log.Warnw("Closing database failed", "error", err)
	}
	if err := cache.Close(); err != nil {
		log.Warnw("Closing cache failed", "error", err)
	}
	if shutdownErr != nil || !backgroundDone {
		os.Exit(1)
	}
	log.Info("Server exited gracefully")
}

// shutdownTimeout is how long shutdown waits for the requests in flight: as long as
// a request may run (REQUEST_TIMEOUT_SECONDS), or 10 seconds when requests have no
// deadline (0). A shorter wait would cut off requests that are still within their
// deadline. docker-compose.example.yml's stop_grace_period must cover this wait
// plus the rest of the shutdown.
func shutdownTimeout(requestTimeout time.Duration) time.Duration {
	if requestTimeout > 0 {
		return requestTimeout
	}
	return 10 * time.Second
}

// listenAddr joins BIND_ADDRESS and a port into a listen address. An IPv6 address
// needs brackets there ("[::]:8080"); a plain "::" + ":8080" does not parse. A
// BIND_ADDRESS written with brackets ("[::]") is accepted too.
func listenAddr(host, port string) string {
	return net.JoinHostPort(strings.Trim(host, "[]"), port)
}

// listenConfig returns the API's listen settings for BIND_ADDRESS. The startup
// banner is multi-line box art; the "Server listening" line replaces it. Fiber
// listens on tcp4 by default, which cannot listen on an IPv6 address ("::" would
// listen on IPv4 only, "::1" fails), so an IPv6 address, the only kind with a
// colon, gets tcp; "::" then listens on IPv6 and IPv4.
func listenConfig(host string) fiber.ListenConfig {
	network := fiber.NetworkTCP4
	if strings.Contains(host, ":") {
		network = fiber.NetworkTCP
	}
	return fiber.ListenConfig{DisableStartupMessage: true, ListenerNetwork: network}
}

// startMetricsServer serves Prometheus metrics at /metrics on METRICS_PORT, a port
// apart from the API so the reverse proxy (Traefik in Dokploy) never routes to it;
// Prometheus scrapes it inside the Docker network. It covers Go runtime, process and
// database pool statistics plus the HTTP metrics the access log records. It returns
// nil when METRICS_PORT is empty.
func startMetricsServer(sqlDB *sql.DB) *http.Server {
	if common.ENV.METRICS_PORT == "" {
		return nil
	}
	reg := prometheus.NewRegistry()
	reg.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
		collectors.NewDBStatsCollector(sqlDB, common.ENV.DB_NAME),
	)
	commonmw.RegisterHTTPMetrics(reg)

	mux := http.NewServeMux()
	mux.Handle("/metrics", promhttp.HandlerFor(reg, promhttp.HandlerOpts{}))
	srv := &http.Server{
		Addr:              listenAddr(common.ENV.BIND_ADDRESS, common.ENV.METRICS_PORT),
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		log.Infow("Metrics listening", "addr", srv.Addr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Errorw("Metrics server stopped", "error", err)
		}
	}()
	return srv
}
