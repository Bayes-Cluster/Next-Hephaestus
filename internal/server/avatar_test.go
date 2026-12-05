package server

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/auth"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/directory"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

func TestAvatarInitValidatesAndLocks(t *testing.T) {
	db := phase4Store(t)
	tenant, err := db.UpsertIdentity(t.Context(), api.UserInfo{Issuer: "issuer", Subject: "1", Username: "alice"}, true, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	session, err := db.NewSession(t.Context(), tenant.ID, nil, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	var uploads atomic.Int32
	gitea := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Sudo") != "alice" {
			t.Error("wrong Gitea user")
		}
		uploads.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer gitea.Close()
	const origin = "http://console.example.com"
	h := New(&config.Config{Web: config.Web{PublicURL: origin}}, nil, nil, nil, nil, nil,
		Options{Store: db, Directory: directory.NewGitea(gitea.URL, "", "fixture")})
	init := func(source, image string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", origin+"/api/v1/me/avatar/init",
			strings.NewReader(fmt.Sprintf(`{"source":%q,"image_png_base64":%q}`, source, image)))
		r.AddCookie(&http.Cookie{Name: auth.SessionCookie, Value: session})
		r.Header.Set("Origin", origin)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	encode := func(width int) []byte {
		t.Helper()
		var pngBytes bytes.Buffer
		if err := png.Encode(&pngBytes, image.NewRGBA(image.Rect(0, 0, width, 1))); err != nil {
			t.Fatal(err)
		}
		return pngBytes.Bytes()
	}
	for _, input := range [][2]string{
		{"invalid", ""},
		{"notionists", ""},
		{"notionists", "%"},
		{"notionists", base64.StdEncoding.EncodeToString([]byte("fake PNG"))},
		{"notionists", base64.StdEncoding.EncodeToString(encode(513))},
		{"notionists", base64.StdEncoding.EncodeToString(encode(1)[:33])},
	} {
		if w := init(input[0], input[1]); w.Code != http.StatusBadRequest {
			t.Fatalf("invalid init = %d %s", w.Code, w.Body)
		}
	}
	if uploads.Load() != 0 {
		t.Fatal("invalid images reached Gitea")
	}
	payload := base64.StdEncoding.EncodeToString(encode(1))
	var requests sync.WaitGroup
	requests.Add(2)
	for range 2 {
		go func() {
			defer requests.Done()
			if w := init("notionists", payload); w.Code != http.StatusOK {
				t.Errorf("init = %d %s", w.Code, w.Body)
			}
		}()
	}
	requests.Wait()
	if w := init("notionists", ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"avatar_gitea_synced":true`) {
		t.Fatalf("idempotent init = %d %s", w.Code, w.Body)
	}
	if w := init("gravatar", ""); w.Code != http.StatusConflict {
		t.Fatalf("changed source = %d %s", w.Code, w.Body)
	}
	if uploads.Load() != 1 {
		t.Fatalf("uploads = %d", uploads.Load())
	}
}
