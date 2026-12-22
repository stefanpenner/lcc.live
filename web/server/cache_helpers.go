package server

import (
	"errors"
	"net/http"
	"reflect"
	"strings"

	"github.com/labstack/echo/v4"
)

// CacheConfig is the cache key for one response.
// ETag is used as-is. Each Hash value is reduced with StableJSONHash.
type CacheConfig struct {
	ETag    string
	Hash    []any
	DevMode bool
}

// SetCacheHeaders writes cache headers and reports whether to return 304.
// Content-Type must already be set.
func SetCacheHeaders(c echo.Context, config CacheConfig) (string, bool, error) {
	if c.Response().Header().Get("Content-Type") == "" {
		return "", false, errors.New("Content-Type must be set before calling SetCacheHeaders")
	}

	format := "html"
	if strings.Contains(strings.ToLower(c.Response().Header().Get("Content-Type")), "application/json") ||
		strings.HasSuffix(c.Request().URL.Path, ".json") {
		format = "json"
	}

	etag := compositeETag(config.ETag, config.Hash, format)

	if config.DevMode {
		h := c.Response().Header()
		h.Set("Cache-Control", "no-cache, no-store, must-revalidate, private")
		h.Set("Pragma", "no-cache")
		h.Set("Expires", "0")
		h.Set("Vary", "*")
		return etag, false, nil
	}

	h := c.Response().Header()
	h.Set("Cache-Control", "public, max-age=30, stale-while-revalidate=120, must-revalidate")
	h.Set("ETag", etag)
	// Add, never Set: the gzip middleware already put Accept-Encoding in Vary,
	// and Set erased it, so Cloudflare served one encoding to every client.
	// Body format comes from the .json suffix, so Vary: Accept is not needed.
	addVary(h, "Accept-Encoding")

	if etagMatches(c.Request().Header.Get("If-None-Match"), etag) {
		return etag, true, nil
	}
	return etag, false, nil
}

// etagMatches implements RFC 9110 §13.1.2 weak comparison for If-None-Match.
// Cloudflare weakens strong ETags to W/"..." when compressing at the edge, so
// strict string equality misses revalidation requests from browsers and apps.
func etagMatches(ifNoneMatch, etag string) bool {
	if ifNoneMatch == "" || etag == "" {
		return false
	}
	target := strings.TrimPrefix(strings.TrimSpace(etag), "W/")
	for _, candidate := range strings.Split(ifNoneMatch, ",") {
		c := strings.TrimSpace(candidate)
		if c == "*" || strings.TrimPrefix(c, "W/") == target {
			return true
		}
	}
	return false
}

func compositeETag(ready string, values []any, format string) string {
	parts := []string{GetVersionString()}
	if token := strings.Trim(ready, `"`); token != "" {
		parts = append(parts, token)
	}
	for _, v := range values {
		if token := hashPart(v); token != "" {
			parts = append(parts, token)
		}
	}
	if format != "" {
		parts = append(parts, format)
	}
	return `"` + strings.Join(parts, "-") + `"`
}

// addVary appends token to Vary unless a Vary line already lists it.
func addVary(h http.Header, token string) {
	for _, line := range h.Values("Vary") {
		for _, t := range strings.Split(line, ",") {
			if strings.EqualFold(strings.TrimSpace(t), token) {
				return
			}
		}
	}
	h.Add("Vary", token)
}

func hashPart(v any) string {
	if v == nil {
		return ""
	}
	// A nil pointer in an interface is not == nil. Without this check it hashes
	// as JSON null, so canyons without Alta status get a constant ETag segment.
	switch rv := reflect.ValueOf(v); rv.Kind() {
	case reflect.Pointer, reflect.Interface, reflect.Map, reflect.Slice:
		if rv.IsNil() {
			return ""
		}
	}
	hash, err := StableJSONHash(v)
	if err != nil {
		return ""
	}
	return strings.Trim(hash, `"`)
}
