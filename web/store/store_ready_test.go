package store

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// These tests pin the contract that the 2026-10-14 outage broke: a reader must
// never wait on the image fetch for data the image fetch does not produce, and
// no reader may wait without a bound. See web/tla/StoreGate.tla.

// withinDeadline runs fn and fails the test if it has not returned in limit.
// A plain call would hang the test binary instead of reporting, which is the
// exact failure mode under test, so the watchdog is the point.
func withinDeadline(t *testing.T, limit time.Duration, what string, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()
	select {
	case <-done:
	case <-time.After(limit):
		t.Fatalf("%s blocked for more than %s before the first fetch cycle", what, limit)
	}
}

// coldStore builds a store that has never completed a fetch cycle, with both
// cameras pointed at src. Pass a closed listener for "a fetch could only fail".
func coldStore(t *testing.T, src string) *Store {
	t.Helper()
	return NewStore(&Canyons{
		LCC: Canyon{
			Name: "LCC",
			Cameras: []Camera{
				{Src: src, Alt: "LCC One", Canyon: "LCC"},
			},
		},
		BCC: Canyon{
			Name: "BCC",
			Cameras: []Camera{
				{Src: src, Alt: "BCC One", Canyon: "BCC"},
			},
		},
	})
}

// deadEnd is a listener that is not there. A fetch against it fails fast.
const deadEnd = "http://127.0.0.1:1/never"

func TestStore_Get_DoesNotBlockBeforeFirstFetch(t *testing.T) {
	s := coldStore(t, deadEnd)
	cam := s.MustCanyon("LCC").Cameras[0]

	var found bool
	var snap EntrySnapshot
	withinDeadline(t, 2*time.Second, "Get", func() {
		snap, found = s.Get(cam.ID)
	})

	// The camera is known, so Get must say so. It has no bytes yet, and that is
	// the caller's decision to make, not a reason to park the caller.
	assert.True(t, found, "a known camera id must resolve before the first fetch")
	assert.Empty(t, snap.Image.Bytes, "a cold store holds no image bytes")
}

func TestStore_SynopticStids_DoesNotBlockBeforeFirstFetch(t *testing.T) {
	stid := "PC056"
	s := NewStore(&Canyons{
		LCC: Canyon{
			Name:    "LCC",
			Cameras: []Camera{{Src: "http://127.0.0.1:1/a", Alt: "A", SynopticStid: &stid}},
		},
	})

	// SynopticStids reads Camera.SynopticStid, which NewStore fixed and
	// FetchImages never touches. Waiting on the image gate here deadlocked the
	// synoptic poller against the fetch it could not influence.
	var stids []string
	withinDeadline(t, 2*time.Second, "SynopticStids", func() {
		stids = s.SynopticStids()
	})
	assert.Equal(t, []string{stid}, stids)
}

func TestStore_GetWeatherStationsForCanyon_DoesNotBlockBeforeFirstFetch(t *testing.T) {
	s := coldStore(t, deadEnd)
	canyon := s.MustCanyon("LCC")

	// The weather station maps are written by the UDOT and synoptic pollers,
	// never by FetchImages. This reader serves every canyon page, so gating it
	// on the image fetch is what blanked the site.
	withinDeadline(t, 2*time.Second, "GetWeatherStationsForCanyon", func() {
		s.GetWeatherStationsForCanyon(canyon)
	})
}

func TestStore_GetWeatherStation_DoesNotBlockBeforeFirstFetch(t *testing.T) {
	s := coldStore(t, deadEnd)
	cam := s.MustCanyon("LCC").Cameras[0]

	withinDeadline(t, 2*time.Second, "GetWeatherStation", func() {
		s.GetWeatherStation(cam.ID)
	})
}

func TestStore_Ready_DeadlineOpensGate(t *testing.T) {
	s := NewStoreWithOptions(&Canyons{
		LCC: Canyon{Name: "LCC", Cameras: []Camera{{Src: "http://127.0.0.1:1/a", Alt: "A"}}},
	}, Options{ReadyTimeout: 80 * time.Millisecond})

	start := time.Now()
	ready := s.Ready(context.Background())
	elapsed := time.Since(start)

	// The gate opens so nobody waits forever. It does NOT claim readiness.
	// web/tla/StoreGate.tla pins this as DeadlineHonest.
	assert.False(t, ready, "the deadline must not report the store as ready")
	assert.False(t, s.IsReady(), "IsReady is true only after a real fetch cycle")
	assert.Less(t, elapsed, 2*time.Second, "Ready must honor the startup deadline")

	// The deadline is absolute from NewStore, so a later caller does not restart
	// it and answers at once.
	start = time.Now()
	assert.False(t, s.Ready(context.Background()))
	assert.Less(t, time.Since(start), 50*time.Millisecond,
		"once the gate is open, Ready must not wait again")
}

func TestStore_Ready_CtxCancelReturnsFast(t *testing.T) {
	s := NewStoreWithOptions(&Canyons{
		LCC: Canyon{Name: "LCC", Cameras: []Camera{{Src: "http://127.0.0.1:1/a", Alt: "A"}}},
	}, Options{ReadyTimeout: time.Hour})

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(20 * time.Millisecond)
		cancel()
	}()

	start := time.Now()
	var ready bool
	withinDeadline(t, 2*time.Second, "Ready after client disconnect", func() {
		ready = s.Ready(ctx)
	})
	assert.False(t, ready)
	assert.Less(t, time.Since(start), 2*time.Second,
		"a disconnected client must free its goroutine at once")

	// A cancelled reader must not open the gate for everyone else.
	assert.False(t, s.gateOpen(), "ctx cancellation is per-reader, not global")
}

func TestStore_Ready_GateOpensOnce(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		if r.Method == "GET" {
			_, _ = w.Write([]byte("img"))
		}
	}))
	defer server.Close()

	s := NewStoreWithOptions(&Canyons{
		LCC: Canyon{Name: "LCC", Cameras: []Camera{{Src: server.URL + "/a", Alt: "A"}}},
	}, Options{ReadyTimeout: 30 * time.Millisecond})

	// Overlapping cycles plus an elapsed deadline all race to open the gate.
	// close() of an already-closed channel panics, so sync.Once is what makes
	// GateOpensAtMostOnce structural rather than hoped for.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.FetchImages(context.Background())
		}()
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.Ready(context.Background())
		}()
	}
	wg.Wait()

	require.True(t, s.gateOpen())
	assert.True(t, s.IsReady(), "a completed cycle must set IsReady")
	assert.True(t, s.Ready(context.Background()))
}

func TestStore_LiveImageCount(t *testing.T) {
	var serveImage bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !serveImage {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "image/jpeg")
		if r.Method == "GET" {
			_, _ = w.Write([]byte("img"))
		}
	}))
	defer server.Close()

	s := NewStore(&Canyons{
		LCC: Canyon{Name: "LCC", Cameras: []Camera{
			{Src: server.URL + "/a", Alt: "A"},
			{Src: server.URL + "/b", Alt: "B"},
		}},
		BCC: Canyon{Name: "BCC", Cameras: []Camera{
			{Src: "http://127.0.0.1:1/c", Alt: "C"},
			{Src: "http://127.0.0.1:1/d", Alt: "D", Kind: "iframe"},
		}},
	})

	live, total := s.LiveImageCount()
	assert.Equal(t, 0, live, "a cold store has no live images")
	assert.Equal(t, 3, total, "an iframe camera has no image to count")

	serveImage = true
	s.FetchImages(context.Background())

	live, total = s.LiveImageCount()
	assert.Equal(t, 2, live, "only the reachable origins are live")
	assert.Equal(t, 3, total)
	assert.True(t, s.HasAnyLiveImage())
}
