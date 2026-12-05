package directory

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestGiteaSetAvatar(t *testing.T) {
	const fixture = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+jG1sAAAAASUVORK5CYII="
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/api/v1/user/avatar" ||
			r.Header.Get("Authorization") != "token fixture" || r.Header.Get("Sudo") != "alice" ||
			r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("incorrect avatar request: %s %s", r.Method, r.URL.Path)
		}
		var body map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["image"] != fixture {
			t.Errorf("incorrect avatar body: %v, %v", body, err)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer endpoint.Close()
	png, err := base64.StdEncoding.DecodeString(fixture)
	if err != nil {
		t.Fatal(err)
	}
	if err := NewGitea(endpoint.URL, "", "fixture").SetAvatar(t.Context(), "alice", png); err != nil {
		t.Fatal(err)
	}
}

func TestGiteaAuthSourcesURLPrefersPublicOrigin(t *testing.T) {
	if got := NewGitea("http://gitea.in-cluster.svc.cluster.local:3000", "https://gitea.example.com", "fixture").AuthSourcesURL(); got != "https://gitea.example.com/admin/auths" {
		t.Fatalf("public origin = %q", got)
	}
	if got := NewGitea("http://gitea.in-cluster.svc.cluster.local:3000", "", "fixture").AuthSourcesURL(); got != "http://gitea.in-cluster.svc.cluster.local:3000/admin/auths" {
		t.Fatalf("fallback base = %q", got)
	}
}

func TestGiteaLocalAndSSO(t *testing.T) {
	requests := make(chan string, 12)
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests <- r.Method + " " + r.URL.Path
		if r.Header.Get("Authorization") != "token fixture" {
			t.Error("missing admin authentication")
			w.WriteHeader(401)
			return
		}
		switch r.Method {
		case "GET":
			users := []User{}
			if r.URL.Query().Get("page") == "1" {
				users = append(users, User{Username: "local", ID: 1}, User{Username: "sso", ID: 2, SourceID: 7})
			}
			_ = json.NewEncoder(w).Encode(users)
		case "POST":
			var user CreateUser
			if err := json.NewDecoder(r.Body).Decode(&user); err != nil || user.Username != "new-user" || user.Password == "" {
				t.Error("invalid create body")
			}
			w.WriteHeader(201)
			_ = json.NewEncoder(w).Encode(User{Username: user.Username, ID: 3})
		case "DELETE":
			if r.URL.Path != "/api/v1/admin/users/local" {
				t.Error("unexpected user deletion")
			}
			w.WriteHeader(204)
		}
	}))
	defer endpoint.Close()
	g := NewGitea(endpoint.URL, "", "fixture")
	user, err := g.Create(t.Context(), CreateUser{Username: "new-user", Password: "fixture"})
	if err != nil || user.ID != 3 {
		t.Fatal(user, err)
	}
	if err := g.Delete(t.Context(), "sso"); !errors.Is(err, ErrExternalUser) {
		t.Fatalf("delete SSO: %v", err)
	}
	if err := g.Delete(t.Context(), "local"); err != nil {
		t.Fatal(err)
	}
	if len(requests) != 6 {
		t.Fatalf("directory calls: %d", len(requests))
	}
}
