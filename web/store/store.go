package store

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"regexp"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cespare/xxhash/v2"

	"github.com/stefanpenner/lcc-live/web/logger"
	"github.com/stefanpenner/lcc-live/web/metrics"
)

const (
	// HTTP client timeout for fetching images
	httpClientTimeout = 5 * time.Second
	// Timeout for HEAD requests to check image changes
	headRequestTimeout = 2 * time.Second
	// Timeout for GET requests to fetch images
	getRequestTimeout = 2 * time.Second
	// Maximum image size to prevent OOM from unexpectedly large responses
	maxImageSize = 10 * 1024 * 1024 // 10MB
	// User agent to mimic Chrome browser (helps with servers that block non-browser requests)
	userAgent = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36"
	// How long a reader may wait for the first fetch cycle before the store
	// gives up and answers "not ready". Absolute from NewStore, not per-request.
	defaultReadyTimeout = 10 * time.Second
)

// Options configures a Store. The zero value is the production default.
type Options struct {
	// ReadyTimeout bounds the wait for the first fetch cycle. Zero means
	// defaultReadyTimeout.
	ReadyTimeout time.Duration
}

// Store manages camera images and provides concurrent access.
//
// Concurrency model:
//   - Camera index maps are immutable after NewStore.
//   - Each Entry has its own RWMutex; values are replaced (pointer swap), not mutated in place.
//   - Readers use ShallowSnapshot / Get; treat snapshots as frozen.
//   - FetchImages is single-flight: overlapping calls skip.
//   - Ready gate: a channel closed once, via sync.Once. No accessor waits on it.
//     Only callers that need image bytes ask, by calling Ready(ctx).
//   - Dual ETag: HTTPHeaders.ETag = upstream HEAD validator (skip GET);
//     Image.ETag = content hash (served to clients).
//
// What the ready gate is NOT: it is not a precondition of any read. Every
// accessor below returns whatever it has, at once. Three of the four accessors
// used to wait on it, and two of those read maps the image fetch never writes,
// so one unreachable camera origin parked every page handler. See
// web/tla/StoreGate.tla, property NoPermanentPark.
type Store struct {
	client    *http.Client
	canyons   *Canyons
	index     map[string]*Entry // Maps camera ID -> Entry
	nameIndex map[string]*Entry // Maps camera slug -> Entry
	entries   []*Entry

	// Ready gate. close() of a closed channel panics, so readyOnce is what
	// makes "open at most once" structural rather than a correctly-written CAS.
	ready        chan struct{} // closed once: first cycle done OR readyBy elapsed
	readyOnce    sync.Once
	firstCycle   atomic.Bool // IsReady(): a real fetch cycle completed
	readyBy      time.Time   // absolute startup deadline, fixed in NewStore
	readyTimeout time.Duration

	fetchInFlight         atomic.Bool
	syncCallback          func(duration time.Duration, changed, unchanged, errors int)
	syncCallbackMu        sync.Mutex
	roadConditions        map[string][]RoadCondition // Maps canyon -> road conditions
	roadConditionsMu      sync.RWMutex
	weatherStationsById   map[int]*WeatherStation    // UDOT station Id -> weather station
	weatherStationsByStid map[string]*WeatherStation // MesoWest/Synoptic/NWS stid -> weather station
	weatherStationsMu     sync.RWMutex
	events                map[string][]Event // Maps canyon -> events
	eventsMu              sync.RWMutex
	avalancheDanger       *AvalancheDanger
	avalancheDangerMu     sync.RWMutex
	altaStatus            *AltaStatus
	altaStatusMu          sync.RWMutex
}

// Entry represents a single camera's cached data
type Entry struct {
	Camera      *Camera
	Image       *Image
	HTTPHeaders *HTTPHeaders
	FetchedAt   time.Time
	// LastSuccessAt is when upstream last answered for this camera, whether or
	// not the bytes changed. FetchedAt cannot serve this role: it only advances
	// when the image content changes, so a stable camera looks stale forever.
	LastSuccessAt time.Time
	ID            string
	mu            sync.RWMutex
}

// EntrySnapshot is an immutable snapshot of an Entry's state
type EntrySnapshot struct {
	Camera        *Camera
	Image         *Image
	HTTPHeaders   *HTTPHeaders
	FetchedAt     time.Time
	LastSuccessAt time.Time
	ID            string
	ETag          string
}

// ShallowSnapshot returns a shallow snapshot of the entry's current state
// Concurrency Model Overview:
//
// - The Store is immutable after initialization except for its entry values.
// - Locking is managed at the entry level using RWMutex.
//
// To enable concurrent access to Entry structs, we follow this pattern:
//  1. Each Entry struct is mutable and contains its own RWMutex, but remains internal to the Store.
//  2. Each Entry holds references only to immutable values. When a value changes,
//     the original remains unchanged. A new value is created and then assigned to the stable Entry.
//  3. External access to entries is provided via snapshots of the Entry object.
//  4. Consumers treat the provided EntrySnapshot (and its descendant structs) as "deep frozen",
//     following a handshake agreement.
//
// TODO: Consider making private members and public getters for EntrySnapshot and its descendant structs.
func (e *Entry) ShallowSnapshot() EntrySnapshot {
	e.mu.RLock()
	defer e.mu.RUnlock()

	// Snapshot the member pointers, and drop the mutex.
	// The members are immutable, so this works great:
	// * we don't expose any mutable state, which includes mutex's and all the locking complexity
	// * we don't need to copy the image bytes, as all consumers of the camera will share the same underlying image bytes.
	// * once the images changes, the entry's image pointer is updated, but all existing EntrySnpashots remain unchanged.
	return EntrySnapshot{
		Camera:        e.Camera,
		Image:         e.Image,
		HTTPHeaders:   e.HTTPHeaders,
		FetchedAt:     e.FetchedAt,
		LastSuccessAt: e.LastSuccessAt,
		ID:            e.ID,
	}
}

func (e *Entry) Read(fn func(*Entry)) {
	e.mu.RLock()
	defer e.mu.RUnlock()

	fn(e)
}

func (e *Entry) Write(fn func(*Entry)) {
	e.mu.Lock()
	defer e.mu.Unlock()

	fn(e)
}

// NewStoreFromFile creates a new store by loading canyon data from a file
func NewStoreFromFile(f fs.FS, filepath string) (*Store, error) {
	canyons := &Canyons{}
	err := canyons.Load(f, filepath)
	if err != nil {
		return nil, err
	}

	return NewStore(canyons), err
}

// NewStore creates a new store with the given canyons configuration
func NewStore(canyons *Canyons) *Store {
	return NewStoreWithOptions(canyons, Options{})
}

// NewStoreWithOptions creates a new store with explicit options.
func NewStoreWithOptions(canyons *Canyons, opts Options) *Store {
	// store initialization doesn't need to be threadsafe, as the store is only
	// accessed from a single thread during intializations.
	//
	// Only subsequent access must be
	//
	index := make(map[string]*Entry)
	nameIndex := make(map[string]*Entry)
	entries := []*Entry{}

	createEntry := func(camera *Camera) {
		camera.ID = base64.StdEncoding.EncodeToString([]byte(camera.Src))
		entry := &Entry{
			Camera:      camera,
			Image:       &Image{},
			HTTPHeaders: &HTTPHeaders{},
			ID:          camera.ID,
			mu:          sync.RWMutex{},
		}
		index[camera.ID] = entry

		// Also index by slug if camera has a name
		if camera.Alt != "" {
			slug := slugify(camera.Alt)
			if slug == "" {
				// Empty slug is invalid - camera name slugifies to nothing
				panic(fmt.Sprintf("camera '%s' (ID: %s) has name that produces empty slug", camera.Alt, camera.ID))
			}

			// Check for slug collisions
			if existingEntry, exists := nameIndex[slug]; exists {
				// Slug collision detected
				existingCamera := existingEntry.Camera
				panic(fmt.Sprintf("slug collision: cameras '%s' (ID: %s) and '%s' (ID: %s) both slugify to '%s'",
					existingCamera.Alt, existingCamera.ID, camera.Alt, camera.ID, slug))
			}

			// Check if slug collides with any other camera's ID
			if existingEntry, idCollision := index[slug]; idCollision && existingEntry != entry {
				existingCamera := existingEntry.Camera
				panic(fmt.Sprintf("slug collision: camera '%s' (ID: %s) has slug '%s' that matches another camera's ID (camera '%s', ID: %s)",
					camera.Alt, camera.ID, slug, existingCamera.Alt, existingCamera.ID))
			}

			nameIndex[slug] = entry
		}

		entries = append(entries, entry)
	}

	for _, id := range canyons.IDs() {
		canyon, _ := canyons.Get(id)
		if canyon.Status.Src != "" {
			canyon.Status.Canyon = id
			createEntry(&canyon.Status)
		}
		for i := range canyon.Cameras {
			canyon.Cameras[i].Canyon = id
			createEntry(&canyon.Cameras[i])
		}
	}

	// Create HTTP client with custom TLS config to handle camera servers
	// with self-signed or non-standard certificates
	transport := &http.Transport{
		TLSClientConfig: &tls.Config{
			InsecureSkipVerify: true, //nolint:gosec // G402: Required for external camera servers with self-signed certs
		},
	}

	readyTimeout := opts.ReadyTimeout
	if readyTimeout <= 0 {
		readyTimeout = defaultReadyTimeout
	}

	store := &Store{
		ready:                 make(chan struct{}),
		readyBy:               time.Now().Add(readyTimeout),
		readyTimeout:          readyTimeout,
		entries:               entries,
		index:                 index,
		nameIndex:             nameIndex,
		canyons:               canyons,
		roadConditions:        make(map[string][]RoadCondition),
		weatherStationsById:   make(map[int]*WeatherStation),
		weatherStationsByStid: make(map[string]*WeatherStation),
		events:                make(map[string][]Event),
		client: &http.Client{
			Timeout:   httpClientTimeout,
			Transport: transport,
		},
	}

	// Set metrics
	metrics.StoreEntriesTotal.Set(float64(len(entries)))
	for _, id := range canyons.IDs() {
		canyon, _ := canyons.Get(id)
		metrics.CamerasTotal.WithLabelValues(id).Set(float64(len(canyon.Cameras)))
	}
	metrics.ImagesReady.Set(0)

	return store
}

// CanyonIDs is the served canyon order.
func (s *Store) CanyonIDs() []string {
	return s.canyons.IDs()
}

// Canyon returns the canyon with the given id, and whether it exists.
// Handlers must use this form: the served canyon list in the server and the
// canyon list in the config are maintained independently, so an unknown id is
// a 404, never a panic in a request goroutine.
func (s *Store) Canyon(id string) (*Canyon, bool) {
	return s.canyons.Get(id)
}

// MustCanyon returns the canyon with the given id and panics if it is unknown.
// For boot and tests only, where the id comes from CanyonIDs() and a missing
// canyon is a programming error worth crashing on.
func (s *Store) MustCanyon(id string) *Canyon {
	canyon, ok := s.canyons.Get(id)
	if !ok {
		panic("invalid canyon: " + id)
	}
	return canyon
}

// gateOpen reports whether the ready gate has been opened. Non-blocking.
func (s *Store) gateOpen() bool {
	select {
	case <-s.ready:
		return true
	default:
		return false
	}
}

// openGate opens the ready gate for every waiter, exactly once.
//
// completedCycle distinguishes the two ways the gate opens, and they are not
// the same thing. A completed cycle means the store holds data. The deadline
// means only that nobody will wait any longer. IsReady() tracks the former, so
// a deadline open answers callers 503 "warming up" instead of parking them.
func (s *Store) openGate(completedCycle bool) {
	if completedCycle {
		s.firstCycle.Store(true)
		metrics.ImagesReady.Set(1)
	} else if !s.gateOpen() {
		metrics.StoreReadyDeadlineTotal.Inc()
	}
	s.readyOnce.Do(func() { close(s.ready) })
}

// Ready reports whether the store holds data from a completed fetch cycle.
//
// It waits at most until readyBy, which is absolute from NewStore, so a request
// arriving late does not restart the clock. A false return means "answer not
// ready now" and never "wait longer". Three outcomes, all bounded:
//   - the first cycle finished: true
//   - ctx was cancelled (the client went away): false, immediately
//   - readyBy elapsed: false, and the gate opens so no later caller waits
func (s *Store) Ready(ctx context.Context) bool {
	if s.gateOpen() {
		return s.firstCycle.Load()
	}

	start := time.Now()
	defer func() { metrics.StoreReadyWaitSeconds.Observe(time.Since(start).Seconds()) }()

	wait := time.Until(s.readyBy)
	if wait <= 0 {
		s.openGate(false)
		return s.firstCycle.Load()
	}

	timer := time.NewTimer(wait)
	defer timer.Stop()

	select {
	case <-s.ready:
		return s.firstCycle.Load()
	case <-ctx.Done():
		// Per-reader, not global: a client disconnect must not decide that the
		// store has given up on warming for everyone else.
		return false
	case <-timer.C:
		s.openGate(false)
		return s.firstCycle.Load()
	}
}

// FetchImages fetches images for all cameras concurrently.
// Single-flight: if a fetch is already running, this call returns immediately.
// TODO: this should return a more detailed summary of what changed, so that we can:
// 1. provide a /status endpoint
// 2. provide "camera down" or "camera live" UI
// 3. provide image updates via push of some sort
func (s *Store) FetchImages(ctx context.Context) {
	if !s.fetchInFlight.CompareAndSwap(false, true) {
		return
	}
	defer s.fetchInFlight.Store(false)

	// Start timing for metrics
	timer := metrics.ImageFetchDuration
	startTime := time.Now()

	var wg sync.WaitGroup
	counters := fetchCounters{}

	for i := range s.entries {
		entry := s.entries[i]

		if entry.Camera.Kind == "iframe" {
			continue
		}
		wg.Add(1)

		// Metric identity is read here, on the loop goroutine, so the recover
		// below can attribute a panic that happens before the fetch reads
		// anything. Camera is immutable after NewStore.
		labels := newFetchLabels(entry.Camera)

		go func(entry *Entry, labels fetchLabels) {
			defer wg.Done()
			defer s.recoverCameraFetch(labels, &counters)

			// Track concurrent fetches
			metrics.ConcurrentFetches.Inc()
			defer metrics.ConcurrentFetches.Dec()

			fetchOne(s, ctx, entry, labels, &counters)
		}(entry, labels)
	}
	wg.Wait()
	s.openGate(true)

	duration := time.Since(startTime)
	changedCount := atomic.LoadInt32(&counters.changed)
	unchangedCount := atomic.LoadInt32(&counters.unchanged)
	errorCount := atomic.LoadInt32(&counters.errors)

	// Record metrics
	timer.Observe(duration.Seconds())
	metrics.StoreFetchCyclesTotal.Inc()
	metrics.ImageFetchTotal.WithLabelValues("success").Add(float64(changedCount))
	metrics.ImageFetchTotal.WithLabelValues("unchanged").Add(float64(unchangedCount))
	metrics.ImageFetchTotal.WithLabelValues("error").Add(float64(errorCount))
	metrics.FetchCycleDurationSeconds.Set(duration.Seconds())

	// Update memory usage metrics
	metrics.RecordMemoryUsage()

	// Print summary
	summary := logger.FetchSummary{
		Duration:  duration,
		Changed:   int(changedCount),
		Unchanged: int(unchangedCount),
		Errors:    int(errorCount),
		Total:     int(changedCount + unchangedCount + errorCount),
	}
	summary.Print()

	// Call sync callback if set
	s.syncCallbackMu.Lock()
	if s.syncCallback != nil {
		s.syncCallback(duration, int(changedCount), int(unchangedCount), int(errorCount))
	}
	s.syncCallbackMu.Unlock()
}

// fetchCounters are one cycle's tallies. Written from every fetch goroutine.
type fetchCounters struct {
	changed   int32
	errors    int32
	unchanged int32
}

// fetchLabels is a camera's metric identity.
type fetchLabels struct {
	camera string
	canyon string
	origin string
}

func newFetchLabels(camera *Camera) fetchLabels {
	name := camera.Alt
	if name == "" {
		name = camera.ID
	}
	return fetchLabels{
		camera: name,
		canyon: camera.Canyon,
		origin: metrics.ExtractOrigin(camera.Src),
	}
}

// fetchOne is the seam tests use to inject a panicking fetch.
var fetchOne = (*Store).fetchEntry

// recoverCameraFetch keeps one camera's panic from killing the process.
//
// Be precise about what this buys. The deferred wg.Done() is registered first,
// so it already runs during unwinding and the ready gate was never at risk.
// This buys process survival and attribution. web/tla/StoreGate.tla checks the
// other half: with the deadline present, a panic that skips Done() still leaves
// every reader answerable (NoPermanentPark) and still leaves the store without
// data (EventuallyReady fails). Only the recover keeps the fetch loop alive.
func (s *Store) recoverCameraFetch(labels fetchLabels, counters *fetchCounters) {
	r := recover()
	if r == nil {
		return
	}
	atomic.AddInt32(&counters.errors, 1)
	metrics.CameraFetchPanicsTotal.WithLabelValues(labels.camera, labels.canyon).Inc()
	metrics.CameraAvailability.WithLabelValues(labels.camera, labels.canyon).Set(0)
	logger.Error(fmt.Sprintf("panic fetching camera %q (canyon %s): %v\n%s",
		labels.camera, labels.canyon, r, debug.Stack()))
}

// fetchEntry fetches one camera: HEAD to check the upstream ETag, then GET only
// when it changed.
func (s *Store) fetchEntry(ctx context.Context, entry *Entry, labels fetchLabels, counters *fetchCounters) {
	changedCount := &counters.changed
	errorCount := &counters.errors
	unchangedCount := &counters.unchanged
	cameraName := labels.camera
	canyon := labels.canyon
	origin := labels.origin

	// Check if context is already cancelled before starting work
	if ctx.Err() != nil {
		return
	}

	// lock while reading
	// let's simply copy the structs we need for the long-lived function,
	// then unlock immediately after copying when we update, we will relock
	var src string
	var headers HTTPHeaders

	entry.Read(func(entry *Entry) {
		src = entry.Camera.Src // Copy
		// TODO: explore option of an explicit copy via Copy() or Snapshot(), vs the current implicit approach
		headers = *entry.HTTPHeaders // Copy
	})

	// Start timing for per-camera metrics
	cameraStartTime := time.Now()

	headCtx, cancel := context.WithTimeout(ctx, headRequestTimeout)
	defer cancel()
	headReq, err := http.NewRequestWithContext(headCtx, "HEAD", src, nil)
	if err != nil {
		atomic.AddInt32(errorCount, 1)
		metrics.ImageFetchErrorsTotal.WithLabelValues("head_request").Inc()
		metrics.CameraFetchTotal.WithLabelValues(cameraName, canyon, "error").Inc()
		metrics.OriginFetchTotal.WithLabelValues(origin, "error").Inc()
		metrics.OriginErrorsByType.WithLabelValues(origin, "head_request").Inc()
		metrics.CameraAvailability.WithLabelValues(cameraName, canyon).Set(0)
		return
	}

	// Set User-Agent to mimic Chrome browser
	headReq.Header.Set("User-Agent", userAgent)

	headResp, err := s.client.Do(headReq)
	if err != nil {
		// Check if error is due to context cancellation
		if ctx.Err() != nil {
			return
		}
		atomic.AddInt32(errorCount, 1)
		metrics.CameraFetchTotal.WithLabelValues(cameraName, canyon, "error").Inc()
		metrics.OriginFetchTotal.WithLabelValues(origin, "error").Inc()
		metrics.OriginErrorsByType.WithLabelValues(origin, "connection").Inc()
		metrics.CameraAvailability.WithLabelValues(cameraName, canyon).Set(0)
		return
	}

	_ = headResp.Body.Close()

	newETag := headResp.Header.Get("ETag")

	if newETag != "" && newETag == headers.ETag {
		atomic.AddInt32(unchangedCount, 1)
		// Upstream answered. The bytes did not change, so FetchedAt must
		// not move, but "we heard from this camera" must. Without this,
		// every stable-ETag camera looks permanently stale to both the
		// freshness metric and /_/ready.
		entry.Write(func(entry *Entry) { entry.LastSuccessAt = time.Now() })
		metrics.CameraLastSuccessTimestamp.WithLabelValues(cameraName, canyon).SetToCurrentTime()
		// Record metrics for unchanged image
		cameraDuration := time.Since(cameraStartTime).Seconds()
		metrics.CameraFetchDuration.WithLabelValues(cameraName, canyon).Observe(cameraDuration)
		metrics.CameraFetchTotal.WithLabelValues(cameraName, canyon, "unchanged").Inc()
		metrics.OriginFetchTotal.WithLabelValues(origin, "success").Inc()
		metrics.OriginFetchDuration.WithLabelValues(origin).Observe(cameraDuration)
		metrics.CameraAvailability.WithLabelValues(cameraName, canyon).Set(1)
		return
	}

	getCtx, cancel := context.WithTimeout(ctx, getRequestTimeout)
	defer cancel()
	getReq, err := http.NewRequestWithContext(getCtx, "GET", src, nil)
	if err != nil {
		atomic.AddInt32(errorCount, 1)
		metrics.CameraFetchTotal.WithLabelValues(cameraName, canyon, "error").Inc()
		metrics.OriginFetchTotal.WithLabelValues(origin, "error").Inc()
		metrics.OriginErrorsByType.WithLabelValues(origin, "get_request").Inc()
		metrics.CameraAvailability.WithLabelValues(cameraName, canyon).Set(0)
		return
	}

	// Set User-Agent to mimic Chrome browser
	getReq.Header.Set("User-Agent", userAgent)

	resp, err := s.client.Do(getReq)
	if err != nil {
		// Check if error is due to context cancellation
		if ctx.Err() != nil {
			return
		}
		atomic.AddInt32(errorCount, 1)
		metrics.CameraFetchTotal.WithLabelValues(cameraName, canyon, "error").Inc()
		metrics.OriginFetchTotal.WithLabelValues(origin, "error").Inc()
		metrics.OriginErrorsByType.WithLabelValues(origin, "connection").Inc()
		metrics.CameraAvailability.WithLabelValues(cameraName, canyon).Set(0)
		return
	}
	defer func() {
		_ = resp.Body.Close()
	}()

	if resp.StatusCode != http.StatusOK {
		atomic.AddInt32(errorCount, 1)
		metrics.CameraFetchTotal.WithLabelValues(cameraName, canyon, "error").Inc()
		metrics.OriginFetchTotal.WithLabelValues(origin, "error").Inc()
		metrics.OriginErrorsByType.WithLabelValues(origin, "bad_status").Inc()
		metrics.CameraAvailability.WithLabelValues(cameraName, canyon).Set(0)
		return
	}

	contentType := resp.Header.Get("Content-Type")

	imageBytes, err := io.ReadAll(io.LimitReader(resp.Body, maxImageSize))
	if err != nil {
		atomic.AddInt32(errorCount, 1)
		metrics.CameraFetchTotal.WithLabelValues(cameraName, canyon, "error").Inc()
		metrics.OriginFetchTotal.WithLabelValues(origin, "error").Inc()
		metrics.OriginErrorsByType.WithLabelValues(origin, "read_body").Inc()
		metrics.CameraAvailability.WithLabelValues(cameraName, canyon).Set(0)
		return
	}
	// Always use actual body length — upstream Content-Length can be wrong or -1.
	contentLength := int64(len(imageBytes))
	// Image.ETag = content hash (clients / If-None-Match).
	// HTTPHeaders.ETag = upstream HEAD ETag (next-cycle skip).
	etag := "\"" + strconv.FormatUint(xxhash.Sum64(imageBytes), 10) + "\""
	entry.Write(func(entry *Entry) {
		entry.LastSuccessAt = time.Now()
		// Only update FetchedAt when image content actually changed
		if entry.Image.ETag != etag {
			entry.FetchedAt = time.Now()
		}
		// replace headers
		entry.HTTPHeaders = &HTTPHeaders{
			Status:        http.StatusOK,
			ContentType:   contentType,
			ContentLength: contentLength,
			ETag:          newETag,
		}
		// replace image
		entry.Image = &Image{
			Bytes: imageBytes,
			ETag:  etag,
			Src:   entry.Image.Src,
		}
	})
	atomic.AddInt32(changedCount, 1)

	// Record success metrics
	cameraDuration := time.Since(cameraStartTime).Seconds()
	imageSize := float64(len(imageBytes))

	metrics.CameraFetchDuration.WithLabelValues(cameraName, canyon).Observe(cameraDuration)
	metrics.CameraFetchTotal.WithLabelValues(cameraName, canyon, "success").Inc()
	metrics.CameraAvailability.WithLabelValues(cameraName, canyon).Set(1)
	metrics.CameraLastSuccessTimestamp.WithLabelValues(cameraName, canyon).SetToCurrentTime()
	metrics.CameraImageSizeBytes.WithLabelValues(cameraName, canyon).Set(imageSize)

	metrics.OriginFetchTotal.WithLabelValues(origin, "success").Inc()
	metrics.OriginFetchDuration.WithLabelValues(origin).Observe(cameraDuration)
	metrics.ImageFetchSizeBytes.Observe(imageSize)
}

// SetSyncCallback sets a callback to be called after each sync
func (s *Store) SetSyncCallback(cb func(duration time.Duration, changed, unchanged, errors int)) {
	s.syncCallbackMu.Lock()
	s.syncCallback = cb
	s.syncCallbackMu.Unlock()
}

// IsReady reports whether a real fetch cycle has completed. It is false when
// the ready gate opened on the startup deadline instead, which is the whole
// point of tracking it separately from the gate.
//
// No accessor blocks on this. /healthcheck does not consult it either: a cold
// process renders real pages, and depooling the only machine while it warms
// serves nobody. /_/ready is where this belongs.
func (s *Store) IsReady() bool {
	return s.firstCycle.Load()
}

// HasAnyLiveImage reports whether any non-iframe camera has a successful image.
func (s *Store) HasAnyLiveImage() bool {
	for _, entry := range s.entries {
		if entry.Camera != nil && entry.Camera.Kind == "iframe" {
			continue
		}
		live := false
		entry.Read(func(e *Entry) {
			live = e.HTTPHeaders != nil && e.HTTPHeaders.Status == http.StatusOK &&
				e.Image != nil && len(e.Image.Bytes) > 0
		})
		if live {
			return true
		}
	}
	return false
}

// LiveImageCount reports how many non-iframe cameras hold a successful image,
// and how many are expected. Per-entry locks only, no store-wide lock, so this
// is safe to call from a request while a fetch cycle writes.
func (s *Store) LiveImageCount() (live, total int) {
	for _, entry := range s.entries {
		if entry.Camera != nil && entry.Camera.Kind == "iframe" {
			continue
		}
		total++
		ok := false
		entry.Read(func(e *Entry) {
			ok = e.HTTPHeaders != nil && e.HTTPHeaders.Status == http.StatusOK &&
				e.Image != nil && len(e.Image.Bytes) > 0
		})
		if ok {
			live++
		}
	}
	return live, total
}

// NewestSuccessAge reports how long ago any camera last heard from upstream.
// It returns false when no camera has ever succeeded.
func (s *Store) NewestSuccessAge() (time.Duration, bool) {
	var newest time.Time
	for _, entry := range s.entries {
		if entry.Camera != nil && entry.Camera.Kind == "iframe" {
			continue
		}
		entry.Read(func(e *Entry) {
			if e.LastSuccessAt.After(newest) {
				newest = e.LastSuccessAt
			}
		})
	}
	if newest.IsZero() {
		return 0, false
	}
	return time.Since(newest), true
}

// slugify converts a camera name to a URL-safe slug
func slugify(name string) string {
	// Convert to lowercase
	slug := strings.ToLower(name)
	// Replace spaces and common separators with hyphens
	slug = regexp.MustCompile(`[\s_]+`).ReplaceAllString(slug, "-")
	// Remove all non-alphanumeric characters except hyphens
	slug = regexp.MustCompile(`[^a-z0-9-]`).ReplaceAllString(slug, "")
	// Replace multiple consecutive hyphens with a single hyphen
	slug = regexp.MustCompile(`-+`).ReplaceAllString(slug, "-")
	// Remove leading and trailing hyphens
	slug = strings.Trim(slug, "-")
	return slug
}

// Get returns a snapshot of a camera entry. It never waits: a cold store
// answers at once with an entry whose Image is empty, and the caller decides
// what that means. Callers that need bytes ask Ready(ctx) first.
func (s *Store) Get(cameraID string) (EntrySnapshot, bool) {
	// First try direct ID lookup
	entry, exists := s.index[cameraID]
	if exists {
		return entry.ShallowSnapshot(), true
	}

	// Then try slug-based lookup
	entry, exists = s.nameIndex[cameraID]
	if exists {
		return entry.ShallowSnapshot(), true
	}

	return EntrySnapshot{}, false
}

// UpdateRoadConditions updates the road conditions for a canyon
func (s *Store) UpdateRoadConditions(canyon string, conditions []RoadCondition) {
	s.roadConditionsMu.Lock()
	defer s.roadConditionsMu.Unlock()
	s.roadConditions[canyon] = conditions
}

// GetRoadConditions returns the current road conditions for a canyon
func (s *Store) GetRoadConditions(canyon string) []RoadCondition {
	s.roadConditionsMu.RLock()
	defer s.roadConditionsMu.RUnlock()
	conditions, exists := s.roadConditions[canyon]
	if !exists {
		return nil
	}
	// Return a copy to avoid external modification
	result := make([]RoadCondition, len(conditions))
	copy(result, conditions)
	return result
}

// StoreWeatherStationsById indexes UDOT weather stations by their Id for lookup by cameras.
// Each station is copied so the caller's slice can be discarded safely.
func (s *Store) StoreWeatherStationsById(stations []WeatherStation) {
	// Build outside the lock, swap under it, log after it. logger.Muted reaches
	// stdout in production and an unbuffered bubbletea channel in dev, so a
	// stalled log sink must never be reached while this writer holds the lock:
	// Go queues new RLock callers behind a waiting writer, which would freeze
	// every canyon page in GetWeatherStationsForCanyon.
	m := make(map[int]*WeatherStation, len(stations))
	for i := range stations {
		cp := stations[i]
		m[cp.Id] = &cp
	}

	s.weatherStationsMu.Lock()
	s.weatherStationsById = m
	s.weatherStationsMu.Unlock()

	logger.Muted("Indexed %d weather stations by Id", len(m))
}

// StoreWeatherStationsByStid indexes MesoWest/Synoptic/NWS stations by stid.
// Merges into the existing map so a partial poll does not wipe other stids.
func (s *Store) StoreWeatherStationsByStid(stations []WeatherStation) {
	// The merge has to happen under the lock, so only the log moves out. Note
	// the explicit Unlock instead of defer: logging while holding this lock
	// blocks every canyon page. See StoreWeatherStationsById.
	s.weatherStationsMu.Lock()

	if s.weatherStationsByStid == nil {
		s.weatherStationsByStid = make(map[string]*WeatherStation)
	}
	for i := range stations {
		cp := stations[i]
		// StationName carries stid for map key when Source tags it; prefer explicit
		// Id=0 stations keyed via CameraSourceId or name prefix "STID:".
		stid := ""
		if cp.CameraSourceId != nil && *cp.CameraSourceId != "" {
			stid = *cp.CameraSourceId
		}
		if stid == "" {
			continue
		}
		s.weatherStationsByStid[stid] = &cp
	}
	total := len(s.weatherStationsByStid)
	s.weatherStationsMu.Unlock()

	logger.Muted("Indexed %d weather stations by stid (total %d)", len(stations), total)
}

// SynopticStids returns the unique non-empty synopticStid values from all cameras.
func (s *Store) SynopticStids() []string {
	// No gate: entry.Camera is immutable after NewStore, so this answer is
	// already final before the first fetch cycle starts.
	seen := make(map[string]struct{})
	var out []string
	for _, e := range s.entries {
		e.Read(func(entry *Entry) {
			if entry.Camera == nil || entry.Camera.SynopticStid == nil {
				return
			}
			stid := *entry.Camera.SynopticStid
			if stid == "" {
				return
			}
			if _, ok := seen[stid]; ok {
				return
			}
			seen[stid] = struct{}{}
			out = append(out, stid)
		})
	}
	return out
}

// resolveStation prefers mountain MesoWest/Synoptic/NWS when available, else UDOT RWIS.
// Caller holds weatherStationsMu.
func (s *Store) resolveStation(udotID *int, stid *string) *WeatherStation {
	if stid != nil && *stid != "" {
		if station, ok := s.weatherStationsByStid[*stid]; ok && station != nil {
			cp := *station
			return &cp
		}
	}
	if udotID != nil {
		if station, ok := s.weatherStationsById[*udotID]; ok && station != nil {
			cp := *station
			return &cp
		}
	}
	return nil
}

// GetWeatherStation returns a copy of the weather station for a camera, or nil.
// Prefers MesoWest/Synoptic/NWS stid when available; falls back to UDOT RWIS.
// The returned pointer is not aliased into the store map.
func (s *Store) GetWeatherStation(cameraID string) *WeatherStation {
	// No gate: the weather maps are written by the UDOT and synoptic pollers,
	// never by FetchImages. Waiting on the image cycle here made a dead camera
	// origin park every camera page.

	entry, exists := s.index[cameraID]
	if !exists {
		entry, exists = s.nameIndex[cameraID]
	}
	if !exists {
		return nil
	}

	var udotID *int
	var stid *string
	entry.Read(func(e *Entry) {
		if e.Camera != nil {
			udotID = e.Camera.WeatherStationId
			stid = e.Camera.SynopticStid
		}
	})

	s.weatherStationsMu.RLock()
	defer s.weatherStationsMu.RUnlock()
	return s.resolveStation(udotID, stid)
}

// GetWeatherStationsForCanyon returns copies of weather stations for cameras in a canyon,
// acquiring the lock once instead of per-camera.
// Prefers mountain stid when available; otherwise UDOT RWIS.
func (s *Store) GetWeatherStationsForCanyon(canyon *Canyon) map[string]*WeatherStation {
	if canyon == nil {
		return nil
	}

	// No gate: see GetWeatherStation.
	s.weatherStationsMu.RLock()
	defer s.weatherStationsMu.RUnlock()

	result := make(map[string]*WeatherStation)
	for _, cam := range canyon.Cameras {
		if st := s.resolveStation(cam.WeatherStationId, cam.SynopticStid); st != nil {
			result[cam.ID] = st
		}
	}
	if len(result) == 0 {
		return nil
	}
	return result
}

// UpdateEvents updates the events for a canyon
func (s *Store) UpdateEvents(canyon string, events []Event) {
	s.eventsMu.Lock()
	defer s.eventsMu.Unlock()
	s.events[canyon] = events
}

// GetEvents returns the current events for a canyon
func (s *Store) GetEvents(canyon string) []Event {
	s.eventsMu.RLock()
	defer s.eventsMu.RUnlock()
	events, exists := s.events[canyon]
	if !exists {
		return nil
	}
	// Return a copy to avoid external modification
	result := make([]Event, len(events))
	copy(result, events)
	return result
}

// UpdateAvalancheDanger stores the global UAC Salt Lake danger rating.
func (s *Store) UpdateAvalancheDanger(d AvalancheDanger) {
	s.avalancheDangerMu.Lock()
	defer s.avalancheDangerMu.Unlock()
	cp := d
	s.avalancheDanger = &cp
}

// GetAvalancheDanger returns a copy of the current avalanche danger, or nil.
func (s *Store) GetAvalancheDanger() *AvalancheDanger {
	s.avalancheDangerMu.RLock()
	defer s.avalancheDangerMu.RUnlock()
	if s.avalancheDanger == nil {
		return nil
	}
	cp := *s.avalancheDanger
	return &cp
}

// UpdateAltaStatus stores Alta parking/road status.
func (s *Store) UpdateAltaStatus(st AltaStatus) {
	s.altaStatusMu.Lock()
	defer s.altaStatusMu.Unlock()
	cp := st
	s.altaStatus = &cp
}

// GetAltaStatus returns a copy of Alta status, or nil.
func (s *Store) GetAltaStatus() *AltaStatus {
	s.altaStatusMu.RLock()
	defer s.altaStatusMu.RUnlock()
	if s.altaStatus == nil {
		return nil
	}
	cp := *s.altaStatus
	return &cp
}
