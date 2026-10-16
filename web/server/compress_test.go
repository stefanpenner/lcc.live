package server

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"testing/fstest"

	"github.com/labstack/echo/v4"
	"github.com/stefanpenner/lcc-live/web/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// compressServer serves a real store holding a body big enough that gzip
// would visibly change it.
func compressServer(t *testing.T) (*echo.Echo, string, []byte) {
	t.Helper()
	jpeg := bytes.Repeat([]byte{0xFF, 0xD8, 0xFF, 0xE0, 'J', 'F', 'I', 'F'}, 512)
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		w.Write(jpeg)
	}))
	t.Cleanup(origin.Close)

	s := store.NewStore(&store.Canyons{
		LCC: store.Canyon{
			Name:    "Little Cottonwood Canyon",
			Cameras: []store.Camera{{ID: "lcc-cam1", Kind: "img", Src: origin.URL + "/a.jpg", Alt: "LCC Camera 1", Canyon: "LCC"}},
		},
		BCC: store.Canyon{Name: "Big Cottonwood Canyon"},
	})
	s.FetchImages(context.Background())

	app, err := Start(ServerConfig{Store: s, StaticFS: fstest.MapFS{}, TemplateFS: testTemplates()})
	require.NoError(t, err)
	return app, s.MustCanyon("LCC").Cameras[0].ID, jpeg
}

func getGzip(app *echo.Echo, path string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	return rec
}

func TestImageRoute_IsNotGzipped(t *testing.T) {
	app, id, jpeg := compressServer(t)
	rec := getGzip(app, "/image/"+id)

	require.Equal(t, http.StatusOK, rec.Code)
	assert.Empty(t, rec.Header().Get("Content-Encoding"))
	assert.Equal(t, strconv.Itoa(len(jpeg)), rec.Header().Get("Content-Length"))
	assert.Equal(t, jpeg, rec.Body.Bytes())
}

func TestTextRoutes_StillGzipped(t *testing.T) {
	app, _, _ := compressServer(t)
	for _, path := range []string{"/", "/.json"} {
		rec := getGzip(app, path)
		require.Equal(t, http.StatusOK, rec.Code, path)
		assert.Equal(t, "gzip", rec.Header().Get("Content-Encoding"), path)
	}
}

func TestCountRequests_UnroutedPathCountsAsError(t *testing.T) {
	app, _, _ := compressServer(t)
	var reqs, errs int64
	oldReq, oldErr := RequestCounter, ErrorCounter
	RequestCounter, ErrorCounter = &reqs, &errs
	t.Cleanup(func() { RequestCounter, ErrorCounter = oldReq, oldErr })

	rec := get(t, app, "/no/such/route")

	require.Equal(t, http.StatusNotFound, rec.Code)
	assert.Equal(t, int64(1), reqs)
	assert.Equal(t, int64(1), errs)
}
