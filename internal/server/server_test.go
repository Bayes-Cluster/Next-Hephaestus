package server

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/auth"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/k8s"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/proxy"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/tenant"
	batch "k8s.io/api/batch/v1"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/utils/ptr"
)

type logSource func(context.Context, string, string, core.PodLogOptions) (io.ReadCloser, error)

func (f logSource) Open(ctx context.Context, ns, pod string, opts core.PodLogOptions) (io.ReadCloser, error) {
	return f(ctx, ns, pod, opts)
}

func TestListImages(t *testing.T) {
	for _, tc := range []struct {
		name   string
		images []config.Image
		token  string
		status int
		body   string
	}{
		{
			name: "configured", token: "alice-token", status: http.StatusOK,
			images: []config.Image{
				{Name: "python", Image: "python:3.12-slim", Description: "Python development", DefaultPorts: []int{8888}},
				{Name: "ubuntu", Image: "ubuntu:24.04"},
			},
			body: `[{"name":"python","image":"python:3.12-slim","description":"Python development","default_ports":[8888]},{"name":"ubuntu","image":"ubuntu:24.04","description":""}]`,
		},
		{name: "empty", token: "alice-token", status: http.StatusOK, body: `[]`},
		{name: "unauthenticated", status: http.StatusUnauthorized, body: `"code":"UNAUTHENTICATED"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := config.Load("../../configs/server.example.yaml")
			if err != nil {
				t.Fatal(err)
			}
			cfg.Datasets = nil
			cfg.Images = tc.images
			cfg.Auth.DevStaticTokens = map[string]string{"alice-token": "alice"}
			v, err := auth.NewStaticVerifier(cfg.Auth)
			if err != nil {
				t.Fatal(err)
			}
			tenants := tenant.New(fake.NewSimpleClientset(), dynamicfake.NewSimpleDynamicClient(runtime.NewScheme()), cfg)
			h := New(cfg, v, tenants, nil, nil, nil)
			req := httptest.NewRequest(http.MethodGet, "/api/v1/images", nil)
			if tc.token != "" {
				req.Header.Set("Authorization", "Bearer "+tc.token)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.body) {
				t.Fatalf("GET /api/v1/images = %d %s, want %d with %s", w.Code, w.Body, tc.status, tc.body)
			}
		})
	}
}

func TestTenantIsolationAndLogs(t *testing.T) {
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Datasets = nil
	cfg.Auth.DevStaticTokens = map[string]string{"alice-token": "alice", "bob-token": "bob"}
	v, err := auth.NewStaticVerifier(cfg.Auth)
	if err != nil {
		t.Fatal(err)
	}
	client := fake.NewSimpleClientset(
		&batch.Job{ObjectMeta: meta.ObjectMeta{Name: "alice-job", Namespace: "u-alice", UID: "alice-job-uid"}},
		&core.Pod{ObjectMeta: meta.ObjectMeta{Name: "alice-pod", Namespace: "u-alice", OwnerReferences: []meta.OwnerReference{
			{APIVersion: "batch/v1", Kind: "Job", Name: "alice-job", UID: "alice-job-uid", Controller: ptr.To(true)},
		}}},
		&core.Pod{ObjectMeta: meta.ObjectMeta{Name: "unrelated", Namespace: "u-alice"}},
	)
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		k8s.PyTorchJobs: "PyTorchJobList", tenant.KueueResource(cfg.Tenant.KueueAPIVersion, "workloads"): "WorkloadList",
	})
	reads := 0
	logs := logSource(func(ctx context.Context, ns, pod string, opts core.PodLogOptions) (io.ReadCloser, error) {
		reads++
		if ns != "u-alice" || pod != "alice-pod" || *opts.TailLines != 7 {
			return nil, fmt.Errorf("unexpected log request")
		}
		return io.NopCloser(strings.NewReader("training\n")), nil
	})
	h := New(cfg, v, tenant.New(client, dyn, cfg), k8s.New(client, dyn, cfg), logs, nil)
	for _, test := range []struct {
		method, path, token, body string
		status                    int
	}{
		{"GET", "/healthz", "", "", 200},
		{"GET", "/api/v1/auth/config", "", "next-hephaestus-cli", 200},
		{"GET", "/api/v1/me", "", "UNAUTHENTICATED", 401},
		{"GET", "/api/v1/me", "invalid", "UNAUTHENTICATED", 401},
		{"GET", "/api/v1/me", "alice-token", "u-alice", 200},
		{"GET", "/api/v1/jobs?namespace=u-alice", "bob-token", "[]", 200},
		{"GET", "/api/v1/jobs/alice-job", "bob-token", "NOT_FOUND", 404},
		{"GET", "/api/v1/jobs/alice-job/metrics", "bob-token", "NOT_FOUND", 404},
		{"GET", "/api/v1/jobs/alice-job/metrics", "alice-token", `"pods":[{"pod":"alice-pod","status":"unavailable"}]`, 200},
		{"DELETE", "/api/v1/jobs/alice-job", "bob-token", "NOT_FOUND", 404},
		{"GET", "/api/v1/jobs/alice-job/logs", "bob-token", "NOT_FOUND", 404},
		{"GET", "/api/v1/jobs/alice-job/logs?pod=unrelated", "alice-token", "NOT_FOUND", 404},
		{"GET", "/api/v1/jobs/alice-job/logs?tail_lines=7", "alice-token", "training\n", 200},
		{"GET", "/api/v1/jobs/alice-job/logs?follow=true&tail_lines=7", "alice-token", `data: {"pod":"alice-pod","line":"training"}`, 200},
		{"DELETE", "/api/v1/jobs/alice-job", "alice-token", "", 204},
		{"GET", "/api/v1/jobs/alice-job", "alice-token", "NOT_FOUND", 404},
	} {
		req := httptest.NewRequest(test.method, test.path, nil)
		if test.token != "" {
			req.Header.Set("Authorization", "Bearer "+test.token)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != test.status || !strings.Contains(w.Body.String(), test.body) {
			t.Errorf("%s %s as %q = %d %s, want %d with %q", test.method, test.path, test.token, w.Code, w.Body, test.status, test.body)
		}
	}
	if reads != 2 {
		t.Errorf("upstream logs opened %d times", reads)
	}
}

var _ proxy.Source = logSource(nil)

func TestVolumeRoutesEnforceTenantIsolationAndQuota(t *testing.T) {
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Datasets = nil
	cfg.Tenant.MaxVolumes = ptr.To(1)
	cfg.Auth.DevStaticTokens = map[string]string{"alice-token": "alice", "bob-token": "bob"}
	verifier, err := auth.NewStaticVerifier(cfg.Auth)
	if err != nil {
		t.Fatal(err)
	}
	client := fake.NewSimpleClientset()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		k8s.PyTorchJobs: "PyTorchJobList", k8s.Workflows: "WorkflowList",
	})
	h := New(cfg, verifier, tenant.New(client, dyn, cfg), k8s.New(client, dyn, cfg), nil, nil)
	for _, tc := range []struct {
		method, path, token, body, want string
		status                          int
	}{
		{"POST", "/volumes", "alice-token", `{"name":"cache","size":"1Gi"}`, `"storage_class":"local-path"`, 201},
		{"POST", "/volumes", "alice-token", `{"name":"second","size":"1Gi"}`, "QUOTA_EXCEEDED", 403},
		{"GET", "/volumes", "alice-token", "", `"name":"cache"`, 200},
		{"GET", "/volumes", "bob-token", "", "[]", 200},
		{"PATCH", "/volumes/cache", "alice-token", `{"size":"2Gi"}`, "does not allow volume expansion", 400},
		{"DELETE", "/volumes/workspace-pvc", "alice-token", "", "NOT_FOUND", 404},
		{"DELETE", "/volumes/cache", "bob-token", "", "NOT_FOUND", 404},
		{"DELETE", "/volumes/cache", "alice-token", "", "", 204},
	} {
		req := httptest.NewRequest(tc.method, "/api/v1"+tc.path, strings.NewReader(tc.body))
		req.Header.Set("Authorization", "Bearer "+tc.token)
		res := httptest.NewRecorder()
		h.ServeHTTP(res, req)
		if res.Code != tc.status || !strings.Contains(res.Body.String(), tc.want) {
			t.Errorf("%s %s as %s = %d %s, want %d with %q", tc.method, tc.path, tc.token, res.Code, res.Body.String(), tc.status, tc.want)
		}
	}
}
