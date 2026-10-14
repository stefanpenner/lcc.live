package server

import (
	"net/http"

	"github.com/labstack/echo/v4"
	"github.com/stefanpenner/lcc-live/web/store"
)

// probeHeader marks a synthetic request made by a health or readiness probe,
// so it does not land in the user-facing page-view metrics.
const probeHeader = "X-LCC-Probe"

// warmup answers 503 for the routes that cannot work without image bytes,
// until the store's first fetch cycle lands.
//
// Mount it on /image/:id and /camera/* only. It must not go on the canyon
// pages: those emit <img src="/image/ID"> and touch no image bytes, so a cold
// page is a real page. It must not go on /healthcheck or /_/*: those have to
// stay answerable while the store warms, which is the point.
//
// store.Ready(ctx) is bounded three ways and never parks: the first cycle
// lands, the client disconnects, or the store's absolute startup deadline
// elapses. The deadline is absolute from NewStore, not per-request, so a
// request arriving late does not restart the clock and no later request waits
// again once it has fired.
//
// The gate sits inside middleware.TimeoutWithConfig, which wraps the handler
// in http.TimeoutHandler. That derives c.Request().Context() with the 30s
// deadline, so the context here carries both that deadline and a client
// disconnect. Verified against echo v4.13.4 middleware/timeout.go:125,149.
func warmup(live *store.Store) echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			if live.Ready(c.Request().Context()) {
				return next(c)
			}
			h := c.Response().Header()
			h.Set("Retry-After", "5")
			h.Set("Cache-Control", "no-store")
			return c.String(http.StatusServiceUnavailable, "warming up")
		}
	}
}
