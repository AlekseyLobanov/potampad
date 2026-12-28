package webui

import (
	"io/fs"
	"net/http"
	"regexp"
	"strings"
)

// Handler serves embedded frontend assets and SPA paths. Missing assets are not SPA routes.
func Handler() http.Handler {
	dist, err := fs.Sub(assets, assetDir)
	if err != nil {
		panic(err)
	}
	return serveAssets(dist)
}

var versionedRuntime = regexp.MustCompile(`^/runtime/[\w.-]+-[a-f0-9]{16}(?:\.[\w]+)?$`)

func serveAssets(dist fs.FS) http.Handler {
	files := http.FileServer(http.FS(dist))
	registry := NewRuntimeRegistry(dist)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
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

		groupReview := strings.HasPrefix(r.URL.Path, "/group-review/") || strings.HasPrefix(r.URL.Path, "/admin/groups/")
		if r.URL.Path == "/" || r.URL.Path == "/admin" ||
			strings.HasPrefix(r.URL.Path, "/r/") || strings.HasPrefix(r.URL.Path, "/room/") || groupReview {
			w.Header().Set("Cache-Control", "no-store")
			if groupReview {
				w.Header().Set("Referrer-Policy", "no-referrer")
			}
			http.ServeFileFS(w, r, dist, "index.html")
			return
		}
		files.ServeHTTP(w, r)
	})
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
