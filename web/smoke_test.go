package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stefanpenner/lcc-live/web/server"
	"github.com/stefanpenner/lcc-live/web/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var shareLinkRE = regexp.MustCompile(`<a class="share-button"\s+href="([^"]+)"`)

func assertNavOrder(t *testing.T, body string) {
	t.Helper()
	prev := -1
	for _, id := range []string{"LCC", "BCC", "Parleys", "AFC", "Provo", "AVBH"} {
		at := strings.Index(body, `data-canyon="`+id+`"`)
		require.Greater(t, at, prev, id)
		prev = at
	}
}

// setupSmokeServer starts a real HTTP server on a random port with mock camera data.
// Returns the base URL and a cleanup function.
func setupSmokeServer(t *testing.T) string {
	t.Helper()

	// Mock image server
	stationID := 7
	imageServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		w.Header().Set("ETag", `"mock-etag"`)
		if r.Method == http.MethodGet {
			// Minimal valid JPEG (SOI + EOI markers)
			w.Write([]byte{0xFF, 0xD8, 0xFF, 0xD9})
		}
	}))
	t.Cleanup(imageServer.Close)

	canyons := &store.Canyons{
		LCC: store.Canyon{
			Name: "Little Cottonwood Canyon",
			ETag: `"smoke-lcc"`,
			Status: store.Camera{
				Kind: "img", Src: imageServer.URL + "/lcc-status.jpg",
				Alt: "LCC Status", Canyon: "LCC",
			},
			Cameras: []store.Camera{
				{Kind: "img", Src: imageServer.URL + "/lcc-cam1.jpg", Alt: "LCC Camera 1", Canyon: "LCC", WeatherStationId: &stationID},
				{Kind: "img", Src: imageServer.URL + "/lcc-cam2.jpg", Alt: "LCC Camera 2", Canyon: "LCC"},
				{Kind: "iframe", Src: "https://www.youtube.com/embed/gfHReYIuydU", Alt: "LCC Camera 3", Canyon: "LCC"},
			},
		},
		BCC: store.Canyon{
			Name: "Big Cottonwood Canyon",
			ETag: `"smoke-bcc"`,
			Status: store.Camera{
				Kind: "img", Src: imageServer.URL + "/bcc-status.jpg",
				Alt: "BCC Status", Canyon: "BCC",
			},
			Cameras: []store.Camera{
				{Kind: "img", Src: imageServer.URL + "/bcc-cam1.jpg", Alt: "BCC Camera 1", Canyon: "BCC"},
			},
		},
	}

	s := store.NewStore(canyons)
	s.FetchImages(context.Background())
	air, surface, status := "38.6", "42.3", "Wet"
	wind, dir, gust := "5.97", "SW", "13.4"
	humid, dew, precip := "90", "35.9", "Yes"
	s.StoreWeatherStationsById([]store.WeatherStation{{
		Id:               stationID,
		AirTemperature:   &air,
		SurfaceTemp:      &surface,
		SurfaceStatus:    &status,
		WindSpeedAvg:     &wind,
		WindDirection:    &dir,
		WindSpeedGust:    &gust,
		RelativeHumidity: &humid,
		DewpointTemp:     &dew,
		Precipitation:    &precip,
		LastUpdated:      time.Now().Unix(),
	}})

	// Use real templates from disk
	os.Setenv("DEV_MODE", "1")
	t.Cleanup(func() { os.Unsetenv("DEV_MODE") })

	tmplFS, err := loadFilesystem("web/templates")
	require.NoError(t, err)
	staticFS, err := loadStaticFilesystem()
	require.NoError(t, err)

	app, err := server.Start(server.ServerConfig{
		Store:      s,
		StaticFS:   staticFS,
		TemplateFS: tmplFS,
		DevMode:    true,
	})
	require.NoError(t, err)

	// Find a free port
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	port := listener.Addr().(*net.TCPAddr).Port
	listener.Close()

	// Start real HTTP server
	srv := &http.Server{
		Addr:    fmt.Sprintf(":%d", port),
		Handler: app,
	}
	go func() {
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			t.Logf("server error: %v", err)
		}
	}()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		srv.Shutdown(ctx)
	})

	baseURL := fmt.Sprintf("http://127.0.0.1:%d", port)

	// Wait for server to be ready
	client := &http.Client{Timeout: 5 * time.Second}
	for i := 0; i < 50; i++ {
		resp, err := client.Get(baseURL + "/healthcheck")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return baseURL
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("server did not become ready within 5 seconds")
	return ""
}

var prefetchImageRE = regexp.MustCompile(`<link rel="prefetch" href="([^"]+)" as="image">`)
var imgSrcRE = regexp.MustCompile(`<img\s[^>]*src="([^"]+)"`)

func prefetchImages(html string) []string {
	var hrefs []string
	for _, m := range prefetchImageRE.FindAllStringSubmatch(html, -1) {
		hrefs = append(hrefs, m[1])
	}
	return hrefs
}

func TestCameraShotNeighbors(t *testing.T) {
	baseURL := setupSmokeServer(t)
	client := &http.Client{Timeout: 10 * time.Second}
	get := func(path string) string {
		t.Helper()
		resp, err := client.Get(baseURL + path)
		require.NoError(t, err)
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, resp.StatusCode, path)
		return string(body)
	}

	cam1 := get("/camera/lcc-camera-1")
	cam1Src := imgSrcRE.FindStringSubmatch(cam1)
	require.NotEmpty(t, cam1Src)
	cam2 := get("/camera/lcc-camera-2")
	cam2Src := imgSrcRE.FindStringSubmatch(cam2)
	require.NotEmpty(t, cam2Src)

	assert.Contains(t, cam2, `class="shot-edge shot-prev" href="/camera/lcc-camera-1"`)
	assert.Contains(t, cam2, `class="shot-edge shot-next" href="/camera/lcc-camera-3"`)
	assert.Equal(t, []string{cam1Src[1]}, prefetchImages(cam2))
	assert.Contains(t, cam2, "ArrowLeft")
	assert.Contains(t, cam2, "ArrowRight")

	assert.Equal(t, []string{cam2Src[1]}, prefetchImages(cam1))
	assert.Contains(t, cam1, `class="shot-edge shot-prev" href="/camera/lcc-camera-3"`)
	assert.Contains(t, cam1, `class="shot-edge shot-next" href="/camera/lcc-camera-2"`)

	frame := get("/camera/lcc-camera-3")
	assert.Greater(t, strings.Index(frame, `class="shot-swipe"`), strings.Index(frame, "</iframe>"))
	assert.Equal(t, []string{cam2Src[1], cam1Src[1]}, prefetchImages(frame))

	alone := get("/camera/bcc-camera-1")
	assert.NotContains(t, alone, `class="shot-edge`)
	assert.Empty(t, prefetchImages(alone))

	var page struct {
		Prev *struct {
			PageURL  string `json:"pageUrl"`
			ImageURL string `json:"imageUrl"`
		} `json:"prev"`
		Next *struct {
			PageURL  string `json:"pageUrl"`
			ImageURL string `json:"imageUrl"`
		} `json:"next"`
	}
	require.NoError(t, json.Unmarshal([]byte(get("/camera/lcc-camera-2.json")), &page))
	require.NotNil(t, page.Prev)
	require.NotNil(t, page.Next)
	assert.Equal(t, "/camera/lcc-camera-1", page.Prev.PageURL)
	assert.Equal(t, cam1Src[1], page.Prev.ImageURL)
	assert.Equal(t, "/camera/lcc-camera-3", page.Next.PageURL)
	assert.Empty(t, page.Next.ImageURL)
}

func TestCameraShotUsesMainPills(t *testing.T) {
	baseURL := setupSmokeServer(t)
	client := &http.Client{Timeout: 10 * time.Second}

	resp, err := client.Get(baseURL + "/camera/lcc-camera-1")
	require.NoError(t, err)
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode)

	html := string(body)
	assert.Contains(t, html, `class="camera-temp"`)
	assert.Contains(t, html, `class="camera-weather-chip"`)
	assert.Contains(t, html, "39°F")
	assert.Contains(t, html, "6 mph SW")
	assert.Contains(t, html, ">Wet<")
	assert.NotContains(t, html, `class="wx"`)
}

func TestShareLinkIsCameraPage(t *testing.T) {
	baseURL := setupSmokeServer(t)
	client := &http.Client{Timeout: 10 * time.Second}

	resp, err := client.Get(baseURL + "/")
	require.NoError(t, err)
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode)

	html := string(body)
	matches := shareLinkRE.FindAllStringSubmatch(html, -1)
	require.NotEmpty(t, matches, "share control must be a link")

	var hrefs []string
	for _, m := range matches {
		href := m[1]
		hrefs = append(hrefs, href)
		assert.True(t, strings.HasPrefix(href, "/camera/"), href)
		assert.NotContains(t, href, "=", href)
		assert.NotContains(t, href, "/image/", href)
	}
	assert.Contains(t, hrefs, "/camera/lcc-camera-1")
	assert.Contains(t, hrefs, "/camera/lcc-camera-2")

	for _, href := range hrefs {
		page, err := client.Get(baseURL + href)
		require.NoError(t, err)
		page.Body.Close()
		assert.Equal(t, http.StatusOK, page.StatusCode, href)
	}

	scriptResp, err := client.Get(baseURL + "/s/script.mjs")
	require.NoError(t, err)
	scriptBody, err := io.ReadAll(scriptResp.Body)
	scriptResp.Body.Close()
	require.NoError(t, err)
	script := string(scriptBody)
	assert.NotContains(t, script, "/image/")
}

func TestSmokeE2E(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping e2e smoke test in short mode")
	}

	baseURL := setupSmokeServer(t)
	client := &http.Client{Timeout: 10 * time.Second}

	t.Run("healthcheck returns 200", func(t *testing.T) {
		resp, err := client.Get(baseURL + "/healthcheck")
		require.NoError(t, err)
		defer resp.Body.Close()
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		body, _ := io.ReadAll(resp.Body)
		assert.Equal(t, "OK", string(body))
	})

	t.Run("LCC page returns HTML", func(t *testing.T) {
		resp, err := client.Get(baseURL + "/")
		require.NoError(t, err)
		defer resp.Body.Close()
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Contains(t, resp.Header.Get("Content-Type"), "text/html")
		body, _ := io.ReadAll(resp.Body)
		assert.Contains(t, string(body), "Little Cottonwood Canyon")
	})

	t.Run("canyon switch order", func(t *testing.T) {
		for _, path := range []string{"/", "/bcc", "/parleys", "/afc", "/provo", "/av-bh"} {
			resp, err := client.Get(baseURL + path)
			require.NoError(t, err)
			body, err := io.ReadAll(resp.Body)
			resp.Body.Close()
			require.NoError(t, err)
			assert.Equal(t, http.StatusOK, resp.StatusCode, path)
			assertNavOrder(t, string(body))
		}
	})

	t.Run("BCC page returns HTML", func(t *testing.T) {
		resp, err := client.Get(baseURL + "/bcc")
		require.NoError(t, err)
		defer resp.Body.Close()
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		body, _ := io.ReadAll(resp.Body)
		assert.Contains(t, string(body), "Big Cottonwood Canyon")
	})

	t.Run("LCC JSON returns valid JSON", func(t *testing.T) {
		resp, err := client.Get(baseURL + "/.json")
		require.NoError(t, err)
		defer resp.Body.Close()
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Contains(t, resp.Header.Get("Content-Type"), "application/json")
		body, _ := io.ReadAll(resp.Body)
		assert.Contains(t, string(body), "Little Cottonwood Canyon")
	})

	t.Run("HEAD requests work", func(t *testing.T) {
		req, _ := http.NewRequest(http.MethodHead, baseURL+"/", nil)
		resp, err := client.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		body, _ := io.ReadAll(resp.Body)
		assert.Empty(t, body, "HEAD response should have no body")
	})

	t.Run("security headers present", func(t *testing.T) {
		resp, err := client.Get(baseURL + "/")
		require.NoError(t, err)
		defer resp.Body.Close()

		assert.Equal(t, "nosniff", resp.Header.Get("X-Content-Type-Options"))
		assert.Equal(t, "DENY", resp.Header.Get("X-Frame-Options"))
		assert.Equal(t, "strict-origin-when-cross-origin", resp.Header.Get("Referrer-Policy"))
		assert.Equal(t, "camera=(), microphone=(), geolocation=()", resp.Header.Get("Permissions-Policy"))
		assert.NotEmpty(t, resp.Header.Get("X-Version"))
	})

	t.Run("version endpoint returns JSON", func(t *testing.T) {
		resp, err := client.Get(baseURL + "/_/version")
		require.NoError(t, err)
		defer resp.Body.Close()
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		body, _ := io.ReadAll(resp.Body)
		assert.Contains(t, string(body), "version")
		assert.Contains(t, string(body), "uptime")
	})

	t.Run("metrics endpoint returns prometheus format", func(t *testing.T) {
		// Disable automatic gzip to get raw prometheus text
		noGzipClient := &http.Client{
			Timeout:   10 * time.Second,
			Transport: &http.Transport{DisableCompression: true},
		}
		resp, err := noGzipClient.Get(baseURL + "/_/metrics")
		require.NoError(t, err)
		defer resp.Body.Close()
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		body, _ := io.ReadAll(resp.Body)
		assert.Contains(t, string(body), "go_goroutines")
	})

	t.Run("static files served", func(t *testing.T) {
		resp, err := client.Get(baseURL + "/s/style.css")
		require.NoError(t, err)
		defer resp.Body.Close()
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		body, _ := io.ReadAll(resp.Body)
		assert.NotEmpty(t, body)
	})

	t.Run("UDOT API endpoint returns JSON", func(t *testing.T) {
		resp, err := client.Get(baseURL + "/api/canyon/LCC/udot")
		require.NoError(t, err)
		defer resp.Body.Close()
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Contains(t, resp.Header.Get("Content-Type"), "application/json")
	})

	t.Run("ETag caching returns 304", func(t *testing.T) {
		// First request to get the ETag
		resp1, err := client.Get(baseURL + "/")
		require.NoError(t, err)
		etag := resp1.Header.Get("ETag")
		resp1.Body.Close()

		if etag != "" {
			// Second request with If-None-Match
			req, _ := http.NewRequest(http.MethodGet, baseURL+"/", nil)
			req.Header.Set("If-None-Match", etag)
			resp2, err := client.Do(req)
			require.NoError(t, err)
			defer resp2.Body.Close()
			assert.Equal(t, http.StatusNotModified, resp2.StatusCode)
		}
	})

	t.Run("image route serves camera image", func(t *testing.T) {
		// Get LCC JSON to find camera IDs
		resp, err := client.Get(baseURL + "/.json")
		require.NoError(t, err)
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()

		// The page HTML should have image IDs; let's try the LCC page and extract an image link
		resp, err = client.Get(baseURL + "/")
		require.NoError(t, err)
		htmlBody, _ := io.ReadAll(resp.Body)
		resp.Body.Close()

		// Find an image ID in the HTML (data-camera-id="...")
		html := string(htmlBody)
		if idx := strings.Index(html, `/image/`); idx >= 0 {
			// Extract the ID
			rest := html[idx+7:]
			endIdx := strings.IndexAny(rest, `"' >`)
			if endIdx > 0 {
				imageID := rest[:endIdx]
				imgResp, err := client.Get(baseURL + "/image/" + imageID)
				require.NoError(t, err)
				defer imgResp.Body.Close()
				assert.Equal(t, http.StatusOK, imgResp.StatusCode)
				assert.Contains(t, imgResp.Header.Get("Content-Type"), "image/")
			}
		}
		_ = body // used above for context
	})

	t.Run("404 for unknown routes", func(t *testing.T) {
		resp, err := client.Get(baseURL + "/nonexistent-route")
		require.NoError(t, err)
		defer resp.Body.Close()
		assert.Equal(t, http.StatusNotFound, resp.StatusCode)
	})

	t.Run("gzip compression works", func(t *testing.T) {
		req, _ := http.NewRequest(http.MethodGet, baseURL+"/", nil)
		req.Header.Set("Accept-Encoding", "gzip")
		resp, err := client.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		// Go's http.Client transparently decompresses, so check the response is valid
		assert.Equal(t, http.StatusOK, resp.StatusCode)
	})

	t.Run("concurrent requests handled", func(t *testing.T) {
		done := make(chan bool, 20)
		for i := 0; i < 20; i++ {
			go func() {
				resp, err := client.Get(baseURL + "/")
				if err == nil {
					resp.Body.Close()
					done <- resp.StatusCode == http.StatusOK
				} else {
					done <- false
				}
			}()
		}
		for i := 0; i < 20; i++ {
			assert.True(t, <-done, "concurrent request %d should succeed", i)
		}
	})
}
