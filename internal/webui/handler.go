package webui

import (
	"bytes"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"time"
)

func NewHandler(distFS fs.FS) http.Handler {
	if distFS == nil {
		return http.NotFoundHandler()
	}
	files := http.FileServerFS(distFS)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, prefix := range []string{"/api", "/auth", "/healthz"} {
			if r.URL.Path == prefix || strings.HasPrefix(r.URL.Path, prefix+"/") {
				http.NotFound(w, r)
				return
			}
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.NotFound(w, r)
			return
		}
		// Every asset and the index are served compressed or plain depending on the request, and
		// the assets are cached for a year: a shared cache must know the encoding varied.
		w.Header().Set("Vary", "Accept-Encoding")
		// A range request must stay an unencoded byte slice: announcing identity keeps the
		// response compressor from wrapping a 206 body.
		if r.Header.Get("Range") != "" {
			w.Header().Set("Content-Encoding", "identity")
		}
		name := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if name != "" && name != "index.html" {
			if info, err := fs.Stat(distFS, name); err == nil && info.Mode().IsRegular() {
				if strings.HasPrefix(name, "assets/") {
					// The asset names carry their content hash, so they never change underneath
					// a cached copy.
					w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
				}
				files.ServeHTTP(w, r)
				return
			}
			if strings.HasPrefix(name, "assets/") {
				http.NotFound(w, r)
				return
			}
		}
		index, err := fs.ReadFile(distFS, "index.html")
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		http.ServeContent(w, r, "index.html", time.Time{}, bytes.NewReader(index))
	})
}
