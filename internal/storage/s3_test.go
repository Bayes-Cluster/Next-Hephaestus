package storage

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
)

func TestShallowListing(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			return
		}
		if r.URL.Query().Get("delimiter") != "/" {
			t.Error("missing S3 delimiter")
		}
		fmt.Fprint(w, "<ListBucketResult><CommonPrefixes><Prefix>tenants/1/sub/</Prefix></CommonPrefixes></ListBucketResult>")
	}))
	defer server.Close()
	s, err := New(config.ObjectStorage{Enabled: true, Endpoint: server.URL, PublicEndpoint: server.URL, Bucket: "hephaestus", AccessKey: "test", SecretKey: "test"})
	if err != nil {
		t.Fatal(err)
	}
	out, err := s.ListShallow(context.Background(), "1", "")
	if err != nil || len(out.Prefixes) != 1 || out.Prefixes[0] != "sub/" || len(out.Objects) != 0 {
		t.Fatalf("got %+v, %v", out, err)
	}
}

func TestTenantIsolation(t *testing.T) {
	ctx := context.Background()
	backend := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Has("X-Amz-Signature") {
			if !validTestSignature(r) {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.Method == http.MethodHead {
			return
		}
		prefix := r.URL.Query().Get("prefix")
		switch {
		case r.Method == http.MethodGet && prefix == "tenants/1/":
			fmt.Fprint(w, "<ListBucketResult><Contents><Key>tenants/1/file</Key><Size>2</Size></Contents><Contents><Key>tenants/10/private</Key><Size>3</Size></Contents></ListBucketResult>")
		case r.Method == http.MethodGet && prefix == "tenants/10/":
			fmt.Fprint(w, "<ListBucketResult><Contents><Key>tenants/10/private</Key><Size>3</Size></Contents></ListBucketResult>")
		case r.Method == http.MethodDelete && r.URL.Path == "/hephaestus/tenants/1/file":
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected S3 operation %s %s", r.Method, r.URL.Path)
			http.Error(w, "outside scope", http.StatusForbidden)
		}
	})
	mock := httptest.NewServer(backend)
	defer mock.Close()
	s3, err := New(config.ObjectStorage{Enabled: true, Endpoint: mock.URL, PublicEndpoint: "https://s3.example.test", Bucket: "hephaestus", AccessKey: "test-key", SecretKey: "test-secret"})
	if err != nil {
		t.Fatal(err)
	}
	for _, tenant := range []struct{ id, file string }{{"1", "file"}, {"10", "private"}} {
		list, err := s3.List(ctx, tenant.id, "", false)
		if err != nil || len(list.Objects) != 1 || list.Objects[0].Path != tenant.file {
			t.Fatalf("tenant %s list = %+v, %v", tenant.id, list, err)
		}
	}
	for _, method := range []string{http.MethodGet, http.MethodPut} {
		presigned, err := s3.Presign(ctx, "1", "file", method, false)
		if err != nil {
			t.Fatal(err)
		}
		u, err := url.Parse(presigned.URL)
		if err != nil || u.Host != "s3.example.test" || u.Path != "/hephaestus/tenants/1/file" ||
			u.Query().Get("X-Amz-SignedHeaders") != "host" || u.Query().Get("X-Amz-Signature") == "" {
			t.Fatalf("invalid %s presign: %v", method, u)
		}
		mutations := []struct {
			host, path string
			status     int
		}{
			{u.Host, u.Path, http.StatusOK},
			{"internal.example.test", u.Path, http.StatusForbidden},
			{u.Host, "/hephaestus/tenants/10/private", http.StatusForbidden},
		}
		for _, mutation := range mutations {
			candidate := *u
			candidate.Host, candidate.Path = mutation.host, mutation.path
			request := httptest.NewRequest(method, candidate.String(), nil)
			response := httptest.NewRecorder()
			backend.ServeHTTP(response, request)
			if response.Code != mutation.status {
				t.Fatalf("%s signature for %s%s: got %d, want %d", method, candidate.Host, candidate.Path, response.Code, mutation.status)
			}
		}
	}
	for _, escape := range []string{"../10/private", "/tenants/10/private", "tenants/10/private", "dir/../../10/private", "dir/%2e%2e/private", "a\x00b"} {
		if _, err := s3.List(ctx, "1", escape, false); err == nil {
			t.Fatalf("allowed list of %q", escape)
		}
		for _, method := range []string{http.MethodGet, http.MethodPut} {
			if _, err := s3.Presign(ctx, "1", escape, method, false); err == nil {
				t.Fatalf("allowed %s of %q", method, escape)
			}
		}
		if err := s3.Delete(ctx, "1", escape, true); err == nil {
			t.Fatalf("allowed deletion of %q", escape)
		}
	}
	if err := s3.Delete(ctx, "1", "file", false); err != nil {
		t.Fatal(err)
	}
	if _, err := s3.List(ctx, "", "", false); err == nil || !strings.Contains(err.Error(), "tenant") {
		t.Fatalf("missing tenant ID: %v", err)
	}
}

func validTestSignature(r *http.Request) bool {
	q := r.URL.Query()
	signature := q.Get("X-Amz-Signature")
	timestamp := q.Get("X-Amz-Date")
	if len(timestamp) != len("20060102T150405Z") || q.Get("X-Amz-SignedHeaders") != "host" {
		return false
	}
	scope := timestamp[:8] + "/us-east-1/s3/aws4_request"
	if q.Get("X-Amz-Credential") != "test-key/"+scope {
		return false
	}
	q.Del("X-Amz-Signature")
	canonical := strings.Join([]string{r.Method, r.URL.EscapedPath(), q.Encode(), "host:" + r.Host + "\n", "host", "UNSIGNED-PAYLOAD"}, "\n")
	digest := sha256.Sum256([]byte(canonical))
	input := "AWS4-HMAC-SHA256\n" + timestamp + "\n" + scope + "\n" + hex.EncodeToString(digest[:])
	key := []byte("AWS4test-secret")
	for _, part := range []string{timestamp[:8], "us-east-1", "s3", "aws4_request", input} {
		mac := hmac.New(sha256.New, key)
		mac.Write([]byte(part))
		key = mac.Sum(nil)
	}
	return hmac.Equal([]byte(signature), []byte(hex.EncodeToString(key)))
}
