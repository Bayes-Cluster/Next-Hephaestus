package server

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/auth"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/k8s"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/proxy"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/tenant"
	batch "k8s.io/api/batch/v1"
	core "k8s.io/api/core/v1"
	apie "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation/field"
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
	jobSet := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "jobset.x-k8s.io/v1alpha2", "kind": "JobSet"}}
	jobSet.SetName("alice-job")
	jobSet.SetNamespace("u-alice")
	jobSet.SetUID("alice-job-uid")
	jobSet.SetLabels(map[string]string{"next-hephaestus.io/flavor": "cpu-small", "next-hephaestus.io/group": "lab"})
	child := &batch.Job{ObjectMeta: meta.ObjectMeta{Name: "alice-job-worker-0", Namespace: "u-alice", UID: "alice-child-uid",
		OwnerReferences: []meta.OwnerReference{{APIVersion: "jobset.x-k8s.io/v1alpha2", Kind: "JobSet", Name: "alice-job", UID: "alice-job-uid", Controller: ptr.To(true)}}}}
	client := fake.NewSimpleClientset(
		child,
		&core.Pod{ObjectMeta: meta.ObjectMeta{Name: "alice-pod", UID: "alice-pod-uid", Namespace: "u-alice",
			Labels: map[string]string{"jobset.sigs.k8s.io/jobset-name": "alice-job"},
			OwnerReferences: []meta.OwnerReference{
				{APIVersion: "batch/v1", Kind: "Job", Name: "alice-job-worker-0", UID: "alice-child-uid", Controller: ptr.To(true)},
			}}},
		&core.Pod{ObjectMeta: meta.ObjectMeta{Name: "unrelated", Namespace: "u-alice"}},
	)
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		k8s.JobSets: "JobSetList", tenant.KueueResource(cfg.Tenant.KueueAPIVersion, "workloads"): "WorkloadList",
	}, jobSet)
	reads := 0
	logs := logSource(func(ctx context.Context, ns, pod string, opts core.PodLogOptions) (io.ReadCloser, error) {
		reads++
		if opts.Timestamps {
			wantSince := time.Date(2026, 12, 2, 11, 59, 59, 0, time.UTC)
			if ns != "u-alice" || pod != "alice-pod" || opts.TailLines != nil || opts.Follow ||
				opts.SinceTime == nil || !opts.SinceTime.Time.Equal(wantSince) {
				t.Errorf("unexpected resume options for %s/%s: %+v", ns, pod, opts)
			}
			return io.NopCloser(strings.NewReader("2026-12-02T12:00:00.123456788Z earlier\n" +
				strings.Repeat("2026-12-02T12:00:00.123456789Z training\n", 3))), nil
		}
		if ns != "u-alice" || pod != "alice-pod" || *opts.TailLines != 7 {
			return nil, fmt.Errorf("unexpected log request")
		}
		return io.NopCloser(strings.NewReader("training\n")), nil
	})
	db := phase4Store(t)
	joinGroup(t, db, "alice", "lab")
	joinGroup(t, db, "bob", "other")
	h := New(cfg, v, tenant.New(client, dyn, cfg), k8s.New(client, dyn, cfg), logs, nil, Options{Store: db})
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
		{"GET", "/api/v1/jobs/alice-job/logs?format=records&pod=alice-pod", "bob-token", "NOT_FOUND", 404},
		{"GET", "/api/v1/jobs/alice-job/logs?format=records&pod=unrelated", "alice-token", "NOT_FOUND", 404},
		{"GET", "/api/v1/jobs/alice-job/logs?format=records", "alice-token", "INVALID_ARGUMENT", 400},
		{"GET", "/api/v1/jobs/alice-job/logs?format=records&pod=alice-pod&cursor=invalid", "alice-token", "INVALID_ARGUMENT", 400},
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
	req := httptest.NewRequest(http.MethodGet, "/api/v1/jobs/alice-job/logs?format=records&pod=alice-pod&cursor=2026-12-02T12:00:00.123456789Z%2F2", nil)
	req.Header.Set("Authorization", "Bearer alice-token")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	wantRecords := "data: {\"pod\":\"alice-pod\",\"line\":\"training\",\"cursor\":\"2026-12-02T12:00:00.123456789Z/3\"}\n\nevent: complete\ndata: {}\n\n"
	if w.Code != http.StatusOK || w.Body.String() != wantRecords {
		t.Errorf("resume status %d, body %q", w.Code, w.Body.String())
	}
	if reads != 3 {
		t.Errorf("upstream logs opened %d times", reads)
	}
	req = httptest.NewRequest(http.MethodDelete, "/api/v1/jobs/alice-job", nil)
	req.Header.Set("Authorization", "Bearer alice-token")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusNoContent {
		t.Fatalf("delete status %d, body %q", w.Code, w.Body.String())
	}
	req = httptest.NewRequest(http.MethodGet, "/api/v1/jobs/alice-job", nil)
	req.Header.Set("Authorization", "Bearer alice-token")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "NOT_FOUND") {
		t.Errorf("deleted job status %d, body %q", w.Code, w.Body.String())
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
		k8s.JobSets: "JobSetList", k8s.Workflows: "WorkflowList",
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

func TestPublicErrorPassesAdmissionMessagesThrough(t *testing.T) {
	err := apie.NewInvalid(schema.GroupKind{Group: "jobset.x-k8s.io", Kind: "JobSet"}, "training",
		field.ErrorList{field.TooLongMaxLength(field.NewPath("spec", "name"), strings.Repeat("x", 400), 63)})
	got := publicError(err)
	if got.Code != "INVALID_ARGUMENT" || got.Message != err.Error() || !strings.Contains(got.Message, "may not be more than 63") {
		t.Fatalf("publicError(invalid) = %+v (full error: %v)", got, err)
	}
	long := apie.NewBadRequest(strings.Repeat("x", 400) + " name must start with a lowercase letter")
	capped := publicError(long)
	if capped.Code != "INVALID_ARGUMENT" || len(capped.Message) != 300 || !strings.HasPrefix(long.Error()[:300], capped.Message) {
		t.Fatalf("publicError(long) capped to %d characters", len(capped.Message))
	}
}
