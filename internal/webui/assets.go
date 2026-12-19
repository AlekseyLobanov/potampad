package webui

import (
	"io/fs"
	"net/http"
	"strings"
)

// Handler serves embedded frontend assets and SPA paths. Missing assets are not SPA routes.
func Handler() http.Handler {
	dist, err := fs.Sub(assets, assetDir)
	if err != nil {
		panic(err)
	}
	files := http.FileServer(http.FS(dist))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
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
