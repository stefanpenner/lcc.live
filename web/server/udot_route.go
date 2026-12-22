package server

import (
	"net/http"

	"github.com/labstack/echo/v4"
	"github.com/stefanpenner/lcc-live/web/store"
)

type UDOTData struct {
	RoadConditions  []store.RoadCondition            `json:"roadConditions"`
	WeatherStations map[string]*store.WeatherStation `json:"weatherStations,omitempty"`
	Events          []store.Event                    `json:"events"`
	AvalancheDanger *store.AvalancheDanger           `json:"avalancheDanger,omitempty"`
	AltaStatus      *store.AltaStatus                `json:"altaStatus,omitempty"`
	LastUpdated     int64                            `json:"lastUpdated"`
}

func UDOTRoute(s *store.Store) func(c echo.Context) error {
	return func(c echo.Context) error {
		canyonID := c.Param("canyon")
		if _, ok := canyonLink(canyonID); !ok {
			return c.String(http.StatusBadRequest, "Invalid canyon")
		}

		data := loadUDOT(s, canyonID)

		notModified, err := cacheUDOT(c, data)
		if err != nil {
			return err
		}
		if notModified {
			return c.NoContent(http.StatusNotModified)
		}

		c.Response().Header().Set("X-Content-Type-Options", "nosniff")
		return c.JSON(http.StatusOK, data)
	}
}

func loadUDOT(s *store.Store, canyonID string) UDOTData {
	roads := SortRoadConditions(FilterRoadConditions(s.GetRoadConditions(canyonID)))
	events := SortEvents(FilterEvents(s.GetEvents(canyonID)))
	canyon, ok := s.Canyon(canyonID)
	if !ok {
		return UDOTData{}
	}
	stations := s.GetWeatherStationsForCanyon(canyon)
	avalanche := s.GetAvalancheDanger()
	var alta *store.AltaStatus
	if canyonID == "LCC" {
		alta = s.GetAltaStatus()
	}
	return UDOTData{
		RoadConditions:  roads,
		WeatherStations: stations,
		Events:          events,
		AvalancheDanger: avalanche,
		AltaStatus:      alta,
		LastUpdated:     latestUDOT(roads, stations, events, avalanche, alta),
	}
}

func latestUDOT(roads []store.RoadCondition, stations map[string]*store.WeatherStation, events []store.Event, avalanche *store.AvalancheDanger, alta *store.AltaStatus) int64 {
	var latest int64
	for _, cond := range roads {
		if cond.LastUpdated > latest {
			latest = cond.LastUpdated
		}
	}
	for _, ws := range stations {
		if ws != nil && ws.LastUpdated > latest {
			latest = ws.LastUpdated
		}
	}
	for _, ev := range events {
		if ev.LastUpdated > latest {
			latest = ev.LastUpdated
		}
	}
	if avalanche != nil && avalanche.Updated > latest {
		latest = avalanche.Updated
	}
	if alta != nil && alta.Updated > latest {
		latest = alta.Updated
	}
	return latest
}

func cacheUDOT(c echo.Context, data UDOTData) (bool, error) {
	c.Response().Header().Set("Content-Type", "application/json; charset=UTF-8")
	_, notModified, err := SetCacheHeaders(c, CacheConfig{
		Hash:    []any{data},
		DevMode: c.Get("_dev_mode") != nil,
	})
	return notModified, err
}
