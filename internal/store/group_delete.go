package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

// DeleteGroup removes an unreferenced group and audits the deletion in the same transaction.
// checkWorkloads probes Kubernetes under the group lock and must not query the store.
func (s *Store) DeleteGroup(ctx context.Context, id, actor string, checkWorkloads func() error) error {
	return s.WithGroupSubmissionLock(ctx, id, func(ctx context.Context) error {
		return s.transaction(ctx, func(tx *sql.Tx) error {
			query := "SELECT balance_micros FROM groups WHERE id=?"
			if s.postgres {
				query += " FOR UPDATE"
			}
			var balance int64
			if err := tx.QueryRowContext(ctx, s.bind(query), id).Scan(&balance); err != nil {
				return err
			}
			if balance != 0 {
				return api.Error{Code: "CONFLICT", Message: "group balance must be zero"}
			}
			for _, ref := range []struct{ from, reason string }{
				{"group_members WHERE group_id=?", "group still has members"},
				{"tenants WHERE default_group_id=?", "group is a tenant's default group"},
				{"usage_buckets WHERE group_id=?", "group has usage history"},
				{"ledger_entries WHERE group_id=?", "group has ledger entries"},
				{"billing_orders WHERE group_id=?", "group has billing orders"},
				{"job_history WHERE group_id=?", "group has job history"},
				{"artifact_imports WHERE group_id=?", "group has artifact imports"},
				{"artifact_uploads WHERE group_id=?", "group has artifact uploads"},
				{"artifacts WHERE owner='group/' || ? AND NOT deleted", "group owns artifacts"},
			} {
				var exists bool
				query := "SELECT EXISTS (SELECT 1 FROM " + ref.from + ")"
				if err := tx.QueryRowContext(ctx, s.bind(query), id).Scan(&exists); err != nil {
					return err
				}
				if exists {
					return api.Error{Code: "CONFLICT", Message: ref.reason}
				}
			}
			if err := checkWorkloads(); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, s.bind("DELETE FROM groups WHERE id=?"), id); err != nil {
				return err
			}
			// The ID is retired, so a new group never takes it again.
			if _, err := tx.ExecContext(ctx, s.bind("INSERT INTO retired_group_ids (group_id,retired_at) VALUES (?,?) ON CONFLICT DO NOTHING"), id, time.Now().Unix()); err != nil {
				return err
			}
			return s.audit(ctx, tx, actor, "group.delete", id, "{}")
		})
	})
}

func (s *Store) groupIDRetired(ctx context.Context, tx *sql.Tx, id string) (bool, error) {
	var retired bool
	err := tx.QueryRowContext(ctx, s.bind("SELECT EXISTS (SELECT 1 FROM retired_group_ids WHERE group_id=?)"), id).Scan(&retired)
	return retired, err
}

// guardGroupReference serializes writers without a group FK against deletion.
// Some historical records have no current group. A retired ID rejects new references.
func (s *Store) guardGroupReference(ctx context.Context, tx *sql.Tx, id string) error {
	if id == "" {
		return nil
	}
	query := "SELECT id FROM groups WHERE id=?"
	if s.postgres {
		query += " FOR KEY SHARE"
	}
	var group string
	err := tx.QueryRowContext(ctx, s.bind(query), id).Scan(&group)
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	deleted, err := s.groupIDRetired(ctx, tx, id)
	if err == nil && deleted {
		return api.Error{Code: "CONFLICT", Message: "group was deleted"}
	}
	return err
}
