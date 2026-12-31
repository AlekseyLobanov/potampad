package webui

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// Handler serves embedded frontend assets and SPA paths. Missing assets are not SPA routes.
func Handler(keys ...map[string]string) http.Handler {
	dist, err := fs.Sub(assets, assetDir)
	if err != nil {
		panic(err)
	}
	return serveAssets(dist, keys...)
}

var versionedRuntime = regexp.MustCompile(`^/runtime/[\w.-]+-[a-f0-9]{16}(?:\.[\w]+)?$`)

func serveAssets(dist fs.FS, keys ...map[string]string) http.Handler {
	files := http.FileServer(http.FS(dist))
	registry := NewRuntimeRegistry(dist)
	keyJSON := []byte("{}")
	if len(keys) > 0 && keys[0] != nil {
		keyJSON, _ = json.Marshal(keys[0])
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if r.URL.Path == "/history-viewer.html" {
			serveViewerHTML(w, r, dist, "history-viewer.html", keyJSON, true)
			return
		}
		if serveRuntimeManifest(w, r, registry) {
			return
		}
		cache, allowed := runtimeCachePolicy(r.URL.Path, registry)
		if !allowed {
			http.NotFound(w, r)
			return
		}
		if cache != "" {
			w.Header().Set("Cache-Control", cache)
			if cache == immutableRuntimeCache && strings.HasSuffix(r.URL.Path, ".wasm") {
				w.Header().Set("Content-Type", "application/wasm")
			}
		}

		historyView := strings.TrimSuffix(r.URL.Path, "/") == historyViewerPath
		groupReview := strings.HasPrefix(r.URL.Path, "/group-review/") || strings.HasPrefix(r.URL.Path, "/admin/groups/")
		if r.URL.Path == "/" || r.URL.Path == "/admin" || historyView ||
			strings.HasPrefix(r.URL.Path, "/r/") || strings.HasPrefix(r.URL.Path, "/room/") || groupReview {
			w.Header().Set("Cache-Control", "no-store")
			if groupReview || historyView {
				w.Header().Set("Referrer-Policy", "no-referrer")
			}
			serveViewerHTML(w, r, dist, "index.html", keyJSON, historyView)
			return
		}
		files.ServeHTTP(w, r)
	})
}

const (
	historyViewerPath      = "/history"
	historyKeysOpen        = `<script id="potampad-history-keys" type="application/json">`
	historyKeysClose       = `</script>`
	historyKeysPlaceholder = historyKeysOpen + `{}` + historyKeysClose
)

func serveViewerHTML(w http.ResponseWriter, r *http.Request, dist fs.FS, name string, keyJSON []byte, requireMarker bool) {
	w.Header().Set("Cache-Control", "no-store")
	// The build supplies the same fixed placeholder in both viewer entry points.
	raw, err := fs.ReadFile(dist, name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if injected := injectViewerKeys(raw, keyJSON); injected != nil {
		raw = injected
	} else if requireMarker || len(keyJSON) > len("{}") {
		http.Error(w, "history viewer assets unavailable", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if name == "history-viewer.html" {
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Disposition", `attachment; filename="potampad-history-viewer.html"`)
	}
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(raw))
}

// Permit only insignificant whitespace around the empty build-time placeholder.
func injectViewerKeys(raw, keyJSON []byte) []byte {
	if bytes.Count(raw, []byte(historyKeysOpen)) != 1 {
		return nil
	}
	start := bytes.Index(raw, []byte(historyKeysOpen)) + len(historyKeysOpen)
	end := bytes.Index(raw[start:], []byte(historyKeysClose))
	if end < 0 || !bytes.Equal(bytes.Trim(raw[start:start+end], " \t\r\n"), []byte("{}")) {
		return nil
	}
	result := make([]byte, 0, len(raw)-end+len(keyJSON))
	result = append(result, raw[:start]...)
	result = append(result, keyJSON...)
	return append(result, raw[start+end:]...)
}

func serveRuntimeManifest(w http.ResponseWriter, r *http.Request, registry *RuntimeRegistry) bool {
	manifestPath, ok := strings.CutPrefix(r.URL.Path, "/runtime/manifests/")
	if !ok {
		return false
	}
	digest := strings.TrimSuffix(manifestPath, ".json")
	_, raw, ok := registry.Lookup(digest, true)
	if !ok || r.URL.Path != "/runtime/manifests/"+digest+".json" {
		http.NotFound(w, r)
		return true
	}
	w.Header().Set("Cache-Control", immutableRuntimeCache)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodGet {
		_, _ = w.Write(raw)
	}
	return true
}

const immutableRuntimeCache = "public, max-age=31536000, immutable"

var versionedRuntimeLicense = regexp.MustCompile(`^(?:(?:Pyodide|CPython|Emscripten)-[a-f0-9]{16}\.txt|LICENSE-[a-f0-9]{16})$`)

func runtimeCachePolicy(path string, registry *RuntimeRegistry) (string, bool) {
	relative, runtime := strings.CutPrefix(path, "/runtime/")
	if !runtime {
		return "", true
	}
	if !fs.ValidPath(relative) {
		return "", false
	}
	switch relative {
	case "manifest.json", "python-base.json", "python-numpy.json", "python-ml.json":
		return "no-store", true
	}
	if strings.HasPrefix(relative, "licenses/") || versionedRuntimeLicense.MatchString(relative) {
		return "no-store", true
	}
	if registry.KnownAsset(path) {
		return immutableRuntimeCache, true
	}
	return "", false
}
