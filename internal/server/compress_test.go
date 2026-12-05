package server

// The compression tests pin the boundaries of the response compressor: JSON bodies gzip, while
// the event stream, a followed log stream and the DevPod app proxy pass through byte for byte.

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/auth"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/k8s"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/tenant"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	apps "k8s.io/api/apps/v1"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
)

func gzipped(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	if got := w.Header().Get("Content-Encoding"); got != "gzip" {
		t.Fatalf("Content-Encoding = %q, want gzip", got)
	}
	reader, err := gzip.NewReader(w.Body)
	if err != nil {
		t.Fatalf("gzip body: %v", err)
	}
	plain, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("gunzip body: %v", err)
	}
	return string(plain)
}

func TestJSONResponsesAreCompressed(t *testing.T) {
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Auth.DevStaticTokens = map[string]string{"alice-token": "alice"}
	v, err := auth.NewStaticVerifier(cfg.Auth)
	if err != nil {
		t.Fatal(err)
	}
	h := New(cfg, v, tenant.New(fake.NewSimpleClientset(), dynamicfake.NewSimpleDynamicClient(runtime.NewScheme()), cfg), nil, nil, nil)
	r := httptest.NewRequest(http.MethodGet, "/api/v1/auth/config", nil)
	r.Header.Set("Accept-Encoding", "gzip")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("auth config = %d: %s", w.Code, w.Body)
	}
	if plain := gzipped(t, w); !strings.Contains(plain, "issuer_url") {
		t.Fatalf("gunzipped body = %q, want the auth config", plain)
	}
	plain := httptest.NewRecorder()
	h.ServeHTTP(plain, httptest.NewRequest(http.MethodGet, "/api/v1/auth/config", nil))
	if got := plain.Header().Get("Content-Encoding"); got != "" {
		t.Fatalf("Content-Encoding without Accept-Encoding = %q, want none", got)
	}
}

func TestEventStreamIsNeverCompressed(t *testing.T) {
	db := phase4Store(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	alice, err := db.UpsertIdentity(ctx, api.UserInfo{Issuer: "issuer", Subject: "alice", Username: "alice"}, true, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.RecordEvent(ctx, alice.ID, "event", api.PlatformEvent{Kind: "job.succeeded", ResourceName: "train", Severity: "info"}); err != nil {
		t.Fatal(err)
	}
	token, err := db.NewSession(ctx, alice.ID, nil, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	h := New(&config.Config{}, nil, nil, nil, nil, nil, Options{Store: db})
	r := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/events/stream?tail=1", nil)
	r.AddCookie(&http.Cookie{Name: auth.SessionCookie, Value: token})
	r.Header.Set("Accept-Encoding", "gzip")
	w := &eventRecorder{httptest.NewRecorder(), cancel}
	h.ServeHTTP(w, r.WithContext(ctx))
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "text/event-stream" {
		t.Fatalf("stream = %d %v", w.Code, w.Header())
	}
	if got := w.Header().Get("Content-Encoding"); got != "" {
		t.Fatalf("event stream Content-Encoding = %q, want none", got)
	}
	if !strings.HasPrefix(w.Body.String(), "id: ") {
		t.Fatalf("event stream body = %q, want a raw event frame", w.Body.String())
	}
}

func TestFollowedLogStreamIsNeverCompressed(t *testing.T) {
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Datasets = nil
	cfg.Auth.DevStaticTokens = map[string]string{"alice-token": "alice"}
	v, err := auth.NewStaticVerifier(cfg.Auth)
	if err != nil {
		t.Fatal(err)
	}
	labels := map[string]string{"next-hephaestus.io/devpod": "studio", "next-hephaestus.io/kind": "devpod", "next-hephaestus.io/managed-by": "next-hephaestus"}
	d := &apps.Deployment{ObjectMeta: meta.ObjectMeta{Name: "studio", Namespace: "u-alice", UID: "deployment", Labels: labels}}
	rs := &apps.ReplicaSet{ObjectMeta: meta.ObjectMeta{Name: "rs", Namespace: d.Namespace, UID: "rs", Labels: labels,
		OwnerReferences: []meta.OwnerReference{*meta.NewControllerRef(d, apps.SchemeGroupVersion.WithKind("Deployment"))}}}
	p := &core.Pod{ObjectMeta: meta.ObjectMeta{Name: "studio-pod", Namespace: d.Namespace, Labels: labels,
		OwnerReferences: []meta.OwnerReference{*meta.NewControllerRef(rs, apps.SchemeGroupVersion.WithKind("ReplicaSet"))}},
		Status: core.PodStatus{Phase: core.PodRunning}}
	client := fake.NewSimpleClientset(d, rs, p)
	dyn := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
	logs := logSource(func(_ context.Context, ns, pod string, opts core.PodLogOptions) (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader("training\n")), nil
	})
	h := New(cfg, v, tenant.New(client, dyn, cfg), k8s.New(client, dyn, cfg), logs, nil)
	r := httptest.NewRequest(http.MethodGet, "/api/v1/devpods/studio/logs?tail_lines=7&follow=true", nil)
	r.Header.Set("Authorization", "Bearer alice-token")
	r.Header.Set("Accept-Encoding", "gzip")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if got := w.Header().Get("Content-Encoding"); got != "" {
		t.Fatalf("followed log stream Content-Encoding = %q, want none", got)
	}
	if !strings.Contains(w.Body.String(), `data: {"pod":"studio-pod","line":"training"}`) {
		t.Fatalf("followed log stream body = %q, want the raw event frame", w.Body.String())
	}
}

func TestProxiedAppIsPassedThroughUncompressed(t *testing.T) {
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Datasets = nil
	cfg.Auth.DevStaticTokens = map[string]string{"alice-token": "alice"}
	v, err := auth.NewStaticVerifier(cfg.Auth)
	if err != nil {
		t.Fatal(err)
	}
	// The app behind the DevPod serves compressible HTML and reports what encoding it sent.
	var shipped string
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(shipped))
	}))
	defer app.Close()
	active := time.Now().UTC().Format(time.RFC3339Nano)
	labels := map[string]string{"next-hephaestus.io/devpod": "studio", "next-hephaestus.io/kind": "devpod", "next-hephaestus.io/managed-by": "next-hephaestus"}
	d := &apps.Deployment{ObjectMeta: meta.ObjectMeta{Name: "studio", Namespace: "u-alice", UID: "deployment",
		Labels:      labels,
		Annotations: map[string]string{"next-hephaestus.io/last-active-at": active}},
		Spec: apps.DeploymentSpec{Template: core.PodTemplateSpec{Spec: core.PodSpec{Containers: []core.Container{{
			Name: "dev", Image: "heph/pytorch", Ports: []core.ContainerPort{{ContainerPort: 8888}},
		}}}}}}
	rs := &apps.ReplicaSet{ObjectMeta: meta.ObjectMeta{Name: "rs", Namespace: d.Namespace, UID: "rs", Labels: labels,
		OwnerReferences: []meta.OwnerReference{*meta.NewControllerRef(d, apps.SchemeGroupVersion.WithKind("Deployment"))}}}
	p := &core.Pod{ObjectMeta: meta.ObjectMeta{Name: "studio-pod", Namespace: d.Namespace, Labels: labels,
		OwnerReferences: []meta.OwnerReference{*meta.NewControllerRef(rs, apps.SchemeGroupVersion.WithKind("ReplicaSet"))}},
		Status: core.PodStatus{Phase: core.PodRunning, Conditions: []core.PodCondition{
			{Type: core.PodReady, Status: core.ConditionTrue},
		}}}
	client := fake.NewSimpleClientset(d, rs, p)
	dyn := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
	backend := interactiveBackend{forward: func(_ context.Context, _, _ string, _ int) (string, error) {
		return strings.TrimPrefix(app.URL, "http://"), nil
	}}
	h := New(cfg, v, tenant.New(client, dyn, cfg), k8s.New(client, dyn, cfg), nil, backend)

	// HTML the app did not encode passes through as identity, not as a compressed body.
	shipped = "<html>streaming app</html>"
	r := httptest.NewRequest(http.MethodGet, "/api/v1/devpods/studio/proxy/8888/", nil)
	r.Header.Set("Authorization", "Bearer alice-token")
	r.Header.Set("Accept-Encoding", "gzip")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("proxied app = %d: %s", w.Code, w.Body)
	}
	if got := w.Header().Get("Content-Encoding"); got != "identity" {
		t.Fatalf("proxied app Content-Encoding = %q, want identity", got)
	}
	if w.Body.String() != "<html>streaming app</html>" {
		t.Fatalf("proxied app body = %q, want the app's bytes", w.Body.String())
	}
	// An encoding the app chose itself is preserved and never re-wrapped.
	shipped = "ignored"
	app.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Encoding", "gzip")
		_, _ = w.Write([]byte("\x1f\x8bapp-gzip-bytes"))
	})
	r = httptest.NewRequest(http.MethodGet, "/api/v1/devpods/studio/proxy/8888/", nil)
	r.Header.Set("Authorization", "Bearer alice-token")
	r.Header.Set("Accept-Encoding", "gzip")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if got := w.Header().Get("Content-Encoding"); got != "gzip" {
		t.Fatalf("proxied app Content-Encoding = %q, want the app's gzip", got)
	}
	if !bytes.Contains(w.Body.Bytes(), []byte("app-gzip-bytes")) {
		t.Fatalf("proxied app body = %q, want the app's own encoded bytes", w.Body.String())
	}
}
