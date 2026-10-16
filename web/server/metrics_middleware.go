package server

import (
	"strconv"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/stefanpenner/lcc-live/web/metrics"
)

// MetricsMiddleware records HTTP request metrics for Prometheus
func MetricsMiddleware() echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			// Track in-flight requests
			metrics.HTTPRequestsInFlight.Inc()
			defer metrics.HTTPRequestsInFlight.Dec()

			// Record start time
			start := time.Now()

			// Process request
			err := next(c)

			// Record duration and counts
			elapsed := time.Since(start)
			duration := elapsed.Seconds()
			status := responseStatus(c, err)
			method := c.Request().Method
			path := c.Path()

			// Store latency in context for logger to use
			c.Set("request_latency", elapsed)

			// Unmatched requests share one label: a raw path would mint a new series per scanner URL.
			if path == "" {
				path = "<other>"
			}

			statusStr := strconv.Itoa(status)

			// Record metrics
			metrics.HTTPRequestDuration.WithLabelValues(method, path, statusStr).Observe(duration)
			metrics.HTTPRequestsTotal.WithLabelValues(method, path, statusStr).Inc()

			return err
		}
	}
}
