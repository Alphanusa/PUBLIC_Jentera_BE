package middleware

import (
	"strconv"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/prometheus/client_golang/prometheus"
)

var (
	httpRequests = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "http_requests_total",
		Help: "HTTP requests by method, route pattern and status.",
	}, []string{"method", "route", "status"})

	httpDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "http_request_duration_seconds",
		Help:    "HTTP request duration in seconds by method and route pattern.",
		Buckets: prometheus.DefBuckets,
	}, []string{"method", "route"})

	metricsEnabled bool
)

// RegisterHTTPMetrics adds the HTTP metrics to reg. From then on the access log
// (AccessLog) records every request in them, so the status and latency are the same
// as the ones logged.
func RegisterHTTPMetrics(reg prometheus.Registerer) {
	reg.MustRegister(httpRequests, httpDuration)
	metricsEnabled = true
}

// observeRequest records one request. The route label is the route pattern, such as
// /v1/user/:id, not the raw path, so IDs do not create new series. A request that
// matched no route is labelled "unmatched": Fiber then leaves c.Route() on the last
// app.Use middleware, whose path "/" only a real route for "/" would share.
func observeRequest(c fiber.Ctx, status int, elapsed time.Duration) {
	if !metricsEnabled {
		return
	}
	route := "unmatched"
	if r := c.Route(); r != nil && (r.Path != "/" || c.Path() == "/") {
		route = r.Path
	}
	method := methodLabel(c.Method())
	httpRequests.WithLabelValues(method, route, strconv.Itoa(status)).Inc()
	httpDuration.WithLabelValues(method, route).Observe(elapsed.Seconds())
}

// methodLabel returns the standard method name as a constant string. c.Method()
// points into a request buffer that Fiber reuses, so storing it as a label would
// let a later request rewrite it (a GET series turning into "DEL"). Methods outside
// the standard set become "other".
func methodLabel(m string) string {
	for _, known := range fiber.DefaultMethods {
		if m == known {
			return known
		}
	}
	return "other"
}
