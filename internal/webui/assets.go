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
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if r.URL.Path == "/runtime/manifest.json" {
			w.Header().Set("Cache-Control", "no-store")
		} else if versionedRuntime.MatchString(r.URL.Path) {
			if _, err := fs.Stat(dist, strings.TrimPrefix(r.URL.Path, "/")); err == nil {
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
				if strings.HasSuffix(r.URL.Path, ".wasm") {
					w.Header().Set("Content-Type", "application/wasm")
				}
			}
		}
		if r.URL.Path == "/" || r.URL.Path == "/admin" ||
			strings.HasPrefix(r.URL.Path, "/r/") || strings.HasPrefix(r.URL.Path, "/room/") {
			w.Header().Set("Cache-Control", "no-store")
			http.ServeFileFS(w, r, dist, "index.html")
			return
		}
		files.ServeHTTP(w, r)
	})
}
