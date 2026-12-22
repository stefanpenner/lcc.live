package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/labstack/echo/v4/middleware"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type nilProbe struct{ N int }

// cacheTestEcho serves a body large enough for gzip to engage. A bare
// recorder cannot catch a Vary clobber, so gzip must really be in the chain.
func cacheTestEcho(withGzip, dev bool) *echo.Echo {
	e := echo.New()
	if withGzip {
		e.Use(middleware.GzipWithConfig(middleware.GzipConfig{MinLength: 1}))
	}
	e.GET("/", func(c echo.Context) error {
		c.Response().Header().Set("Content-Type", "text/html")
		_, notModified, err := SetCacheHeaders(c, CacheConfig{ETag: `"x"`, DevMode: dev})
		if err != nil {
			return err
		}
		if notModified {
			return c.NoContent(http.StatusNotModified)
		}
		return c.String(http.StatusOK, strings.Repeat("hello ", 200))
	})
	return e
}

func varyTokens(h http.Header) []string {
	var out []string
	for _, line := range h.Values("Vary") {
		for _, tok := range strings.Split(line, ",") {
			out = append(out, strings.TrimSpace(tok))
		}
	}
	return out
}

func serveCacheTest(t *testing.T, e *echo.Echo, acceptEncoding string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("GET", "/", nil)
	if acceptEncoding != "" {
		req.Header.Set("Accept-Encoding", acceptEncoding)
	}
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	return rec
}

func TestSetCacheHeaders_Vary(t *testing.T) {
	cases := []struct {
		name     string
		gzip     bool
		encoding string
	}{
		{"gzip middleware, client sends gzip", true, "gzip"},
		{"gzip middleware, client sends no encoding", true, ""},
		{"no gzip middleware", false, "gzip"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := serveCacheTest(t, cacheTestEcho(tc.gzip, false), tc.encoding)
			toks := varyTokens(rec.Header())
			assert.Contains(t, toks, "Accept-Encoding")
			assert.NotContains(t, toks, "Accept")
			n := 0
			for _, tok := range toks {
				if strings.EqualFold(tok, "Accept-Encoding") {
					n++
				}
			}
			assert.Equal(t, 1, n, "Vary must list Accept-Encoding once: %v", rec.Header().Values("Vary"))
		})
	}
}

func TestSetCacheHeaders_GzipActuallyRan(t *testing.T) {
	rec := serveCacheTest(t, cacheTestEcho(true, false), "gzip")
	assert.Equal(t, "gzip", rec.Header().Get("Content-Encoding"))
}

func TestSetCacheHeaders_DevModeVaryStar(t *testing.T) {
	rec := serveCacheTest(t, cacheTestEcho(true, true), "gzip")
	assert.Equal(t, []string{"*"}, rec.Header().Values("Vary")[len(rec.Header().Values("Vary"))-1:])
	assert.Contains(t, rec.Header().Get("Cache-Control"), "no-store")
}

func TestHashPart_NilIsAbsent(t *testing.T) {
	var nilPtr *nilProbe
	var nilMap map[string]int
	var nilSlice []int
	var nilIface any
	assert.Equal(t, "", hashPart(nil))
	assert.Equal(t, "", hashPart(nilPtr))
	assert.Equal(t, "", hashPart(nilMap))
	assert.Equal(t, "", hashPart(nilSlice))
	assert.Equal(t, "", hashPart(nilIface))
	assert.NotEqual(t, "", hashPart(&nilProbe{N: 1}))
	assert.NotEqual(t, "", hashPart(map[string]int{}))
}

func TestCompositeETag_TypedNilAddsNoSegment(t *testing.T) {
	var nilPtr *nilProbe
	with := compositeETag(`"r"`, []any{&nilProbe{N: 1}, nilPtr}, "html")
	without := compositeETag(`"r"`, []any{&nilProbe{N: 1}}, "html")
	assert.Equal(t, without, with)
}

func TestSetCacheHeaders_WeakETagIfNoneMatch(t *testing.T) {
	e := cacheTestEcho(false, false)

	first := serveCacheTest(t, e, "")
	etag := first.Header().Get("ETag")
	require.NotEmpty(t, etag)

	cases := []struct {
		name        string
		ifNoneMatch string
		wantCode    int
	}{
		{"strong match", etag, http.StatusNotModified},
		{"cloudflare weak match", "W/" + etag, http.StatusNotModified},
		{"comma-separated list with weak match", `"other", W/` + etag, http.StatusNotModified},
		{"wildcard", "*", http.StatusNotModified},
		{"mismatch", `W/"wrong"`, http.StatusOK},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest("GET", "/", nil)
			req.Header.Set("If-None-Match", tc.ifNoneMatch)
			rec := httptest.NewRecorder()
			e.ServeHTTP(rec, req)
			assert.Equal(t, tc.wantCode, rec.Code)
		})
	}
}

func TestSetCacheHeaders_JSONContentTypeSuffix(t *testing.T) {
	e := echo.New()
	e.GET("/api/canyon/LCC/udot", func(c echo.Context) error {
		c.Response().Header().Set("Content-Type", "application/json; charset=UTF-8")
		_, notModified, err := SetCacheHeaders(c, CacheConfig{ETag: `"x"`})
		if err != nil {
			return err
		}
		if notModified {
			return c.NoContent(http.StatusNotModified)
		}
		return c.String(http.StatusOK, `{}`)
	})

	req := httptest.NewRequest("GET", "/api/canyon/LCC/udot", nil)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.True(t, strings.HasSuffix(rec.Header().Get("ETag"), `-json"`), "got ETag %q", rec.Header().Get("ETag"))
}
