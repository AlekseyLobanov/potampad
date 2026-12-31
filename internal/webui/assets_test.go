package webui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func TestSPARoutes(t *testing.T) {
	handler := Handler()
	for _, tc := range []struct {
		method, path string
		want         int
	}{
		{http.MethodGet, "/", http.StatusOK},
		{http.MethodGet, "/admin", http.StatusOK},
		{http.MethodGet, "/history", http.StatusOK},
		{http.MethodGet, "/history/", http.StatusOK},
		{http.MethodGet, "/room/demo", http.StatusOK},
		{http.MethodGet, "/r/demo", http.StatusOK},
		{http.MethodGet, "/group-review/demo", http.StatusOK},
		{http.MethodGet, "/admin/groups/demo/review", http.StatusOK},
		{http.MethodHead, "/admin", http.StatusOK},
		{http.MethodPost, "/admin", http.StatusMethodNotAllowed},
		{http.MethodGet, "/assets/missing.js", http.StatusNotFound},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
			if w.Code != tc.want {
				t.Fatalf("status = %d, want %d", w.Code, tc.want)
			}
			if tc.want == http.StatusOK && w.Header().Get("Cache-Control") != "no-store" {
				t.Fatal("SPA response must not be cached")
			}
			if tc.method == http.MethodHead && w.Body.Len() != 0 {
				t.Fatal("HEAD returned a body")
			}
		})
	}
}

func TestRuntimeAssets(t *testing.T) {
	files, _ := runtimeFixture(t, "python-base")
	files["runtime/manifest.json"] = &fstest.MapFile{Data: []byte("{}")}
	var manifest RuntimeManifest
	if err := json.Unmarshal(files["runtime/python-base.json"].Data, &manifest); err != nil {
		t.Fatal(err)
	}
	wasm := "/runtime/" + manifest.Assets["wasm"].File
	handler := serveAssets(files)

	for _, test := range []struct{ path, cache, mime string }{
		{"/runtime/manifest.json", "no-store", "application/json"},
		{wasm, "public, max-age=31536000, immutable", "application/wasm"},
	} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, test.path, nil))
		if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != test.cache ||
			!strings.HasPrefix(w.Header().Get("Content-Type"), test.mime) {
			t.Errorf("%s: unexpected response: %d %#v", test.path, w.Code, w.Header())
		}
	}
}

func TestHistoryViewerTrustedKeys(t *testing.T) {
	fixture := fstest.MapFS{
		"index.html":          {Data: []byte("<html>" + historyKeysOpen + "\n {} \n" + historyKeysClose + "</html>")},
		"history-viewer.html": {Data: []byte("<html>" + historyKeysPlaceholder + "</html>")},
	}
	handler := serveAssets(fixture, map[string]string{"old": "old-public", "new": "new-public"})
	for _, path := range []string{"/", "/r/demo", "/admin", "/history", "/history/", "/history-viewer.html"} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" || !strings.Contains(w.Body.String(), `{"new":"new-public","old":"old-public"}`) {
			t.Fatalf("missing trusted keys at %s: %d %q", path, w.Code, w.Body)
		}
		if path == "/history-viewer.html" && !strings.Contains(w.Header().Get("Content-Disposition"), "attachment") {
			t.Fatal("offline viewer not downloadable")
		}
	}
	fixture["history-viewer.html"] = &fstest.MapFile{Data: []byte("<html></html>")}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/history-viewer.html", nil))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatal("missing trust marker silently accepted")
	}
}

func TestHistoryViewerRejectsInvalidTrustMarker(t *testing.T) {
	for _, marker := range []string{
		historyKeysOpen + `{"external":"key"}` + historyKeysClose,
		historyKeysPlaceholder + historyKeysPlaceholder,
		historyKeysOpen + `{}`,
		historyKeysOpen + "\u00a0{}" + historyKeysClose,
	} {
		if result := injectViewerKeys([]byte(marker), []byte(`{"trusted":"key"}`)); result != nil {
			t.Fatal("accepted malformed trust marker")
		}
	}
	fixture := fstest.MapFS{"index.html": {Data: []byte("<html></html>")}}
	w := httptest.NewRecorder()
	serveAssets(fixture, map[string]string{"known": "key"}).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatal("signed deployment served an SPA missing its trust marker")
	}
}
