package server

import (
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/stefanpenner/lcc-live/web/metrics"
	"github.com/stefanpenner/lcc-live/web/store"
)

type CameraImageMeta struct {
	ETag         string
	LastModified string
	Age          string
}

type CanyonPageData struct {
	*store.Canyon
	Title           string
	Path            string
	Nav             []CanyonLink
	RoadConditions  []store.RoadCondition
	Events          []store.Event
	WeatherStations map[string]*store.WeatherStation
	ImageMeta       map[string]CameraImageMeta
	AvalancheDanger *store.AvalancheDanger
	AltaStatus      *store.AltaStatus
	Dev             bool
	AlertCanyon     string
}

func CanyonRoute(s *store.Store, canyonID string) func(c echo.Context) error {
	return func(c echo.Context) error {
		// A health or readiness probe renders this page through e.ServeHTTP.
		// Counting those would make the page-view metric mostly synthetic.
		if c.Request().Header.Get(probeHeader) == "" {
			metrics.PageViewsTotal.WithLabelValues(canyonID).Inc()
		}

		page, ok := loadCanyonPage(s, canyonID)
		if !ok {
			return echo.NewHTTPError(http.StatusNotFound, "Unknown canyon")
		}

		notModified, err := cacheCanyon(c, page)
		if err != nil {
			return err
		}
		if notModified {
			return c.NoContent(http.StatusNotModified)
		}

		if c.Request().Method == http.MethodHead {
			return c.NoContent(http.StatusOK)
		}

		if wantsCanyonJSON(c) {
			return c.JSON(http.StatusOK, proxiedCanyon(c, page.Canyon))
		}
		page.Dev = c.Get("_dev_mode") != nil
		return c.Render(http.StatusOK, "canyon.html.tmpl", page)
	}
}

// loadCanyonPage returns false for an id the store does not know. The served
// canyon list (canyonCatalog) and the configured canyon list (data.json) are
// maintained independently, so an unknown id is a 404, never a panic in a
// request goroutine.
func loadCanyonPage(s *store.Store, canyonID string) (CanyonPageData, bool) {
	canyon, ok := s.Canyon(canyonID)
	if !ok {
		return CanyonPageData{}, false
	}
	roadConditions := SortRoadConditions(FilterRoadConditions(s.GetRoadConditions(canyonID)))
	events := SortEvents(FilterEvents(s.GetEvents(canyonID)))
	weatherStations := s.GetWeatherStationsForCanyon(canyon)
	imageMeta := make(map[string]CameraImageMeta, len(canyon.Cameras))
	for _, cam := range canyon.Cameras {
		if cam.Kind == "iframe" || cam.Kind == "roadstatus" {
			continue
		}
		if snap, exists := s.Get(cam.ID); exists && !snap.FetchedAt.IsZero() && snap.HTTPHeaders.Status == http.StatusOK {
			imageMeta[cam.ID] = CameraImageMeta{
				ETag:         snap.Image.ETag,
				LastModified: snap.FetchedAt.UTC().Format(time.RFC1123),
				Age:          formatImageAge(snap.FetchedAt),
			}
		}
	}
	avalancheDanger := s.GetAvalancheDanger()
	var altaStatus *store.AltaStatus
	if canyonID == "LCC" {
		altaStatus = s.GetAltaStatus()
	}
	link, _ := canyonLink(canyonID)
	return CanyonPageData{
		Canyon:          canyon,
		Title:           link.Title,
		Path:            link.Path,
		Nav:             canyonCatalog(),
		RoadConditions:  roadConditions,
		Events:          events,
		WeatherStations: weatherStations,
		ImageMeta:       imageMeta,
		AvalancheDanger: avalancheDanger,
		AltaStatus:      altaStatus,
		AlertCanyon:     canyonID,
	}, true
}

func formatImageAge(t time.Time) string {
	diff := int64(time.Since(t).Seconds())
	if diff < 60 {
		return "<1m"
	}
	if diff < 3600 {
		return fmt.Sprintf("%dm", diff/60)
	}
	if diff < 86400 {
		return fmt.Sprintf("%dh", diff/3600)
	}
	return fmt.Sprintf("%dd", diff/86400)
}

func cacheCanyon(c echo.Context, page CanyonPageData) (bool, error) {
	contentType := "text/html; charset=UTF-8"
	if wantsCanyonJSON(c) {
		contentType = "application/json; charset=UTF-8"
	}
	c.Response().Header().Set("Content-Type", contentType)

	_, notModified, err := SetCacheHeaders(c, CacheConfig{
		ETag: page.ETag,
		Hash: []any{
			page.RoadConditions,
			page.WeatherStations,
			page.Events,
			page.AvalancheDanger,
			page.AltaStatus,
		},
		DevMode: c.Get("_dev_mode") != nil,
	})
	return notModified, err
}

func wantsCanyonJSON(c echo.Context) bool {
	return strings.HasSuffix(c.Request().URL.Path, ".json")
}

// Image cameras go through /image so clients never hit UDOT, which blocks non-US IPs.
func proxiedCanyon(c echo.Context, canyon *store.Canyon) *store.Canyon {
	proxied := *canyon
	proxied.Cameras = make([]store.Camera, len(canyon.Cameras))
	for i, cam := range canyon.Cameras {
		if cam.Kind == "img" {
			cam.Src = c.Scheme() + "://" + c.Request().Host + "/image/" + cam.ID
		}
		proxied.Cameras[i] = cam
	}
	return &proxied
}
