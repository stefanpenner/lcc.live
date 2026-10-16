package server

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// requestSeries returns the request counts keyed by "method path status"
// as read from the real default Prometheus registry.
func requestSeries(t *testing.T) map[string]float64 {
	t.Helper()
	families, err := prometheus.DefaultGatherer.Gather()
	require.NoError(t, err)
	out := map[string]float64{}
	for _, f := range families {
		if f.GetName() != "lcc_http_requests_total" {
			continue
		}
		for _, m := range f.GetMetric() {
			l := map[string]string{}
			for _, p := range m.GetLabel() {
				l[p.GetName()] = p.GetValue()
			}
			out[l["method"]+" "+l["path"]+" "+l["status"]] = m.GetCounter().GetValue()
		}
	}
	return out
}

func newMetricsEcho() *echo.Echo {
	e := echo.New()
	e.Use(MetricsMiddleware())
	e.GET("/m/notfound", func(c echo.Context) error {
		return echo.NewHTTPError(http.StatusNotFound, "nope")
	})
	e.GET("/m/plainerr", func(c echo.Context) error {
		return assert.AnError
	})
	e.GET("/m/nocontent", func(c echo.Context) error {
		return c.NoContent(http.StatusNoContent)
	})
	e.GET("/image/:id", func(c echo.Context) error {
		return c.String(http.StatusOK, "img")
	})
	return e
}

func serve(e *echo.Echo, path string) {
	e.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, path, nil))
}

// delta serves path and returns how much the series key grew.
func delta(t *testing.T, e *echo.Echo, path, key string) float64 {
	t.Helper()
	before := requestSeries(t)[key]
	serve(e, path)
	return requestSeries(t)[key] - before
}

func TestMetricsStatusLabel(t *testing.T) {
	e := newMetricsEcho()
	cases := []struct {
		name, path, key string
	}{
		{"http error 404", "/m/notfound", "GET /m/notfound 404"},
		{"plain error 500", "/m/plainerr", "GET /m/plainerr 500"},
		{"written 204", "/m/nocontent", "GET /m/nocontent 204"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, 1.0, delta(t, e, tc.path, tc.key))
		})
	}
}

func TestMetricsMatchedRouteKeepsPattern(t *testing.T) {
	e := newMetricsEcho()
	assert.Equal(t, 1.0, delta(t, e, "/image/abc123", "GET /image/:id 200"))
}

func TestMetricsUnmatchedPathIsOther(t *testing.T) {
	e := newMetricsEcho()
	assert.Equal(t, 1.0, delta(t, e, "/.env", "GET <other> 404"))
}

// Pins the cardinality leak: scanner paths must collapse to ONE series.
func TestMetricsUnmatchedPathsShareOneSeries(t *testing.T) {
	e := newMetricsEcho()
	before := requestSeries(t)
	for _, p := range []string{"/.env", "/.env.backup", "/.aws/config", "/.git/config", "/wp-content/plugins/x", "/_phpinfo.php"} {
		serve(e, p)
	}
	after := requestSeries(t)
	assert.Equal(t, 6.0, after["GET <other> 404"]-before["GET <other> 404"])
	for k := range after {
		if _, seen := before[k]; !seen {
			assert.Equal(t, "GET <other> 404", k, "new series minted for unmatched path")
		}
	}
	for _, p := range []string{"/.env", "/.env.backup", "/.aws/config", "/.git/config", "/wp-content/plugins/x", "/_phpinfo.php"} {
		assert.NotContains(t, after, "GET "+p+" 404")
		assert.NotContains(t, after, "GET "+p+" 200")
	}
}
