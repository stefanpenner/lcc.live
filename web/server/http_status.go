package server

import (
	"errors"
	"net/http"

	"github.com/labstack/echo/v4"
)

// responseStatus reports the status the client will actually receive.
//
// Echo runs HTTPErrorHandler after the middleware chain unwinds, so a handler
// error has not been written yet when middleware looks at the response.
func responseStatus(c echo.Context, err error) int {
	// A status already written to the client wins over the error code.
	if c.Response().Committed {
		return c.Response().Status
	}
	if err == nil {
		return c.Response().Status
	}
	var he *echo.HTTPError
	if errors.As(err, &he) {
		return he.Code
	}
	return http.StatusInternalServerError
}
