package k8s

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/store"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	restfake "k8s.io/client-go/rest/fake"
)

func TestJobLogCaptureRetriesOnlyMissingContainers(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, "sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	calls := map[string]int{}
	replaced := false
	replaceOnRead := false
	expired := false
	client, err := kubernetes.NewForConfigAndClient(&rest.Config{Host: "http://kubernetes.test"}, restfake.CreateHTTPClient(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		if !strings.HasSuffix(r.URL.Path, "/log") {
			w.Header().Set("Content-Type", "application/json")
			uid := "pod-uid"
			if replaced {
				uid = "replacement"
			}
			stamp := ""
			if expired {
				stamp = `,"deletionTimestamp":"` + time.Now().Add(-3*time.Minute).UTC().Format(time.RFC3339) + `"`
			}
			_, _ = w.Write([]byte(`{"metadata":{"name":"pod","uid":"` + uid + `"` + stamp + `}}`))
			return w.Result(), nil
		}
		container := r.URL.Query().Get("container")
		if r.URL.Query().Get("previous") == "true" {
			calls["previous"]++
			if calls["previous"] == 1 || expired {
				http.Error(w, "previous container logs missing", 400)
				return w.Result(), nil
			}
			_, _ = w.Write([]byte("recovered previous logs"))
			return w.Result(), nil
		}
		if replaceOnRead {
			replaced = true
		}
		calls[container]++
		if container == "main" && (calls[container] == 1 || expired) {
			http.Error(w, "temporary error", 500)
			return w.Result(), nil
		}
		_, _ = w.Write([]byte(strings.Repeat("x", store.JobLogBytes) + "tail"))
		return w.Result(), nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	m := dependencies{client: client, historyStore: db}
	terminated := core.ContainerState{Terminated: &core.ContainerStateTerminated{Reason: "OOMKilled"}}
	pod := &core.Pod{ObjectMeta: meta.ObjectMeta{Name: "pod", Namespace: "ns", UID: "pod-uid", Labels: map[string]string{kindLabel: api.KindJob}},
		Status: core.PodStatus{InitContainerStatuses: []core.ContainerStatus{{Name: "init", State: terminated}}, ContainerStatuses: []core.ContainerStatus{{Name: "main", State: terminated, LastTerminationState: terminated}}}}
	owner := &meta.OwnerReference{Kind: "Job", UID: "job"}
	if err := m.archiveJobPod(ctx, pod, owner); err == nil {
		t.Fatal("expected log fetch failure")
	}
	if err := m.archiveJobPod(ctx, pod, owner); err != nil {
		t.Fatal(err)
	}
	logs, err := db.JobLogs(ctx, "job", "pod")
	if err != nil || len(logs) != 3 || calls["init"] != 1 || calls["main"] != 2 {
		t.Fatalf("snapshots=%d calls=%v err=%v", len(logs), calls, err)
	}
	for _, log := range logs {
		if log.Previous {
			if string(log.Data) != "recovered previous logs" || calls["previous"] != 2 {
				t.Fatalf("previous logs did not recover: %+v", log)
			}
			continue
		}
		if len(log.Data) != store.JobLogBytes || !strings.HasSuffix(string(log.Data), "tail") || log.Reason != "OOMKilled" {
			t.Fatalf("invalid snapshot for %s", log.Container)
		}
	}
	replaceOnRead = true
	owner.UID = "another-job"
	if err := m.archiveJobPod(ctx, pod, owner); err != nil {
		t.Fatal(err)
	}
	logs, err = db.JobLogs(ctx, "another-job", "")
	if err != nil || len(logs) != 0 {
		t.Fatalf("replacement logs were archived: %d, %v", len(logs), err)
	}
	replaced, replaceOnRead, expired = false, false, true
	if err := m.archiveJobPod(ctx, pod, owner); err != nil {
		t.Fatalf("expired log retries blocked cleanup: %v", err)
	}
	logs, err = db.JobLogs(ctx, "another-job", "")
	if err != nil || len(logs) != 3 || !strings.Contains(logs[1].Reason, "logs unavailable") || !strings.Contains(logs[2].Reason, "logs unavailable") {
		t.Fatalf("missing expired failure diagnostics: %d, %v", len(logs), err)
	}
}
