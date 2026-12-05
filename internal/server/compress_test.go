package server

// The compression tests pin the boundaries of the response compressor: JSON bodies gzip, while
// the event stream, a followed log stream and the DevPod app proxy pass through byte for byte.

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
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

// The event stream runs over a real server so the test reads frames as they are written: a
// complete event frame must arrive while the stream is still open, which a buffering
// compressor would prevent.
func TestEventStreamIsNeverCompressed(t *testing.T) {
	db := phase4Store(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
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
	srv := httptest.NewServer(h)
	defer srv.Close()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/v1/events/stream?tail=1", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(&http.Cookie{Name: auth.SessionCookie, Value: token})
	req.Header.Set("Accept-Encoding", "gzip")
	res, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK || res.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("stream = %d %v", res.StatusCode, res.Header)
	}
	if got := res.Header.Get("Content-Encoding"); got != "" {
		t.Fatalf("event stream Content-Encoding = %q, want none", got)
	}
	// The stream stays open after the backlog; a frame must still arrive complete before the
	// deadline, so nothing between the store and the client may hold its bytes back.
	reader := bufio.NewReader(res.Body)
	if frame, err := reader.ReadString('\n'); err != nil || !strings.HasPrefix(frame, "id: ") {
		t.Fatalf("first stream line = %q, %v, want the frame id", frame, err)
	}
	if blank, err := reader.ReadString('\n'); err != nil || blank != "\n" {
		t.Fatalf("frame terminator = %q, %v, want the completed frame", blank, err)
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
	// The source emits one log line and then blocks: the client must read its frame while the
	// source is still held open, which a buffering compressor would prevent.
	release := make(chan struct{})
	logs := logSource(func(_ context.Context, ns, pod string, opts core.PodLogOptions) (io.ReadCloser, error) {
		pr, pw := io.Pipe()
		go func() {
			_, _ = pw.Write([]byte("training\n"))
			<-release
			pw.Close()
		}()
		return pr, nil
	})
	h := New(cfg, v, tenant.New(client, dyn, cfg), k8s.New(client, dyn, cfg), logs, nil)
	srv := httptest.NewServer(h)
	defer srv.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/v1/devpods/studio/logs?tail_lines=7&follow=true", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer alice-token")
	req.Header.Set("Accept-Encoding", "gzip")
	res, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if got := res.Header.Get("Content-Encoding"); got != "" {
		t.Fatalf("followed log stream Content-Encoding = %q, want none", got)
	}
	// Read the complete frame before releasing the source.
	reader := bufio.NewReader(res.Body)
	var frame strings.Builder
	for !strings.Contains(frame.String(), `"line":"training"`) {
		line, err := reader.ReadString('\n')
		frame.WriteString(line)
		if err != nil {
			t.Fatalf("the open source's first frame never arrived: %q, %v", frame.String(), err)
		}
	}
	select {
	case release <- struct{}{}:
	default:
		close(release)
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

// An upstream that announces HTML in an informational response before a ranged final response
// must not latch the compressor: the client reads exactly the bytes the ranges promised.
func TestProxiedAppEarlyHintsAndRangeStayUncompressed(t *testing.T) {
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
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusEarlyHints)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Encoding", "identity")
		w.Header().Set("Content-Length", "5")
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write([]byte("<html"))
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
	// The exchange runs over a real server: an informational response followed by the final one
	// is not something a recording ResponseWriter can represent.
	srv := httptest.NewServer(h)
	defer srv.Close()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/api/v1/devpods/studio/proxy/8888/", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer alice-token")
	req.Header.Set("Range", "bytes=0-4")
	req.Header.Set("Accept-Encoding", "gzip")
	res, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatalf("read the ranged body: %v", err)
	}
	if res.StatusCode != http.StatusPartialContent {
		t.Fatalf("proxied range after early hints = %d, want 206", res.StatusCode)
	}
	if got := res.Header.Get("Content-Encoding"); got != "identity" {
		t.Fatalf("proxied range Content-Encoding = %q, want identity", got)
	}
	if string(body) != "<html" {
		t.Fatalf("proxied range body = %q, want the five requested bytes", body)
	}
}

// The dashboard handler sits behind the compressor in the production router: a ranged read
// must survive it with the identity encoding and exactly the bytes the range promised.
func TestRangedDashboardIsServedUncompressedThroughTheRouter(t *testing.T) {
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Auth.DevStaticTokens = map[string]string{"alice-token": "alice"}
	v, err := auth.NewStaticVerifier(cfg.Auth)
	if err != nil {
		t.Fatal(err)
	}
	dist := fstest.MapFS{
		"index.html":             &fstest.MapFile{Data: []byte("<html>dashboard</html>")},
		"assets/index-abc123.js": &fstest.MapFile{Data: []byte("console.log('dashboard')")},
	}
	h := New(cfg, v, tenant.New(fake.NewSimpleClientset(), dynamicfake.NewSimpleDynamicClient(runtime.NewScheme()), cfg), nil, nil, nil, Options{WebFS: dist})
	for _, tc := range []struct{ path, want string }{
		{"/", "<html"},
		{"/assets/index-abc123.js", "conso"},
	} {
		r := httptest.NewRequest(http.MethodGet, tc.path, nil)
		r.Header.Set("Range", "bytes=0-4")
		r.Header.Set("Accept-Encoding", "gzip")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusPartialContent {
			t.Fatalf("range %s through the router = %d, want 206", tc.path, w.Code)
		}
		if got := w.Header().Get("Content-Encoding"); got != "identity" {
			t.Fatalf("range %s Content-Encoding = %q, want identity", tc.path, got)
		}
		if w.Body.String() != tc.want {
			t.Fatalf("range %s body = %q, want exactly %q", tc.path, w.Body.String(), tc.want)
		}
	}
}
