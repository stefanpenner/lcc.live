package server

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"

	"github.com/labstack/echo/v4"
	"github.com/stefanpenner/lcc-live/web/store"
)

// HealthCheckRoute answers process liveness, and nothing else.
//
// Read this before adding a condition. web/fly.toml points http_service.checks
// here, and one machine runs (one volume, min_machines_running = 1). A failing
// service check makes the Fly proxy stop routing to that machine, so every
// condition in here is a switch that takes the whole site offline.
//
// Therefore: no condition may depend on a camera origin. Both of the old ones
// did. "!IsReady()" 503'd during warmup, and "!HasAnyLiveImage()" 503'd when
// every origin was unreachable, which depooled the only instance while the
// process was rendering real pages from cached images. Users got an edge 502
// for a problem that cost them nothing.
//
// What stays: the camera count, which is a config failure decided at boot from
// data.json and cannot regress from an upstream outage, and one page render,
// which catches a template regression and a blocked serve path.
//
// Freshness belongs in /_/ready and in lcc_camera_availability. All cameras
// down is an alert, not a reason to stop serving.
func HealthCheckRoute(live *store.Store) func(c echo.Context) error {
	return func(c echo.Context) error {
		if msg := unavailable(live); msg != "" {
			return c.String(http.StatusServiceUnavailable, msg)
		}

		// One render, not six. All six canyon paths share one template and one
		// handler, so the only per-canyon difference is upstream data, and that
		// is the thing we just decided must not depool the machine.
		first := canyonCatalog()[0]
		if err := proveHTML(c.Echo(), first.Path, first.Title); err != nil {
			return c.String(http.StatusServiceUnavailable,
				fmt.Sprintf("Healthcheck failed - %s route error: %v", first.ID, err))
		}

		return c.String(http.StatusOK, "OK")
	}
}

func unavailable(live *store.Store) string {
	lcc, lccOK := live.Canyon("LCC")
	bcc, bccOK := live.Canyon("BCC")
	if !lccOK && !bccOK {
		return "No canyons configured"
	}
	if cameraCount(lcc, lccOK)+cameraCount(bcc, bccOK) == 0 {
		return "No cameras configured"
	}
	return ""
}

func cameraCount(canyon *store.Canyon, ok bool) int {
	if !ok || canyon == nil {
		return 0
	}
	return len(canyon.Cameras)
}

// proveCanyonHTML renders every canyon page. Used by /_/ready, not by
// /healthcheck — see the contract above.
func proveCanyonHTML(e *echo.Echo) error {
	for _, link := range canyonCatalog() {
		if err := proveHTML(e, link.Path, link.Title); err != nil {
			return fmt.Errorf("%s route error: %v", link.ID, err)
		}
	}
	return nil
}

func proveHTML(e *echo.Echo, path, needle string) error {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	// Mark the synthetic request so the canyon route skips page-view metrics.
	// Without this, each check adds fake page views and request counts.
	req.Header.Set(probeHeader, "1")
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		return fmt.Errorf("returned status %d instead of 200", rec.Code)
	}

	body := rec.Body.String()
	if !strings.Contains(body, "<!DOCTYPE") {
		return fmt.Errorf("response is not valid HTML (missing DOCTYPE)")
	}
	if !strings.Contains(body, needle) {
		return fmt.Errorf("response missing expected content '%s'", needle)
	}
	return nil
}
