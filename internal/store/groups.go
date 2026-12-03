package store

import (
	"context"
	"database/sql"
	"errors"

	"k8s.io/apimachinery/pkg/util/validation"
)

type GroupMembership struct {
	ID   string
	Role string
}

func (s *Store) CreateGroup(ctx context.Context, id string) error {
	if len(validation.IsDNS1123Label("lq-"+id)) != 0 || id == "" {
		return errors.New("invalid group ID")
	}
	_, err := s.db.ExecContext(ctx, s.bind(`INSERT INTO groups (id) VALUES (?)`), id)
	return err
}

func (s *Store) SetGroupMember(ctx context.Context, groupID, tenantID, role string) error {
	_, err := s.db.ExecContext(ctx, s.bind(`INSERT INTO group_members (group_id,tenant_id,role) VALUES (?,?,?)
		ON CONFLICT (tenant_id,group_id) DO UPDATE SET role=excluded.role`), groupID, tenantID, role)
	return err
}

func (s *Store) RemoveGroupMember(ctx context.Context, groupID, tenantID string) error {
	return s.transaction(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, s.bind(`UPDATE tenants SET default_group_id =
			CASE WHEN default_group_id=? THEN NULL ELSE default_group_id END WHERE id=?`), groupID, tenantID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, s.bind(`DELETE FROM group_members WHERE tenant_id=? AND group_id=?`), tenantID, groupID)
		return err
	})
}

func (s *Store) GroupsForTenant(ctx context.Context, tenantID string) ([]GroupMembership, error) {
	rows, err := s.db.QueryContext(ctx, s.bind(`SELECT group_id,role FROM group_members WHERE tenant_id=? ORDER BY group_id`), tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	groups := []GroupMembership{}
	for rows.Next() {
		var group GroupMembership
		if err := rows.Scan(&group.ID, &group.Role); err != nil {
			return nil, err
		}
		groups = append(groups, group)
	}
	return groups, rows.Err()
}

func (s *Store) SetDefaultGroup(ctx context.Context, tenantID, groupID string) error {
	return s.transaction(ctx, func(tx *sql.Tx) error {
		// Serialize default selection with membership removal for the same tenant.
		if _, err := tx.ExecContext(ctx, s.bind(`UPDATE tenants SET default_group_id=default_group_id WHERE id=?`), tenantID); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, s.bind(`UPDATE tenants SET default_group_id=? WHERE id=?
			AND EXISTS (SELECT 1 FROM group_members WHERE tenant_id=tenants.id AND group_id=?)`),
			groupID, tenantID, groupID)
		if err != nil {
			return err
		}
		count, err := res.RowsAffected()
		if err == nil && count == 0 {
			return sql.ErrNoRows
		}
		return err
	})
}

func (s *Store) ResolveGroup(ctx context.Context, tenantID, groupID string) (GroupMembership, error) {
	var group GroupMembership
	err := s.db.QueryRowContext(ctx, s.bind(`SELECT m.group_id,m.role FROM group_members m
		JOIN tenants t ON t.id=m.tenant_id WHERE t.id=? AND m.group_id=COALESCE(NULLIF(?,''),t.default_group_id)`),
		tenantID, groupID).Scan(&group.ID, &group.Role)
	return group, err
}
