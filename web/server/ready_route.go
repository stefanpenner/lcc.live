package server

import (
	"net/http"

	"github.com/labstack/echo/v4"
	"github.com/stefanpenner/lcc-live/web/store"
)

// ReadyReport is the deep health answer: is this process actually doing its
// job, not merely alive.
type ReadyReport struct {
	Ready       bool   `json:"ready"`
	StoreReady  bool   `json:"storeReady"`
	LiveImages  int    `json:"liveImages"`
	TotalImages int    `json:"totalImages"`
	Pages       string `json:"pages"`
	// NewestSuccessAgeSeconds is -1 when no camera has ever succeeded.
	NewestSuccessAgeSeconds float64 `json:"newestSuccessAgeSeconds"`
}

// ReadyRoute reports deep readiness at /_/ready.
//
// Nothing in the Fly proxy polls this. A 503 here means "alert a human", never
// "stop routing" — that distinction is the whole reason this route exists
// separately from /healthcheck. Camera origins being down is an alert. It is
// not a reason to take the site offline.
func ReadyRoute(live *store.Store) func(c echo.Context) error {
	return func(c echo.Context) error {
		liveImages, totalImages := live.LiveImageCount()

		pages := "ok"
		if err := proveCanyonHTML(c.Echo()); err != nil {
			pages = err.Error()
		}

		age := -1.0
		if d, ok := live.NewestSuccessAge(); ok {
			age = d.Seconds()
		}

		report := ReadyReport{
			StoreReady:              live.IsReady(),
			LiveImages:              liveImages,
			TotalImages:             totalImages,
			Pages:                   pages,
			NewestSuccessAgeSeconds: age,
		}
		report.Ready = report.StoreReady && liveImages > 0 && pages == "ok"

		status := http.StatusOK
		if !report.Ready {
			status = http.StatusServiceUnavailable
		}
		return c.JSON(status, report)
	}
}
