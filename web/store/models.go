// Package store provides data storage and camera management for canyon webcams
package store

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"strconv"

	"github.com/mitchellh/hashstructure"
)

// Image represents a cached camera image with metadata
type Image struct {
	Src   string
	ETag  string
	Bytes []byte
}

// HTTPHeaders contains HTTP response metadata for cached images
type HTTPHeaders struct {
	ContentType   string
	ETag          string
	ContentLength int64
	Status        int
}

// Camera represents a webcam with its configuration
type Camera struct {
	ID               string  `json:"id"`
	Kind             string  `json:"kind"`
	Src              string  `json:"src"`
	Alt              string  `json:"alt"`
	Canyon           string  `json:"canyon"`
	WeatherStationId *int    `json:"weatherStationId,omitempty"` // UDOT RWIS numeric id
	SynopticStid     *string `json:"synopticStid,omitempty"`     // MesoWest/Synoptic/NWS station id (e.g. CLN)
}

// RoadCondition represents road condition data from UDOT API
type RoadCondition struct {
	Id               int    `json:"Id"`
	SourceId         string `json:"SourceId"`
	RoadCondition    string `json:"RoadCondition"`
	WeatherCondition string `json:"WeatherCondition"`
	Restriction      string `json:"Restriction"`
	RoadwayName      string `json:"RoadwayName"`
	LastUpdated      int64  `json:"LastUpdated"`
}

// WeatherStation represents weather station data from UDOT API
type WeatherStation struct {
	Id               int      `json:"Id"`
	Latitude         *float64 `json:"Latitude,omitempty"`
	Longitude        *float64 `json:"Longitude,omitempty"`
	StationName      string   `json:"StationName"`
	CameraSource     *string  `json:"CameraSource,omitempty"`
	CameraSourceId   *string  `json:"CameraSourceId,omitempty"`
	AirTemperature   *string  `json:"AirTemperature,omitempty"`
	SurfaceTemp      *string  `json:"SurfaceTemp,omitempty"`
	SubSurfaceTemp   *string  `json:"SubSurfaceTemp,omitempty"`
	SurfaceStatus    *string  `json:"SurfaceStatus,omitempty"`
	RelativeHumidity *string  `json:"RelativeHumidity,omitempty"`
	DewpointTemp     *string  `json:"DewpointTemp,omitempty"`
	Precipitation    *string  `json:"Precipitation,omitempty"`
	WindSpeedAvg     *string  `json:"WindSpeedAvg,omitempty"`
	WindSpeedGust    *string  `json:"WindSpeedGust,omitempty"`
	WindDirection    *string  `json:"WindDirection,omitempty"`
	Source           string   `json:"Source,omitempty"`
	LastUpdated      int64    `json:"LastUpdated"`
}

// Event represents traffic event data from UDOT API
type Event struct {
	ID                  string   `json:"ID"`
	SourceId            string   `json:"SourceId,omitempty"`
	Organization        string   `json:"Organization,omitempty"`
	RoadwayName         string   `json:"RoadwayName"`
	DirectionOfTravel   string   `json:"DirectionOfTravel,omitempty"`
	Description         string   `json:"Description"`
	Reported            int64    `json:"Reported,omitempty"`
	LastUpdated         int64    `json:"LastUpdated"`
	StartDate           int64    `json:"StartDate,omitempty"`
	PlannedEndDate      int64    `json:"PlannedEndDate,omitempty"`
	LanesAffected       string   `json:"LanesAffected,omitempty"`
	Latitude            float64  `json:"Latitude,omitempty"`
	Longitude           float64  `json:"Longitude,omitempty"`
	LatitudeSecondary   float64  `json:"LatitudeSecondary,omitempty"`
	LongitudeSecondary  float64  `json:"LongitudeSecondary,omitempty"`
	EventType           string   `json:"EventType,omitempty"`
	EventSubType        string   `json:"EventSubType,omitempty"`
	IsFullClosure       bool     `json:"IsFullClosure"`
	Severity            string   `json:"Severity,omitempty"`
	Comment             string   `json:"Comment,omitempty"`
	Restrictions        []string `json:"Restrictions,omitempty"`
	DetourInstructions  string   `json:"DetourInstructions,omitempty"`
	Recurrence          string   `json:"Recurrence,omitempty"`
	RecurrenceSchedules string   `json:"RecurrenceSchedules,omitempty"`
	Name                string   `json:"Name"`
	EventCategory       string   `json:"EventCategory,omitempty"`
	Location            string   `json:"Location,omitempty"`
	County              string   `json:"County,omitempty"`
	MPStart             string   `json:"MPStart,omitempty"`
	MPEnd               string   `json:"MPEnd,omitempty"`
}

// UnmarshalJSON implements custom JSON unmarshaling for Event to handle ID as either string or number
// and Restrictions as either array of strings or object/null
func (e *Event) UnmarshalJSON(data []byte) error {
	// Define an alias type to avoid infinite recursion
	type Alias Event

	// Create a temporary struct that uses json.RawMessage for ID and Restrictions
	aux := &struct {
		ID           json.RawMessage `json:"ID"`
		Restrictions json.RawMessage `json:"Restrictions"`
		*Alias
	}{
		Alias: (*Alias)(e),
	}

	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}

	// Handle ID field - can be string or number
	if len(aux.ID) > 0 {
		// Try to unmarshal as string first
		var idStr string
		if err := json.Unmarshal(aux.ID, &idStr); err == nil {
			e.ID = idStr
		} else {
			// If not a string, try as number
			var idNum float64
			if err := json.Unmarshal(aux.ID, &idNum); err == nil {
				e.ID = strconv.FormatFloat(idNum, 'f', -1, 64)
			} else {
				return fmt.Errorf("cannot unmarshal ID field: %v", err)
			}
		}
	}

	// Handle Restrictions field - can be array of strings, object, null, or missing
	if len(aux.Restrictions) > 0 {
		// Try to unmarshal as array of strings first
		var restrictions []string
		if err := json.Unmarshal(aux.Restrictions, &restrictions); err == nil {
			e.Restrictions = restrictions
		} else {
			// If not an array, check if it's null
			var nullValue *string
			if err := json.Unmarshal(aux.Restrictions, &nullValue); err == nil {
				// It's null, set to empty array
				e.Restrictions = []string{}
			} else {
				// It's an object or other type, set to empty array
				e.Restrictions = []string{}
			}
		}
	} else {
		// Missing field, set to empty array
		e.Restrictions = []string{}
	}

	return nil
}

// AvalancheDanger is UAC Salt Lake forecast danger (global, not per-canyon).
type AvalancheDanger struct {
	Danger       string `json:"danger"`
	DangerLevel  int    `json:"dangerLevel"`
	Link         string `json:"link"`
	TravelAdvice string `json:"travelAdvice,omitempty"`
	Updated      int64  `json:"updated"`
}

// AltaStatus is Alta parking / road status from alta.com/weather (LCC sticky).
type AltaStatus struct {
	ParkingStatus  string `json:"parkingStatus"`
	ParkingMessage string `json:"parkingMessage,omitempty"`
	RoadStatus     string `json:"roadStatus,omitempty"`
	RoadMessage    string `json:"roadMessage,omitempty"`
	Updated        int64  `json:"updated"`
}

// Canyon represents a canyon with its cameras and status
type Canyon struct {
	Name    string   `json:"name"`
	ETag    string   `json:"etag"`
	Status  Camera   `json:"status"`
	Cameras []Camera `json:"cameras"`
}

// GetETag returns the canyon's ETag for cache validation
func (c *Canyon) GetETag() string {
	return c.ETag
}

// Canyons is every canyon the site serves. IDs are the API and route names.
type Canyons struct {
	LCC     Canyon `json:"lcc"`
	BCC     Canyon `json:"bcc"`
	Parleys Canyon `json:"parleys"`
	AFC     Canyon `json:"afc"`
	Provo   Canyon `json:"provo"`
	AVBH    Canyon `json:"avbh"`
}

// IDs is the canyon order used by routes, metrics, and UDOT fan-out.
func (c *Canyons) IDs() []string {
	return []string{"LCC", "BCC", "Parleys", "AFC", "Provo", "AVBH"}
}

// Get returns the canyon for id.
func (c *Canyons) Get(id string) (*Canyon, bool) {
	switch id {
	case "LCC":
		return &c.LCC, true
	case "BCC":
		return &c.BCC, true
	case "Provo":
		return &c.Provo, true
	case "AFC":
		return &c.AFC, true
	case "Parleys":
		return &c.Parleys, true
	case "AVBH":
		return &c.AVBH, true
	default:
		return nil, false
	}
}

// Load loads canyon data from a JSON file
func (c *Canyons) Load(f fs.FS, filepath string) error {
	data, err := f.(fs.ReadFileFS).ReadFile(filepath)
	if err != nil {
		return fmt.Errorf("failed to read %s: %w", filepath, err)
	}

	if len(data) == 0 {
		return fmt.Errorf("file %s is empty", filepath)
	}

	// Try to validate JSON structure before unmarshaling
	if !json.Valid(data) {
		return fmt.Errorf("invalid JSON in file %s", filepath)
	}

	if err := json.Unmarshal(data, c); err != nil {
		return fmt.Errorf("failed to parse JSON from %s: %w", filepath, err)
	}

	for _, id := range c.IDs() {
		canyon, _ := c.Get(id)
		if err := c.setETag(canyon); err != nil {
			return fmt.Errorf("failed to compute %s ETag: %w", id, err)
		}
	}

	return nil
}

func (c *Canyons) setETag(canyon *Canyon) error {
	hash, err := hashstructure.Hash(canyon, nil)
	if err != nil {
		return err
	}
	canyon.ETag = "\"" + strconv.FormatUint(hash, 10) + "\""
	return nil
}

func (c *Canyons) String() string {
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err.Error()
	}
	return string(data)
}
