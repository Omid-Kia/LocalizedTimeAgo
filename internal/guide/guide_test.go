package guide

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTestServer() *echo.Echo {
	e := echo.New()
	e.GET(KubernetesPath, Kubernetes)
	e.GET("/:code", func(c echo.Context) error {
		return c.String(http.StatusFound, c.Param("code"))
	})
	return e
}

func TestKubernetesServesPage(t *testing.T) {
	rec := httptest.NewRecorder()
	newTestServer().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, KubernetesPath, nil))

	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, echo.MIMETextHTMLCharsetUTF8, rec.Header().Get(echo.HeaderContentType))
	assert.Contains(t, rec.Body.String(), "<title>Kubernetes Object Schema</title>")
}

func TestShortCodeRouteStillMatchesSingleSegment(t *testing.T) {
	rec := httptest.NewRecorder()
	newTestServer().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/guides", nil))

	assert.Equal(t, http.StatusFound, rec.Code)
	assert.Equal(t, "guides", rec.Body.String())
}
