package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/auth"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"golang.org/x/oauth2"
)

// Under --json a failing command prints its error as an object on stderr, carrying the api
// code the server answered with; reportError returns the same exit status the plain path
// uses. The credentials file keeps the client off the HEPH_TOKEN HTTPS-only branch.
func TestJSONErrorOutput(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("HEPH_TOKEN", "")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte(`{"error":{"code":"INVALID_ARGUMENT","message":"invalid resource name"}}`))
	}))
	defer server.Close()
	saved := auth.Credentials{
		Server: server.URL, Issuer: "https://issuer.example.com", ClientID: "heph",
		IDToken: "fixture", IDExpiry: time.Now().Add(time.Hour),
		Token: oauth2Token("fixture", time.Now().Add(time.Hour)),
	}
	path, err := auth.CredentialsPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := saved.Save(path); err != nil {
		t.Fatal(err)
	}

	root := newRoot()
	var stdout, stderr bytes.Buffer
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	root.SetArgs([]string{"--json", "--server", server.URL, "get", "demo"})
	err = root.ExecuteContext(t.Context())
	if err == nil {
		t.Fatal("expected the stub's refusal")
	}
	if code := reportError(root, err); code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	var printed struct {
		Error api.Error `json:"error"`
	}
	if err := json.Unmarshal(stderr.Bytes(), &printed); err != nil {
		t.Fatalf("stderr = %q: %v", stderr.String(), err)
	}
	if printed.Error.Code != "INVALID_ARGUMENT" || printed.Error.Message != "invalid resource name" {
		t.Fatalf("error object = %+v", printed.Error)
	}
	if stdout.Len() != 0 {
		t.Fatalf("stdout = %q, want empty", stdout.String())
	}
}

func oauth2Token(access string, expiry time.Time) *oauth2.Token {
	return &oauth2.Token{AccessToken: access, Expiry: expiry}
}
