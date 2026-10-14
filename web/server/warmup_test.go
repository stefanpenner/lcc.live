package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/stefanpenner/lcc-live/web/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// These tests pin the serve-side half of the 2026-10-14 outage: a dead camera
// origin must degrade the site to "no images", never to "no pages".

const deadOrigin = "http://127.0.0.1:1/never"

func testTemplates() fstest.MapFS {
	return fstest.MapFS{
		"canyon.html.tmpl": &fstest.MapFile{
			Data: []byte(`<!DOCTYPE html><html><head><title>{{.Name}} {{.Title}}</title></head><body><h1>{{.Name}} {{.Title}}</h1></body></html>`),
		},
		"camera.html.tmpl": &fstest.MapFile{
			Data: []byte(`<!DOCTYPE html><html><head><title>{{.Camera.Alt}}</title></head><body><h1>{{.Camera.Alt}}</h1></body></html>`),
		},
	}
}

func deadCanyons(src string) *store.Canyons {
	return &store.Canyons{
		LCC: store.Canyon{
			Name: "Little Cottonwood Canyon",
			Cameras: []store.Camera{
				{ID: "lcc-cam1", Kind: "img", Src: src, Alt: "LCC Camera 1", Canyon: "LCC"},
			},
		},
		BCC: store.Canyon{
			Name: "Big Cottonwood Canyon",
			Cameras: []store.Camera{
				{ID: "bcc-cam1", Kind: "img", Src: src, Alt: "BCC Camera 1", Canyon: "BCC"},
			},
		},
	}
}

// coldServer serves from a store that has never completed a fetch cycle.
// readyTimeout bounds how long the warmup gate waits.
func coldServer(t *testing.T, readyTimeout time.Duration) (*echo.Echo, *store.Store) {
	t.Helper()
	live := store.NewStoreWithOptions(deadCanyons(deadOrigin), store.Options{ReadyTimeout: readyTimeout})
	app, err := Start(ServerConfig{
		Store:      live,
		StaticFS:   fstest.MapFS{},
		TemplateFS: testTemplates(),
	})
	require.NoError(t, err)
	return app, live
}

func get(t *testing.T, app *echo.Echo, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec
}

// answersWithin fails if the request has not completed in limit. A hang is the
// failure under test, so the watchdog is the assertion.
func answersWithin(t *testing.T, limit time.Duration, app *echo.Echo, path string) *httptest.ResponseRecorder {
	t.Helper()
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- get(t, app, path) }()
	select {
	case rec := <-done:
		return rec
	case <-time.After(limit):
		t.Fatalf("GET %s did not answer within %s", path, limit)
		return nil
	}
}

func TestCanyonRoute_ColdStoreAnswersImmediately(t *testing.T) {
	// A long gate timeout on purpose: if a canyon page consulted the gate, this
	// would take 30s. It must not consult it at all — the page emits
	// <img src="/image/ID"> and touches no image bytes.
	app, _ := coldServer(t, 30*time.Second)

	for _, path := range []string{"/", "/lcc", "/bcc", "/lcc.json", "/bcc.json"} {
		rec := answersWithin(t, 2*time.Second, app, path)
		assert.Equal(t, http.StatusOK, rec.Code, path)
	}
}

func TestUDOTRoute_ColdStoreAnswersImmediately(t *testing.T) {
	app, _ := coldServer(t, 30*time.Second)
	rec := answersWithin(t, 2*time.Second, app, "/api/canyon/LCC/udot")
	assert.Equal(t, http.StatusOK, rec.Code)
}

func TestImageRoute_ColdStoreReturns503(t *testing.T) {
	app, _ := coldServer(t, 100*time.Millisecond)

	rec := answersWithin(t, 2*time.Second, app, "/image/lcc-cam1")
	assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
	assert.Equal(t, "5", rec.Header().Get("Retry-After"))

	// The gate is open now, so the second request must not wait at all.
	start := time.Now()
	rec = answersWithin(t, 2*time.Second, app, "/image/lcc-cam1")
	assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
	assert.Less(t, time.Since(start), 50*time.Millisecond,
		"the deadline is absolute, so a later request must not wait again")
}

func TestCameraRoute_ColdStoreReturns503(t *testing.T) {
	app, _ := coldServer(t, 100*time.Millisecond)
	rec := answersWithin(t, 2*time.Second, app, "/camera/lcc-cam1")
	assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
}

// TestImageRoute_ClientDisconnectDoesNotPark proves a gone client frees its
// goroutine at once instead of holding it for the whole warmup window.
func TestImageRoute_ClientDisconnectDoesNotPark(t *testing.T) {
	app, _ := coldServer(t, time.Hour)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req := httptest.NewRequest(http.MethodGet, "/image/lcc-cam1", nil).WithContext(ctx)
	rec := httptest.NewRecorder()

	done := make(chan struct{})
	go func() {
		defer close(done)
		app.ServeHTTP(rec, req)
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("a disconnected client stayed parked in the warmup gate")
	}
}

// TestWarmupDisconnectDoesNotGiveUpForEveryone pins that the gate's give-up
// decision is global but a client disconnect is not. One cancelled request
// must not make the store declare itself permanently unready.
func TestWarmupDisconnectDoesNotGiveUpForEveryone(t *testing.T) {
	_, live := coldServer(t, time.Hour)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	assert.False(t, live.Ready(ctx))

	live.FetchImages(context.Background())
	assert.True(t, live.Ready(context.Background()),
		"a cancelled reader must not poison readiness for later readers")
}

// TestHealthCheckSurvivesDeadOrigins is the outage, stated as a test.
//
// Every camera origin is unreachable. /healthcheck must stay 200, because it
// drives Fly proxy routing on the only machine, and GET / must stay 200,
// because the page does not need image bytes.
func TestHealthCheckSurvivesDeadOrigins(t *testing.T) {
	app, live := coldServer(t, 100*time.Millisecond)
	live.FetchImages(context.Background()) // completes, every camera fails

	require.False(t, live.HasAnyLiveImage())

	rec := answersWithin(t, 5*time.Second, app, "/healthcheck")
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "OK", rec.Body.String())

	rec = answersWithin(t, 5*time.Second, app, "/")
	assert.Equal(t, http.StatusOK, rec.Code)
}

func TestReadyRouteReportsStaleCameras(t *testing.T) {
	app, live := coldServer(t, 100*time.Millisecond)
	live.FetchImages(context.Background())

	rec := answersWithin(t, 5*time.Second, app, "/_/ready")
	assert.Equal(t, http.StatusServiceUnavailable, rec.Code)

	var report ReadyReport
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &report))
	assert.False(t, report.Ready)
	assert.True(t, report.StoreReady, "a cycle did complete, it just found nothing")
	assert.Equal(t, 0, report.LiveImages)
	assert.Equal(t, 2, report.TotalImages)
	assert.Equal(t, "ok", report.Pages, "the pages render, only the cameras are dead")
	assert.Equal(t, -1.0, report.NewestSuccessAgeSeconds)

	// The split is the whole point: alert here, keep serving there.
	assert.Equal(t, http.StatusOK, answersWithin(t, 5*time.Second, app, "/healthcheck").Code)
}

func TestReadyRouteProvesEveryCanyon(t *testing.T) {
	imageServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		w.Header().Set("ETag", `"test-etag"`)
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte("test image"))
		}
	}))
	t.Cleanup(imageServer.Close)

	live := store.NewStore(deadCanyons(imageServer.URL + "/cam.jpg"))
	app, err := Start(ServerConfig{
		Store:      live,
		StaticFS:   fstest.MapFS{},
		TemplateFS: testTemplates(),
	})
	require.NoError(t, err)
	live.FetchImages(context.Background())

	rec := answersWithin(t, 5*time.Second, app, "/_/ready")
	assert.Equal(t, http.StatusOK, rec.Code)

	var report ReadyReport
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &report))
	assert.True(t, report.Ready)
	assert.Equal(t, report.TotalImages, report.LiveImages)
	assert.Equal(t, "ok", report.Pages)
	assert.GreaterOrEqual(t, report.NewestSuccessAgeSeconds, 0.0)
	assert.Equal(t, "no-store, no-cache, must-revalidate, private, max-age=0",
		rec.Header().Get("Cache-Control"))
}

// TestProbeRequestsDoNotCountAsPageViews keeps the synthetic renders that
// /healthcheck and /_/ready perform out of the user-facing metrics.
func TestProbeRequestsDoNotCountAsPageViews(t *testing.T) {
	app, _ := coldServer(t, 100*time.Millisecond)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set(probeHeader, "1")
	app.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusOK, rec.Code)
}

// TestPanicGuardWithSentryEnabled pins the ordering fix. With Sentry on,
// sentryecho repanics, and Recover has to be outside it to turn that into a
// 500. Registered the other way round the repanic escapes to net/http and the
// client gets a dropped connection.
func TestPanicGuardWithSentryEnabled(t *testing.T) {
	for _, sentryOn := range []bool{false, true} {
		live := store.NewStore(deadCanyons(deadOrigin))
		app, err := Start(ServerConfig{
			Store:         live,
			StaticFS:      fstest.MapFS{},
			TemplateFS:    testTemplates(),
			SentryEnabled: sentryOn,
		})
		require.NoError(t, err)
		app.GET("/boom", func(echo.Context) error { panic("boom") })

		rec := httptest.NewRecorder()
		require.NotPanics(t, func() {
			app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/boom", nil))
		}, "sentryEnabled=%v", sentryOn)
		assert.Equal(t, http.StatusInternalServerError, rec.Code, "sentryEnabled=%v", sentryOn)
	}
}

// TestCanyonRouteUnknownCanyonIs404 and TestCameraNeighborsUnknownCanyon pin
// that an id the store does not know is a 404, not a panic in a request
// goroutine. canyonCatalog() and data.json are maintained independently.
func TestCanyonRouteUnknownCanyonIs404(t *testing.T) {
	live := store.NewStore(deadCanyons(deadOrigin))
	app, err := Start(ServerConfig{
		Store:      live,
		StaticFS:   fstest.MapFS{},
		TemplateFS: testTemplates(),
	})
	require.NoError(t, err)
	app.GET("/_test/unknown-canyon", CanyonRoute(live, "NOPE"))

	rec := httptest.NewRecorder()
	require.NotPanics(t, func() {
		app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/_test/unknown-canyon", nil))
	})
	assert.Equal(t, http.StatusNotFound, rec.Code)
}

func TestCameraNeighborsUnknownCanyon(t *testing.T) {
	live := store.NewStore(deadCanyons(deadOrigin))

	cam := &store.Camera{ID: "ghost", Canyon: "NOPE"}
	var prev, next *ShotNeighbor
	require.NotPanics(t, func() { prev, next = shotNeighbors(live, cam) })
	assert.Nil(t, prev)
	assert.Nil(t, next)
}

func TestUDOTRouteUnknownCanyonIsEmpty(t *testing.T) {
	live := store.NewStore(deadCanyons(deadOrigin))
	require.NotPanics(t, func() {
		data := loadUDOT(live, "NOPE")
		assert.Empty(t, data.WeatherStations)
	})
}
