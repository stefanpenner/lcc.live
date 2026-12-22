package server

import (
	"encoding/json"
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

func strPtr(s string) *string { return &s }

func TestPrecipitationNoDoesNotRenderIcon(t *testing.T) {
	dryID, wetID := 1001, 1002
	now := time.Now().Unix()

	canyons := &store.Canyons{
		LCC: store.Canyon{
			Name:   "Little Cottonwood Canyon",
			ETag:   "\"precip-lcc-etag\"",
			Status: store.Camera{Kind: "img", Src: "http://127.0.0.1:1/status.jpg", Alt: "LCC Status", Canyon: "LCC"},
			Cameras: []store.Camera{
				{ID: "dry-cam", Kind: "img", Src: "http://127.0.0.1:1/dry.jpg", Alt: "Dry Cam", Canyon: "LCC", WeatherStationId: &dryID},
				{ID: "wet-cam", Kind: "img", Src: "http://127.0.0.1:1/wet.jpg", Alt: "Wet Cam", Canyon: "LCC", WeatherStationId: &wetID},
			},
		},
		BCC: store.Canyon{
			Name:   "Big Cottonwood Canyon",
			ETag:   "\"precip-bcc-etag\"",
			Status: store.Camera{Kind: "img", Src: "http://127.0.0.1:1/status.jpg", Alt: "BCC Status", Canyon: "BCC"},
		},
	}
	st := store.NewStore(canyons)
	st.StoreWeatherStationsById([]store.WeatherStation{
		{Id: dryID, StationName: "Dry Station", AirTemperature: strPtr("20.0"), Precipitation: strPtr("No"), LastUpdated: now},
		{Id: wetID, StationName: "Wet Station", AirTemperature: strPtr("20.0"), Precipitation: strPtr("Yes"), LastUpdated: now},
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

	// Only Wet Cam ("Yes") should render a precip-icon, NOT Dry Cam ("No").
	assert.Equal(t, 1, strings.Count(rec.Body.String(), `class="precip-icon"`))

	// Client script.mjs must also guard Precipitation against "No"/"None"/"False".
	scriptBytes, err := os.ReadFile("../static/script.mjs")
	require.NoError(t, err)
	assert.Contains(t, string(scriptBytes), "hasPrecipitation(")
}

func TestEventChips_MeaningfulLabelsTooltipsAndDedupe(t *testing.T) {
	canyons := &store.Canyons{
		LCC: store.Canyon{
			Name:   "Little Cottonwood Canyon",
			ETag:   "\"ev-lcc-etag\"",
			Status: store.Camera{Kind: "img", Src: "http://127.0.0.1:1/status.jpg", Alt: "LCC Status", Canyon: "LCC"},
		},
		Provo: store.Canyon{
			Name:   "Provo Canyon",
			ETag:   "\"ev-provo-etag\"",
			Status: store.Camera{Kind: "img", Src: "http://127.0.0.1:1/status.jpg", Alt: "Provo Status", Canyon: "Provo"},
		},
		AVBH: store.Canyon{
			Name:   "Apple Valley to Brian Head",
			ETag:   "\"ev-avbh-etag\"",
			Status: store.Camera{Kind: "img", Src: "http://127.0.0.1:1/status.jpg", Alt: "AVBH Status", Canyon: "AVBH"},
		},
	}
	st := store.NewStore(canyons)
	st.UpdateEvents("LCC", []store.Event{
		{
			ID:            "41244",
			RoadwayName:   "SR 210",
			Name:          "SR 210",
			EventCategory: "Road Restrictions",
			Description:   "Road Restrictions, Traction Devices Required [For All Vehicles] SR-210 MP 4 - 13.",
			LastUpdated:   1700000100,
		},
		{
			ID:            "dev-1",
			RoadwayName:   "SR-210",
			Name:          "Avalanche control",
			EventCategory: "Road Maintenance",
			Description:   "Intermittent delays near White Pine",
			LastUpdated:   1700000200,
		},
	})
	st.UpdateEvents("Provo", []store.Event{
		{
			ID:            "41411",
			RoadwayName:   "US 189",
			Name:          "US 189",
			EventCategory: "Crash",
			Severity:      "Major",
			Description:   "Crash, WB US-189 at MP 15. All Lanes Blocked.",
			LastUpdated:   1700000300,
		},
		{
			ID:            "37118",
			RoadwayName:   "US 189",
			Name:          "US 189",
			EventCategory: "Road Maintenance",
			Description:   "Lane and full closures for widening.",
			LastUpdated:   1700000250,
		},
	})
	st.UpdateEvents("AVBH", []store.Event{
		{
			ID:                "41261",
			RoadwayName:       "SR 143",
			DirectionOfTravel: "EB",
			Name:              "SR 143",
			EventCategory:     "Weather",
			IsFullClosure:     true,
			Severity:          "Major",
			Description:       "Weather, EB SR-143 at MP 17 (Brian Head). Closed.",
			LastUpdated:       1700000400,
		},
		{
			ID:                "41262",
			RoadwayName:       "SR 143",
			DirectionOfTravel: "WB",
			Name:              "SR 143",
			EventCategory:     "Weather",
			IsFullClosure:     true,
			Severity:          "Major",
			Description:       "Weather, WB SR-143 at MP 27 (Brian Head). Closed.",
			LastUpdated:       1700000450,
		},
		{
			ID:                "41311",
			RoadwayName:       "SR 143",
			DirectionOfTravel: "WB",
			Name:              "SR 143",
			EventCategory:     "Road Restrictions",
			Description:       "Road Restrictions, Traction Devices Required [For Semis] Both Directions SR-143.",
			LastUpdated:       1700000350,
		},
	})

	app, err := Start(ServerConfig{
		Store:      st,
		StaticFS:   fstest.MapFS{"test.css": &fstest.MapFile{Data: []byte("body{}")}},
		TemplateFS: os.DirFS("../templates"),
	})
	require.NoError(t, err)

	// LCC: bare "SR 210" becomes "Traction law", explicit "Avalanche control" stays intact,
	// and tooltip uses the full Description.
	lccRec := httptest.NewRecorder()
	app.ServeHTTP(lccRec, httptest.NewRequest(http.MethodGet, "/", nil))
	require.Equal(t, http.StatusOK, lccRec.Code)
	lccBody := lccRec.Body.String()
	assert.Contains(t, lccBody, "Traction law")
	assert.Contains(t, lccBody, "Avalanche control")
	assert.Contains(t, lccBody, `title="Road Restrictions, Traction Devices Required [For All Vehicles] SR-210 MP 4 - 13."`)

	// Provo: shows "Crash" and "Road Maintenance", not two bare "US 189" chips.
	provoRec := httptest.NewRecorder()
	app.ServeHTTP(provoRec, httptest.NewRequest(http.MethodGet, "/provo", nil))
	require.Equal(t, http.StatusOK, provoRec.Code)
	provoBody := provoRec.Body.String()
	assert.Contains(t, provoBody, "Crash")
	assert.Contains(t, provoBody, "Road Maintenance")
	assert.Contains(t, provoBody, `title="Crash, WB US-189 at MP 15. All Lanes Blocked."`)

	// AVBH: EB/WB mirrored closures collapse into one "Closed: Weather" chip, plus "Traction law (semis)".
	avbhRec := httptest.NewRecorder()
	app.ServeHTTP(avbhRec, httptest.NewRequest(http.MethodGet, "/av-bh", nil))
	require.Equal(t, http.StatusOK, avbhRec.Code)
	avbhBody := avbhRec.Body.String()
	assert.Equal(t, 2, strings.Count(avbhBody, `class="status-chip event-chip`))
	assert.Contains(t, avbhBody, "Closed: Weather")
	assert.Contains(t, avbhBody, "Traction law (semis)")

	// API matches SSR deduplication (2 events, not 3).
	apiRec := httptest.NewRecorder()
	app.ServeHTTP(apiRec, httptest.NewRequest(http.MethodGet, "/api/canyon/AVBH/udot", nil))
	require.Equal(t, http.StatusOK, apiRec.Code)
	var payload UDOTData
	require.NoError(t, json.Unmarshal(apiRec.Body.Bytes(), &payload))
	require.Len(t, payload.Events, 2)
}

func TestUDOTRoute_OmitsNullWeatherAndEmptyEventFields(t *testing.T) {
	wsID := 1650225
	canyons := &store.Canyons{
		LCC: store.Canyon{
			Name:   "LCC",
			ETag:   "\"omit-lcc-etag\"",
			Status: store.Camera{Kind: "img", Src: "http://127.0.0.1:1/status.jpg", Alt: "LCC Status", Canyon: "LCC"},
			Cameras: []store.Camera{
				{ID: "cam1", Kind: "img", Src: "http://127.0.0.1:1/c1.jpg", Alt: "Cam 1", Canyon: "LCC", WeatherStationId: &wsID},
			},
		},
	}
	st := store.NewStore(canyons)
	st.StoreWeatherStationsById([]store.WeatherStation{
		{Id: wsID, StationName: "Powerhouse", AirTemperature: strPtr("20.0"), LastUpdated: 1700000100},
	})
	st.UpdateEvents("LCC", []store.Event{
		{ID: "1", RoadwayName: "SR 210", Name: "SR 210", EventCategory: "Crash", Description: "Crash", LastUpdated: 1700000100},
	})

	app, err := Start(ServerConfig{
		Store:      st,
		StaticFS:   fstest.MapFS{"test.css": &fstest.MapFile{Data: []byte("body{}")}},
		TemplateFS: os.DirFS("../templates"),
	})
	require.NoError(t, err)

	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/canyon/LCC/udot", nil))
	require.Equal(t, http.StatusOK, rec.Code)

	body := rec.Body.String()
	assert.NotContains(t, body, `"CameraSource":null`)
	assert.NotContains(t, body, `"SubSurfaceTemp":null`)
	assert.NotContains(t, body, `"DewpointTemp":null`)
	assert.NotContains(t, body, `"MPStart":""`)
	assert.NotContains(t, body, `"DetourInstructions":""`)
}
