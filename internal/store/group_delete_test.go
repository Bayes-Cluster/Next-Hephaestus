package store

import (
	"database/sql"
	"errors"
	"strings"
	"testing"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

func TestDeleteGroupIgnoresSoftDeletedArtifacts(t *testing.T) {
	ctx := t.Context()
	db := groupStore(t)
	if _, err := db.CreateGroup(ctx, api.CreateGroupRequest{DisplayName: "Lab"}, "admin"); err != nil {
		t.Fatal(err)
	}
	// A soft-deleted artifact keeps its name reserved but no longer holds the group back.
	if _, err := db.db.ExecContext(ctx, "INSERT INTO artifacts (id,tenant_id,owner,name,type,deleted) VALUES ('gone','alice','group/lab','weights','model',TRUE)"); err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteGroup(ctx, "lab", "admin", func() error { return nil }); err != nil {
		t.Fatalf("delete with a soft-deleted artifact = %v", err)
	}
	if _, err := db.GroupByID(ctx, "lab"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("deleted group lookup: %v", err)
	}
}

func TestDeleteGroup(t *testing.T) {
	ctx := t.Context()
	db := groupStore(t)
	group, err := db.CreateGroup(ctx, api.CreateGroupRequest{DisplayName: "Delete Me"}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	check := func() error { return nil }
	if err := db.DeleteGroup(ctx, group.ID, "admin", check); err != nil {
		t.Fatal(err)
	}
	if _, err := db.GroupByID(ctx, group.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("deleted group lookup: %v", err)
	}
	if err := db.DeleteGroup(ctx, group.ID, "admin", check); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("second delete: %v", err)
	}
	if err := db.RecordJob(ctx, api.JobRecord{UID: "late", Group: group.ID}); errorCode(err) != "CONFLICT" {
		t.Fatalf("late job history: %v", err)
	}
	replacement, err := db.CreateGroup(ctx, api.CreateGroupRequest{DisplayName: group.DisplayName}, "admin")
	if err != nil || replacement.ID == group.ID {
		t.Fatalf("replacement group: %+v, %v", replacement, err)
	}
}

func TestDeleteGroupBlocked(t *testing.T) {
	for _, tc := range []struct{ reason, setup string }{
		{"members", "INSERT INTO group_members VALUES ('lab','alice','member')"},
		{"zero", "UPDATE groups SET balance_micros=1 WHERE id='lab'"},
		{"zero", "UPDATE groups SET balance_micros=-1 WHERE id='lab'"},
		{"default", "UPDATE tenants SET default_group_id='lab' WHERE id='alice'"},
		{"job history", "INSERT INTO job_history VALUES ('uid','alice','lab',1,TRUE,'{}')"},
		{"ledger", "INSERT INTO ledger_entries VALUES ('entry','lab','alice','grant',1,1,'','','admin',1)"},
		{"owns artifacts", "INSERT INTO artifacts (id,tenant_id,owner,name,type,deleted) VALUES ('artifact','alice','group/lab','weights','model',FALSE)"},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			ctx := t.Context()
			db := groupStore(t)
			if _, err := db.CreateGroup(ctx, api.CreateGroupRequest{DisplayName: "Lab"}, "admin"); err != nil {
				t.Fatal(err)
			}
			if _, err := db.db.ExecContext(ctx, tc.setup); err != nil {
				t.Fatal(err)
			}
			err := db.DeleteGroup(ctx, "lab", "admin", func() error {
				t.Fatal("blocked group reached workload check")
				return nil
			})
			var detail api.Error
			if !errors.As(err, &detail) || detail.Code != "CONFLICT" || !strings.Contains(detail.Message, tc.reason) {
				t.Fatalf("delete error: %v", err)
			}
			if _, err := db.GroupByID(ctx, "lab"); err != nil {
				t.Fatal(err)
			}
			var deletes int
			if err := db.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM audit_logs WHERE action='group.delete'").Scan(&deletes); err != nil || deletes != 0 {
				t.Fatalf("delete audits = %d, %v", deletes, err)
			}
		})
	}
}
