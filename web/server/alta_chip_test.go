package server

import (
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stefanpenner/lcc-live/web/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const altaRoadMessage = "Currently closed due to wintry conditions."

func TestCanyonRoute_AltaSummerRoadChip(t *testing.T) {
	canyons := &store.Canyons{
		LCC: store.Canyon{
			Name:   "LCC",
			ETag:   "\"alta-lcc-etag\"",
			Status: store.Camera{Kind: "img", Src: "http://127.0.0.1:1/status.jpg", Alt: "LCC Status", Canyon: "LCC"},
		},
		BCC: store.Canyon{
			Name:   "BCC",
			ETag:   "\"alta-bcc-etag\"",
			Status: store.Camera{Kind: "img", Src: "http://127.0.0.1:1/status.jpg", Alt: "BCC Status", Canyon: "BCC"},
		},
	}
	st := store.NewStore(canyons)
	st.UpdateAltaStatus(store.AltaStatus{
		ParkingStatus: "Open",
		RoadStatus:    "Closed",
		RoadMessage:   altaRoadMessage,
	})

	// Real templates, so the test covers what users see on first paint.
	app, err := Start(ServerConfig{
		Store:      st,
		StaticFS:   fstest.MapFS{"test.css": &fstest.MapFile{Data: []byte("body{}")}},
		TemplateFS: os.DirFS("../templates"),
	})
	require.NoError(t, err)

	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	require.Equal(t, 200, rec.Code)

	body := rec.Body.String()
	assert.Contains(t, body, "Alta summer rd: Closed")
	assert.Contains(t, body, `aria-label="Alta summer road to Albion Basin: Closed. `+altaRoadMessage+`"`)
	assert.NotContains(t, body, "Alta road:")
}

// The server template and the client poller (script.mjs) both hardcode the
// label. They cannot share a constant, so this guards against drift.
func TestAltaRoadLabelDrift(t *testing.T) {
	for _, path := range []string{
		"../templates/canyon.html.tmpl",
		"../static/script.mjs",
	} {
		b, err := os.ReadFile(path)
		require.NoError(t, err, path)
		src := string(b)
		assert.True(t, strings.Contains(src, "Alta summer rd: "), "%s lacks %q", path, "Alta summer rd: ")
		assert.False(t, strings.Contains(src, "Alta road: "), "%s still has %q", path, "Alta road: ")
	}
}
