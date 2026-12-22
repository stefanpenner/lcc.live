package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stefanpenner/lcc-live/web/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFilterRoadConditions_DeduplicatesMatchingDirections(t *testing.T) {
	input := []store.RoadCondition{
		{
			Id:               609,
			SourceId:         "120686",
			RoadwayName:      "SR-190 (SR-210 Mouth of Big Cottonwood to Cardiff Fork) (EB)",
			RoadCondition:    "Snow Covered",
			WeatherCondition: "Snow",
			Restriction:      "Traction devices required for vehicles",
			LastUpdated:      1797951900,
		},
		{
			Id:               604,
			SourceId:         "120687",
			RoadwayName:      "SR-190 (SR-210 Mouth of Big Cottonwood to Cardiff Fork) (WB)",
			RoadCondition:    "Snow Covered",
			WeatherCondition: "Snow",
			Restriction:      "Traction devices required for vehicles",
			LastUpdated:      1797951950,
		},
		{
			Id:               673,
			SourceId:         "120191",
			RoadwayName:      "SR-190/SR-210 (I-215 to SR-209 Mouth of Little Cottonwood) (SB)",
			RoadCondition:    "Patchy Snow",
			WeatherCondition: "Snow",
			Restriction:      "None",
			LastUpdated:      1797955397,
		},
		{
			Id:               668,
			SourceId:         "120192",
			RoadwayName:      "SR-190/SR-210 (I-215 to SR-209 Mouth of Little Cottonwood) (NB)",
			RoadCondition:    "Patchy Snow",
			WeatherCondition: "Snow",
			Restriction:      "",
			LastUpdated:      1797955300,
		},
	}

	got := SortRoadConditions(FilterRoadConditions(input))
	require.Len(t, got, 2)

	assert.Equal(t, 604, got[0].Id)
	assert.Equal(t, "SR-190 (SR-210 Mouth of Big Cottonwood to Cardiff Fork)", got[0].RoadwayName)
	assert.Equal(t, int64(1797951950), got[0].LastUpdated)

	assert.Equal(t, 668, got[1].Id)
	assert.Equal(t, "SR-190/SR-210 (I-215 to SR-209 Mouth of Little Cottonwood)", got[1].RoadwayName)
	assert.Equal(t, int64(1797955397), got[1].LastUpdated)

	// Reversed input order must produce the exact same result.
	reversed := []store.RoadCondition{input[3], input[2], input[1], input[0]}
	assert.Equal(t, got, SortRoadConditions(FilterRoadConditions(reversed)))
}

func TestFilterRoadConditions_KeepsDistinctDirections(t *testing.T) {
	input := []store.RoadCondition{
		{
			Id:               657,
			RoadwayName:      "SR-210 (White Pine to Alta) (WB)",
			RoadCondition:    "Patchy Snow",
			WeatherCondition: "Snow",
			Restriction:      "None",
			LastUpdated:      100,
		},
		{
			Id:               670,
			RoadwayName:      "SR-210 (White Pine to Alta) (EB)",
			RoadCondition:    "Snow Covered",
			WeatherCondition: "Snow",
			Restriction:      "Traction devices required for vehicles",
			LastUpdated:      100,
		},
	}

	got := SortRoadConditions(FilterRoadConditions(input))
	require.Len(t, got, 2)
	assert.Equal(t, "SR-210 (White Pine to Alta) (WB)", got[0].RoadwayName)
	assert.Equal(t, "SR-210 (White Pine to Alta) (EB)", got[1].RoadwayName)
}

func TestFilterRoadConditions_KeepsSingleDirectionTag(t *testing.T) {
	input := []store.RoadCondition{
		{
			Id:               670,
			RoadwayName:      "SR-210 (White Pine to Alta) (EB)",
			RoadCondition:    "Snow Covered",
			WeatherCondition: "Snow",
			Restriction:      "Road closed due to weather",
			LastUpdated:      100,
		},
	}

	got := FilterRoadConditions(input)
	require.Len(t, got, 1)
	assert.Equal(t, "SR-210 (White Pine to Alta) (EB)", got[0].RoadwayName)
}

func TestFilterRoadConditions_FiltersUnwantedRoadway(t *testing.T) {
	input := []store.RoadCondition{
		{Id: 1, RoadwayName: "SR-210 Mouth of Little Cottonwood to SR-190"},
		{Id: 2, RoadwayName: "SR-210 Mouth of Little Cottonwood to SR-190 (EB)"},
		{Id: 3, RoadwayName: "SR-210 (White Pine to Alta)"},
	}

	got := FilterRoadConditions(input)
	require.Len(t, got, 1)
	assert.Equal(t, 3, got[0].Id)
}

func TestRoutes_DeduplicateRoadConditions(t *testing.T) {
	canyons := &store.Canyons{
		LCC: store.Canyon{
			Name:   "Little Cottonwood Canyon",
			ETag:   "\"dedupe-lcc-etag\"",
			Status: store.Camera{Kind: "img", Src: "http://127.0.0.1:1/status.jpg", Alt: "LCC Status", Canyon: "LCC"},
		},
		BCC: store.Canyon{
			Name:   "Big Cottonwood Canyon",
			ETag:   "\"dedupe-bcc-etag\"",
			Status: store.Camera{Kind: "img", Src: "http://127.0.0.1:1/status.jpg", Alt: "BCC Status", Canyon: "BCC"},
		},
	}
	st := store.NewStore(canyons)
	st.UpdateRoadConditions("LCC", []store.RoadCondition{
		{
			Id:               542,
			RoadwayName:      "SR-210 (SR-209 Mouth of Little Cottonwood to White Pine) (EB)",
			RoadCondition:    "Patchy Snow",
			WeatherCondition: "Snow",
			Restriction:      "Traction devices required for vehicles",
			LastUpdated:      1797954358,
		},
		{
			Id:               453,
			RoadwayName:      "SR-210 (SR-209 Mouth of Little Cottonwood to White Pine) (WB)",
			RoadCondition:    "Patchy Snow",
			WeatherCondition: "Snow",
			Restriction:      "Traction devices required for vehicles",
			LastUpdated:      1797954358,
		},
		{
			Id:               670,
			RoadwayName:      "SR-210 (White Pine to Alta) (EB)",
			RoadCondition:    "Snow Covered",
			WeatherCondition: "Snow",
			Restriction:      "Traction devices required for vehicles",
			LastUpdated:      1797951864,
		},
		{
			Id:               657,
			RoadwayName:      "SR-210 (White Pine to Alta) (WB)",
			RoadCondition:    "Snow Covered",
			WeatherCondition: "Snow",
			Restriction:      "Traction devices required for vehicles",
			LastUpdated:      1797951864,
		},
	})

	app, err := Start(ServerConfig{
		Store:      st,
		StaticFS:   fstest.MapFS{"test.css": &fstest.MapFile{Data: []byte("body{}")}},
		TemplateFS: os.DirFS("../templates"),
	})
	require.NoError(t, err)

	// SSR HTML should render one card per deduplicated segment without (EB)/(WB).
	htmlRec := httptest.NewRecorder()
	app.ServeHTTP(htmlRec, httptest.NewRequest(http.MethodGet, "/", nil))
	require.Equal(t, http.StatusOK, htmlRec.Code)
	body := htmlRec.Body.String()
	assert.Equal(t, 2, strings.Count(body, `class="road-conditions-card"`))
	assert.Contains(t, body, `data-condition-id="453"`)
	assert.Contains(t, body, `data-condition-id="657"`)
	assert.Contains(t, body, "SR-210 (SR-209 Mouth of Little Cottonwood to White Pine)")
	assert.Contains(t, body, "SR-210 (White Pine to Alta)")
	assert.NotContains(t, body, "(EB)")
	assert.NotContains(t, body, "(WB)")

	// JSON API should return the exact same deduplicated segments and IDs.
	apiRec := httptest.NewRecorder()
	app.ServeHTTP(apiRec, httptest.NewRequest(http.MethodGet, "/api/canyon/LCC/udot", nil))
	require.Equal(t, http.StatusOK, apiRec.Code)
	var payload UDOTData
	require.NoError(t, json.Unmarshal(apiRec.Body.Bytes(), &payload))
	require.Len(t, payload.RoadConditions, 2)
	assert.Equal(t, 453, payload.RoadConditions[0].Id)
	assert.Equal(t, "SR-210 (SR-209 Mouth of Little Cottonwood to White Pine)", payload.RoadConditions[0].RoadwayName)
	assert.Equal(t, 657, payload.RoadConditions[1].Id)
	assert.Equal(t, "SR-210 (White Pine to Alta)", payload.RoadConditions[1].RoadwayName)
}

func TestUDOTRoute_StableLastUpdatedWeakETagAndNoPolylines(t *testing.T) {
	wsID := 1650225
	canyons := &store.Canyons{
		LCC: store.Canyon{
			Name:   "Little Cottonwood Canyon",
			ETag:   "\"udot-lcc-etag\"",
			Status: store.Camera{Kind: "img", Src: "http://127.0.0.1:1/status.jpg", Alt: "LCC Status", Canyon: "LCC"},
			Cameras: []store.Camera{
				{ID: "cam1", Kind: "img", Src: "http://127.0.0.1:1/c1.jpg", Alt: "Cam 1", Canyon: "LCC", WeatherStationId: &wsID},
			},
		},
		BCC: store.Canyon{
			Name:   "Big Cottonwood Canyon",
			ETag:   "\"udot-bcc-etag\"",
			Status: store.Camera{Kind: "img", Src: "http://127.0.0.1:1/status.jpg", Alt: "BCC Status", Canyon: "BCC"},
		},
	}
	st := store.NewStore(canyons)
	st.UpdateRoadConditions("LCC", []store.RoadCondition{
		{
			Id:               453,
			RoadwayName:      "SR-210 (White Pine to Alta)",
			RoadCondition:    "Dry",
			WeatherCondition: "Fair",
			Restriction:      "None",
			LastUpdated:      1700000100,
		},
	})
	st.StoreWeatherStationsById([]store.WeatherStation{
		{Id: wsID, StationName: "Powerhouse", LastUpdated: 1700000250},
	})
	st.UpdateEvents("LCC", []store.Event{
		{ID: "1", RoadwayName: "SR-210", Name: "Traction", LastUpdated: 1700000200},
	})

	app, err := Start(ServerConfig{
		Store:      st,
		StaticFS:   fstest.MapFS{"test.css": &fstest.MapFile{Data: []byte("body{}")}},
		TemplateFS: os.DirFS("../templates"),
	})
	require.NoError(t, err)

	rec1 := httptest.NewRecorder()
	app.ServeHTTP(rec1, httptest.NewRequest(http.MethodGet, "/api/canyon/LCC/udot", nil))
	require.Equal(t, http.StatusOK, rec1.Code)

	etag := rec1.Header().Get("ETag")
	assert.True(t, strings.HasSuffix(etag, `-json"`), "expected -json ETag suffix, got %q", etag)

	rawBody := rec1.Body.String()
	assert.NotContains(t, rawBody, "EncodedPolyline")
	assert.NotContains(t, rawBody, "DetourPolyline")

	var data UDOTData
	require.NoError(t, json.Unmarshal(rec1.Body.Bytes(), &data))
	// Must reflect the actual newest feed timestamp (weather station = 1700000250),
	// not time.Now().Unix(), so the ETag stays stable across seconds.
	assert.Equal(t, int64(1700000250), data.LastUpdated)

	// Revalidating with Cloudflare's weakened ETag must return 304.
	req2 := httptest.NewRequest(http.MethodGet, "/api/canyon/LCC/udot", nil)
	req2.Header.Set("If-None-Match", "W/"+etag)
	rec2 := httptest.NewRecorder()
	app.ServeHTTP(rec2, req2)
	assert.Equal(t, http.StatusNotModified, rec2.Code)
}
