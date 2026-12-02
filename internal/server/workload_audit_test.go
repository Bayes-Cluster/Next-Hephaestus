package server

import (
	"net/http"
	"testing"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

func TestWorkflowTerminationAudit(t *testing.T) {
	db := phase4Store(t)
	s := server{db: db}
	s.auditWorkload(t.Context(), api.UserInfo{Username: "alice", Namespace: "u-alice"}, http.MethodPost, "workflows/pipe/terminate")
	entries, total, err := db.AuditPage(t.Context(), 10, 0, "")
	if err != nil || total != 1 || len(entries) != 1 {
		t.Fatalf("audit entries = %v, total = %d, error = %v", entries, total, err)
	}
	if entry := entries[0]; entry.Action != "workload.terminate" || entry.Target != "u-alice/workflows/pipe/terminate" {
		t.Fatalf("unexpected audit entry: %+v", entry)
	}
}
