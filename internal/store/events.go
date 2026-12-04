package store

import (
	"context"
	"database/sql"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"github.com/google/uuid"
)

func (s *Store) RecordEvent(ctx context.Context, tenantID, key string, event api.PlatformEvent) error {
	return s.transaction(ctx, func(tx *sql.Tx) error {
		return s.recordEvent(ctx, tx, tenantID, key, event)
	})
}

func (s *Store) recordEvent(ctx context.Context, tx *sql.Tx, tenantID, key string, event api.PlatformEvent) error {
	if s.postgres {
		// Serialize cursor allocation through commit so polling cannot skip a late commit.
		if _, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(703046423)"); err != nil {
			return err
		}
	}
	if event.CreatedAt.IsZero() {
		event.CreatedAt = time.Now()
	}
	if len(event.Metadata) == 0 {
		event.Metadata = []byte("{}")
	}
	result, err := tx.ExecContext(ctx, s.bind(`INSERT INTO platform_events
		(event_key,tenant_id,kind,resource_kind,resource_name,severity,title,message,metadata_json,created_at)
		VALUES (?,?,?,?,?,?,?,?,?,?) ON CONFLICT (event_key) DO NOTHING`),
		key, tenantID, event.Kind, event.ResourceKind, event.ResourceName, event.Severity, event.Title, event.Message, string(event.Metadata), event.CreatedAt.Unix())
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil || n == 0 {
		return err
	}
	if s.postgres {
		_, err = tx.ExecContext(ctx, "SELECT pg_notify('heph_platform_events', $1)", tenantID)
		return err
	}
	s.events.queue(tx, tenantID)
	return nil
}

func (s *Store) LatestEventID(ctx context.Context, tenantID string) (int64, error) {
	var id int64
	err := s.db.QueryRowContext(ctx, s.bind("SELECT COALESCE(MAX(id), 0) FROM platform_events WHERE tenant_id=?"), tenantID).Scan(&id)
	return id, err
}

func (s *Store) Events(ctx context.Context, tenantID string, after int64, limit int) ([]api.PlatformEvent, error) {
	rows, err := s.db.QueryContext(ctx, s.bind(`SELECT id,kind,resource_kind,resource_name,severity,title,message,metadata_json,created_at
		FROM platform_events WHERE tenant_id=? AND id>? ORDER BY id LIMIT ?`), tenantID, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	events := []api.PlatformEvent{}
	for rows.Next() {
		var event api.PlatformEvent
		var metadata string
		var created int64
		if err := rows.Scan(&event.ID, &event.Kind, &event.ResourceKind, &event.ResourceName, &event.Severity, &event.Title, &event.Message, &metadata, &created); err != nil {
			return nil, err
		}
		event.Metadata = []byte(metadata)
		event.CreatedAt = time.Unix(created, 0).UTC()
		events = append(events, event)
	}
	return events, rows.Err()
}

// billingTransition records a group's billing state change for each of its members, since
// every member shares the balance and receives the group's events.
func (s *Store) billingTransition(ctx context.Context, tx *sql.Tx, groupID, state, key string, now time.Time) error {
	event := api.PlatformEvent{ResourceKind: "billing", CreatedAt: now, ResourceName: groupID}
	switch state {
	case "warning":
		event.Kind, event.Severity, event.Title = "billing.warning", "warning", "Balance below zero"
		event.Message = "The group balance is negative."
	case "suspended":
		event.Kind, event.Severity, event.Title = "billing.suspended", "error", "Compute suspended"
		event.Message = "The arrears grace period has expired."
	case "normal":
		event.Kind, event.Severity, event.Title = "billing.recovered", "info", "Balance recovered"
		event.Message = "The group balance is no longer negative."
	}
	if key == "" {
		key = uuid.NewString()
	}
	rows, err := tx.QueryContext(ctx, s.bind("SELECT tenant_id FROM group_members WHERE group_id=?"), groupID)
	if err != nil {
		return err
	}
	defer rows.Close()
	var members []string
	for rows.Next() {
		var tenantID string
		if err := rows.Scan(&tenantID); err != nil {
			return err
		}
		members = append(members, tenantID)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, tenantID := range members {
		if err := s.recordEvent(ctx, tx, tenantID, event.Kind+":"+groupID+":"+key+":"+tenantID, event); err != nil {
			return err
		}
	}
	return nil
}
