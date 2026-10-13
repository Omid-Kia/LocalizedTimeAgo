// Package guide serves static learning pages bundled into the binary.
package guide

import (
	_ "embed"
	"net/http"

	"github.com/labstack/echo/v4"
)

// KubernetesPath is the route of the Kubernetes object schema page.
// It has two segments so it can never shadow a short code served by GET /:code.
const KubernetesPath = "/guides/kubernetes"

//go:embed kubernetes.html
var kubernetesPage []byte

// Kubernetes serves the interactive Kubernetes object schema page.
func Kubernetes(c echo.Context) error {
	return c.HTMLBlob(http.StatusOK, kubernetesPage)
}
