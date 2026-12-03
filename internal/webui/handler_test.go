package webui

import (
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
