package webui

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"
)

func TestSPA(t *testing.T) {
	h := NewHandler(fstest.MapFS{"index.html": {Data: []byte("<html>console</html>")}, "assets/main.js": {Data: []byte("console.log(1)")}})
	for _, tc := range []struct {
		path string
		code int
		body string
	}{
		{"/workloads/jobs/training?from=bookmark", 200, "<html>console</html>"},
		{"/assets/main.js", 200, "console.log(1)"},
		{"/assets/missing.js", 404, ""},
		{"/api/v1/missing", 404, ""},
		{"/auth/unknown", 404, ""},
		{"/healthz", 404, ""},
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", tc.path, nil))
		if w.Code != tc.code || tc.body != "" && w.Body.String() != tc.body {
			t.Errorf("%s: %d %q", tc.path, w.Code, w.Body)
		}
	}
	w := httptest.NewRecorder()
	NewHandler(nil).ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	if w.Code != 404 {
		t.Fatal(w.Code)
	}
}

func testHandler() http.Handler {
	return NewHandler(fstest.MapFS{
		"index.html":             &fstest.MapFile{Data: []byte("<html>dashboard</html>")},
		"assets/index-abc123.js": &fstest.MapFile{Data: []byte("console.log('dashboard')")},
	})
}

func TestHashedAssetsAreImmutable(t *testing.T) {
	w := httptest.NewRecorder()
	testHandler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/assets/index-abc123.js", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("asset = %d", w.Code)
	}
	if got := w.Header().Get("Cache-Control"); got != "public, max-age=31536000, immutable" {
		t.Fatalf("asset Cache-Control = %q, want the immutable year", got)
	}
}

// A shared cache stores what a client without Accept-Encoding received; without Vary it would
// hand that identity copy to a gzip client for a year.
func TestAssetsVaryAcceptEncoding(t *testing.T) {
	for _, path := range []string{"/assets/index-abc123.js", "/"} {
		w := httptest.NewRecorder()
		testHandler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if got := w.Header().Get("Vary"); got != "Accept-Encoding" {
			t.Fatalf("%s Vary = %q, want Accept-Encoding", path, got)
		}
	}
}

func TestIndexIsRevalidated(t *testing.T) {
	w := httptest.NewRecorder()
	testHandler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("index = %d", w.Code)
	}
	if got := w.Header().Get("Cache-Control"); got != "no-cache" {
		t.Fatalf("index Cache-Control = %q, want no-cache", got)
	}
}

// A range request must stay an unencoded byte slice: the response compressor reads the
// Content-Encoding header and leaves the response alone when a handler set it.
func TestRangeResponseStaysUnencoded(t *testing.T) {
	for _, tc := range []struct{ path, want string }{
		{"/", "<html"},
		{"/assets/index-abc123.js", "conso"},
	} {
		r := httptest.NewRequest(http.MethodGet, tc.path, nil)
		r.Header.Set("Range", "bytes=0-4")
		w := httptest.NewRecorder()
		testHandler().ServeHTTP(w, r)
		if w.Code != http.StatusPartialContent {
			t.Fatalf("range %s = %d, want 206", tc.path, w.Code)
		}
		if got := w.Header().Get("Content-Encoding"); got != "identity" {
			t.Fatalf("range %s Content-Encoding = %q, want identity", tc.path, got)
		}
		if w.Body.String() != tc.want {
			t.Fatalf("range %s body = %q, want exactly %q", tc.path, w.Body.String(), tc.want)
		}
	}
}
