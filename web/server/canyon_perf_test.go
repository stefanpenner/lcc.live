package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/stefanpenner/lcc-live/web/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCanyonRoute_SSRImageMetaAndSVGSprite(t *testing.T) {
	imgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		w.Header().Set("ETag", `"cam-etag-1"`)
		_, _ = w.Write([]byte("jpeg-bytes"))
	}))
	t.Cleanup(imgSrv.Close)

	wsID := 2001
	now := time.Now().Unix()
	canyons := &store.Canyons{
		LCC: store.Canyon{
			Name:   "Little Cottonwood Canyon",
			ETag:   `"perf-lcc-etag"`,
			Status: store.Camera{Kind: "img", Src: imgSrv.URL + "/status.jpg", Alt: "LCC Status", Canyon: "LCC"},
			Cameras: []store.Camera{
				{ID: "c1", Kind: "img", Src: imgSrv.URL + "/c1.jpg", Alt: "Cam One", Canyon: "LCC", WeatherStationId: &wsID},
				{ID: "c2", Kind: "img", Src: imgSrv.URL + "/c2.jpg", Alt: "Cam Two", Canyon: "LCC", WeatherStationId: &wsID},
				{ID: "c3", Kind: "img", Src: imgSrv.URL + "/c3.jpg", Alt: "Cam Three", Canyon: "LCC", WeatherStationId: &wsID},
			},
		},
		BCC: store.Canyon{
			Name:   "Big Cottonwood Canyon",
			ETag:   `"perf-bcc-etag"`,
			Status: store.Camera{Kind: "img", Src: imgSrv.URL + "/status.jpg", Alt: "BCC Status", Canyon: "BCC"},
		},
	}
	st := store.NewStore(canyons)
	st.FetchImages(context.Background())
	st.StoreWeatherStationsById([]store.WeatherStation{
		{Id: wsID, StationName: "Snow Station", AirTemperature: strPtr("20.0"), Precipitation: strPtr("Yes"), LastUpdated: now},
	})

	app, err := Start(ServerConfig{
		Store:      st,
		StaticFS:   fstest.MapFS{"test.css": &fstest.MapFile{Data: []byte("body{}")}},
		TemplateFS: os.DirFS("../templates"),
	})
	require.NoError(t, err)

	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()

	// SSR image metadata eliminates initial HEAD storm and paints age badges immediately.
	snap, ok := st.Get(st.MustCanyon("LCC").Cameras[0].ID)
	require.True(t, ok)
	require.NotEmpty(t, snap.Image.ETag)
	assert.Equal(t, 3, strings.Count(body, `data-last-modified="`))
	assert.Equal(t, 3, strings.Count(body, `data-etag="`+strings.ReplaceAll(snap.Image.ETag, `"`, `&#34;`)+`"`))
	assert.Equal(t, 3, strings.Count(body, `<span class="image-age">&lt;1m</span>`))

	// Sending that SSR data-etag in If-None-Match to /image/:id must return 304.
	imgReq := httptest.NewRequest(http.MethodGet, "/image/"+st.MustCanyon("LCC").Cameras[0].ID, nil)
	imgReq.Header.Set("If-None-Match", snap.Image.ETag)
	imgRec := httptest.NewRecorder()
	app.ServeHTTP(imgRec, imgReq)
	assert.Equal(t, http.StatusNotModified, imgRec.Code)

	// SVG sprite defines each icon path once and references via <use href="#..."/>.
	assert.Contains(t, body, `<symbol id="i-expand"`)
	assert.Contains(t, body, `<symbol id="i-share"`)
	assert.Contains(t, body, `<symbol id="i-snow"`)
	assert.Equal(t, 3, strings.Count(body, `<use href="#i-expand"`))
	assert.Equal(t, 3, strings.Count(body, `<use href="#i-share"`))
	assert.Equal(t, 3, strings.Count(body, `<use href="#i-snow"`))
	assert.Equal(t, 1, strings.Count(body, `d="M4 8V4m0 0h4`), "expand path should appear only once in the SVG sprite")
	assert.Equal(t, 1, strings.Count(body, `d="M8.684 13.342`), "share path should appear only once in the SVG sprite")
}

func TestScriptMJS_ConditionalReloadAndBackgroundPause(t *testing.T) {
	b, err := os.ReadFile("../static/script.mjs")
	require.NoError(t, err)
	src := string(b)

	// Must never fetch updated images with force-cache (serves stale bytes!).
	assert.NotContains(t, src, "force-cache")
	// Must use conditional GET with If-None-Match in ImageReloader.
	assert.Contains(t, src, "If-None-Match")
	assert.Contains(t, src, "response.status === 304")
	// Both ImageReloader and UDOTPoller must check document.hidden to pause in background tabs.
	assert.GreaterOrEqual(t, strings.Count(src, "document.hidden"), 4)
}
