package store

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stefanpenner/lcc-live/web/logger"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestStore_FetchImages_PanicInCameraGoroutineDoesNotCrash proves the fetch
// fan-out survives one camera panicking. Without the recover, an unrecovered
// panic in any of the 96 goroutines takes the whole process down, and no
// amount of readiness work helps a dead process.
func TestStore_FetchImages_PanicInCameraGoroutineDoesNotCrash(t *testing.T) {
	s := coldStore(t, deadEnd)

	original := fetchOne
	t.Cleanup(func() { fetchOne = original })
	fetchOne = func(_ *Store, _ context.Context, _ *Entry, _ fetchLabels, _ *fetchCounters) {
		panic("camera exploded")
	}

	require.NotPanics(t, func() { s.FetchImages(context.Background()) })

	// The cycle still completed, so the gate opened on the real path.
	assert.True(t, s.IsReady(), "a recovered panic still completes the cycle")
	assert.True(t, s.gateOpen())

	live, total := s.LiveImageCount()
	assert.Equal(t, 0, live)
	assert.Greater(t, total, 0)
}

// TestWeatherStationWriteDoesNotBlockReaders proves a stalled log sink cannot
// freeze canyon pages.
//
// The failure it guards: both weather-station writers used to call
// logger.Muted while holding weatherStationsMu for writing. Go's RWMutex
// queues new readers behind a waiting writer, so one poller parked in the log
// sink froze every canyon page in GetWeatherStationsForCanyon.
func TestWeatherStationWriteDoesNotBlockReaders(t *testing.T) {
	for _, tc := range []struct {
		name  string
		write func(s *Store, stations []WeatherStation)
	}{
		{"ById", (*Store).StoreWeatherStationsById},
		{"ByStid", (*Store).StoreWeatherStationsByStid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := coldStore(t, deadEnd)
			canyon := s.MustCanyon("LCC")

			// Park the log sink. logger.Log is the dev-mode hook that reaches
			// bubbletea's unbuffered channel in production dev builds.
			parked := make(chan struct{})
			release := make(chan struct{})
			logger.SetUIMode(true)
			logger.Log = func(string) {
				select {
				case parked <- struct{}{}:
				default:
				}
				<-release
			}
			t.Cleanup(func() {
				close(release)
				logger.Log = nil
				logger.SetUIMode(false)
			})

			stid := "TEST1"
			go tc.write(s, []WeatherStation{{Id: 7, CameraSourceId: &stid}})

			select {
			case <-parked:
			case <-time.After(2 * time.Second):
				t.Fatal("writer never reached the log sink")
			}

			done := make(chan struct{})
			go func() {
				s.GetWeatherStationsForCanyon(canyon)
				_ = s.GetWeatherStation(canyon.Cameras[0].ID)
				close(done)
			}()

			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Fatal("reader queued behind a writer parked in the log sink")
			}
		})
	}
}

// TestStore_UnchangedETagAdvancesLastSuccess pins the freshness signal.
//
// FetchedAt deliberately only moves when the image bytes change, so a camera
// with a stable ETag kept reporting its first-ever fetch time forever. That
// made both lcc_camera_last_success_timestamp_seconds and /_/ready claim a
// healthy camera was stale.
func TestStore_UnchangedETagAdvancesLastSuccess(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		w.Header().Set("ETag", `"stable"`)
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte("image bytes"))
		}
	}))
	t.Cleanup(srv.Close)

	s := coldStore(t, srv.URL+"/cam.jpg")
	id := s.MustCanyon("LCC").Cameras[0].ID

	s.FetchImages(context.Background())
	first, ok := s.Get(id)
	require.True(t, ok)
	require.False(t, first.LastSuccessAt.IsZero())

	time.Sleep(10 * time.Millisecond)

	// Second cycle: the HEAD ETag matches, so no GET happens.
	s.FetchImages(context.Background())
	second, ok := s.Get(id)
	require.True(t, ok)

	assert.True(t, second.LastSuccessAt.After(first.LastSuccessAt),
		"a 304-equivalent cycle must still count as hearing from upstream")
	assert.Equal(t, first.FetchedAt, second.FetchedAt,
		"unchanged bytes must not move FetchedAt")

	age, ok := s.NewestSuccessAge()
	require.True(t, ok)
	assert.Less(t, age, 5*time.Second)
}
