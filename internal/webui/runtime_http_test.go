package webui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/gin-gonic/gin"
)

func TestRuntimeManifestGinNoRoute(t *testing.T) {
	files, digest := runtimeFixture(t, "python-numpy")
	registry := NewRuntimeRegistry(files)
	_, raw, ok := registry.Lookup(digest, true)
	if !ok {
		t.Fatal("fixture unavailable")
	}
	gin.SetMode(gin.ReleaseMode)
	router := gin.New()
	handler := serveAssets(files)
	router.NoRoute(func(c *gin.Context) { handler.ServeHTTP(c.Writer, c.Request) })
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(method, "/runtime/manifests/"+digest+".json", nil))
		if response.Code != http.StatusOK || response.Header().Get("Cache-Control") != immutableRuntimeCache {
			t.Fatalf("%s manifest status%d headers%v", method, response.Code, response.Header())
		}
		if method == http.MethodGet && response.Body.String() != string(raw) {
			t.Fatal("manifest bytes changed")
		}
		if method == http.MethodHead && response.Body.Len() != 0 {
			t.Fatal("HEAD emitted bytes")
		}
	}
	checkRuntimeGinAssets(t, router, files)
	for _, path := range []string{"/runtime/manifests/" + strings.Repeat("a", 64) + ".json", "/runtime/missing-0123456789abcdef.js"} {
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != http.StatusNotFound || strings.Contains(response.Header().Get("Cache-Control"), "immutable") {
			t.Fatal("missing cached", response.Code)
		}
	}
	for path := range files {
		if strings.HasSuffix(path, ".whl") {
			delete(files, path)
		}
	}
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/runtime/manifests/"+digest+".json", nil))
	if response.Code != http.StatusNotFound || strings.Contains(response.Header().Get("Cache-Control"), "immutable") {
		t.Fatal("unavailable cached", response.Code)
	}
}

func checkRuntimeGinAssets(t *testing.T, router http.Handler, files fstest.MapFS) {
	t.Helper()
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/runtime/python-numpy.json", nil))
	if response.Code != http.StatusOK || response.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("alias response", response.Code)
	}
	for path := range files {
		if strings.HasSuffix(path, ".whl") || strings.HasSuffix(path, ".wasm") {
			response := httptest.NewRecorder()
			router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/"+path, nil))
			if response.Code != http.StatusOK || response.Header().Get("Cache-Control") != immutableRuntimeCache {
				t.Fatal("asset response", response.Code)
			}
		}
	}
}
