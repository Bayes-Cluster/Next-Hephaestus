package storage

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestUnpackArchiveObject(t *testing.T) {
	data := build(t, "zip", []member{{name: "model", body: "weights"}})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-Match") == "" {
			t.Errorf("missing identity precondition")
		}
		w.Header().Set("ETag", `"original"`)
		_, _ = w.Write(data)
	}))
	defer server.Close()
	for _, tc := range []struct {
		name, etag string
		size       int64
	}{
		{"success", "original", int64(len(data))},
		{"changed-size", "original", int64(len(data)) + 1},
		{"changed-object", "different", int64(len(data))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target := filepath.Join(t.TempDir(), "v1")
			spec, err := json.Marshal(ArchiveRead{URL: server.URL, ETag: tc.etag, Size: tc.size, Deadline: time.Now().Add(time.Minute), Publication: "attempt"})
			if err != nil {
				t.Fatal(err)
			}
			err = UnpackArchiveObject(t.Context(), string(spec), target)
			if tc.name != "success" {
				if err == nil {
					t.Fatal("changed object was accepted")
				}
				if _, err := os.Stat(target); !os.IsNotExist(err) {
					t.Fatalf("target was exposed: %v", err)
				}
				return
			}
			body, readErr := os.ReadFile(filepath.Join(target, "model"))
			if err != nil || readErr != nil || string(body) != "weights" {
				t.Fatalf("unpack: %v, read: %v, file: %q", err, readErr, body)
			}
			if published, err := ArchivePublished(t.Context(), target, "attempt"); err != nil || !published {
				t.Fatalf("publication after helper exit: %v, %v", published, err)
			}
		})
	}
}
