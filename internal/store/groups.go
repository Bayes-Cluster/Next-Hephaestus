package store

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

// membershipColumns selects a membership and whether it is the tenant's default group.
const membershipColumns = `m.group_id,m.role,COALESCE(m.group_id=t.default_group_id,FALSE)`

// groupColumns selects a group's queue binding, dataset allowlist and billing state.
const groupColumns = `g.id,g.cluster_queue,g.cohort,g.allowed_datasets,g.billing_state,g.balance_micros,g.warning_since`

func scanMembership(row scanner) (m api.GroupMembership, err error) {
	err = row.Scan(&m.ID, &m.Role, &m.Default)
	return
}

func decodeGroup(g api.Group, datasets string, warning sql.NullInt64) (api.Group, error) {
	if err := json.Unmarshal([]byte(datasets), &g.AllowedDatasets); err != nil {
		return g, err
	}
	g.DatasetsOverridden = g.AllowedDatasets != nil
	if g.AllowedDatasets == nil {
		g.AllowedDatasets = []string{}
	}
	g.WarningSince = nullableTime(warning)
	return g, nil
}

func scanGroup(row scanner) (api.Group, error) {
	var g api.Group
	var datasets string
	var warning sql.NullInt64
	if err := row.Scan(&g.ID, &g.ClusterQueue, &g.Cohort, &datasets, &g.BillingState, &g.BalanceMicros, &warning); err != nil {
		return g, err
	}
	return decodeGroup(g, datasets, warning)
}

func memberDetail(tenantID, role string) (string, error) {
	detail, err := json.Marshal(struct {
		TenantID string `json:"tenant_id"`
		Role     string `json:"role,omitempty"`
	}{tenantID, role})
	return string(detail), err
}

func (s *Store) CreateGroup(ctx context.Context, id, actor string) error {
	if id == "" || !config.IsLabel(config.QueueName(id)) {
		return api.Error{Code: "INVALID_ARGUMENT", Message: "group ID must be an RFC 1123 label of at most 60 characters"}
	}
	return s.transaction(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, s.bind(`INSERT INTO groups (id) VALUES (?) ON CONFLICT (id) DO NOTHING`), id)
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if count == 0 {
			return api.Error{Code: "ALREADY_EXISTS", Message: "group already exists"}
		}
		return s.audit(ctx, tx, actor, "group.create", id, "{}")
	})
}

// UpdateGroup changes the queue binding, cohort or dataset allowlist of a group and audits the
// change. A missing group returns sql.ErrNoRows.
func (s *Store) UpdateGroup(ctx context.Context, id string, p api.GroupPatch, actor string) error {
	var datasets *string
	if p.ResetAllowedDatasets {
		value := "null"
		datasets = &value
	} else if p.AllowedDatasets != nil {
		data, err := json.Marshal(*p.AllowedDatasets)
		if err != nil {
			return err
		}
		value := string(data)
		datasets = &value
	}
	return s.transaction(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, s.bind(`UPDATE groups SET cluster_queue=COALESCE(?,cluster_queue),cohort=COALESCE(?,cohort),
			allowed_datasets=COALESCE(?,allowed_datasets) WHERE id=?`), p.ClusterQueue, p.Cohort, datasets, id)
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if count == 0 {
			return sql.ErrNoRows
		}
		detail, err := json.Marshal(p)
		if err != nil {
			return err
		}
		return s.audit(ctx, tx, actor, "group.update", id, string(detail))
	})
}

// authorizeGroupAdmin locks a group against concurrent membership changes, then confirms
// that the caller still administers it: platform admins manage every group and anyone else
// needs the group's admin role. A revocation therefore lands either before the check or
// after the whole operation. Callers outside the group look the same as a missing group.
func (s *Store) authorizeGroupAdmin(ctx context.Context, tx *sql.Tx, u api.UserInfo, id, lock string) error {
	query := `SELECT id FROM groups WHERE id=?`
	if s.postgres {
		// SQLite already serializes transactions on a single connection.
		query += lock
	}
	var group string
	if err := tx.QueryRowContext(ctx, s.bind(query), id).Scan(&group); err != nil {
		return err
	}
	if u.Role == "admin" {
		return nil
	}
	// Locking the row makes a transaction with an older snapshot fail instead of trusting the stale role.
	var role string
	query = `SELECT role FROM group_members WHERE tenant_id=? AND group_id=?`
	if s.postgres {
		query += lock
	}
	if err := tx.QueryRowContext(ctx, s.bind(query), u.TenantID, id).Scan(&role); err != nil {
		return err
	}
	if role != "admin" {
		return api.Error{Code: "FORBIDDEN", Message: "group administrator role required"}
	}
	return nil
}

// SetGroupMember adds a tenant to a group or changes its role. The caller must still be a
// platform admin or one of the group's administrators when the change is made. An unknown
// group or tenant and a caller outside the group return sql.ErrNoRows.
func (s *Store) SetGroupMember(ctx context.Context, u api.UserInfo, groupID, tenantID, role string) error {
	return s.transaction(ctx, func(tx *sql.Tx) error {
		if err := s.authorizeGroupAdmin(ctx, tx, u, groupID, " FOR UPDATE"); err != nil {
			return err
		}
		var tenant string
		if err := tx.QueryRowContext(ctx, s.bind(`SELECT id FROM tenants WHERE id=?`), tenantID).Scan(&tenant); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, s.bind(`INSERT INTO group_members (group_id,tenant_id,role) VALUES (?,?,?)
			ON CONFLICT (tenant_id,group_id) DO UPDATE SET role=excluded.role`), groupID, tenantID, role); err != nil {
			return err
		}
		detail, err := memberDetail(tenantID, role)
		if err != nil {
			return err
		}
		return s.audit(ctx, tx, u.Username, "group.member.set", groupID, detail)
	})
}

// RemoveGroupMember revokes a membership and the default selection that used it. The caller
// must still be a platform admin or one of the group's administrators when the membership is
// removed. A missing group or membership and a caller outside the group return sql.ErrNoRows.
func (s *Store) RemoveGroupMember(ctx context.Context, u api.UserInfo, groupID, tenantID string) error {
	return s.transaction(ctx, func(tx *sql.Tx) error {
		if err := s.authorizeGroupAdmin(ctx, tx, u, groupID, " FOR UPDATE"); err != nil {
			return err
		}
		// Serialize default selection with membership removal for the same tenant.
		if _, err := tx.ExecContext(ctx, s.bind(`UPDATE tenants SET default_group_id =
			CASE WHEN default_group_id=? THEN NULL ELSE default_group_id END WHERE id=?`), groupID, tenantID); err != nil {
			return err
		}
		result, err := tx.ExecContext(ctx, s.bind(`DELETE FROM group_members WHERE tenant_id=? AND group_id=?`), tenantID, groupID)
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if count == 0 {
			return sql.ErrNoRows
		}
		detail, err := memberDetail(tenantID, "")
		if err != nil {
			return err
		}
		return s.audit(ctx, tx, u.Username, "group.member.remove", groupID, detail)
	})
}

func (s *Store) GroupsForTenant(ctx context.Context, tenantID string) ([]api.GroupMembership, error) {
	rows, err := s.db.QueryContext(ctx, s.bind(`SELECT `+membershipColumns+` FROM group_members m
		JOIN tenants t ON t.id=m.tenant_id WHERE m.tenant_id=? ORDER BY m.group_id`), tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	groups := []api.GroupMembership{}
	for rows.Next() {
		group, err := scanMembership(rows)
		if err != nil {
			return nil, err
		}
		groups = append(groups, group)
	}
	return groups, rows.Err()
}

// TenantGroups returns the record of every group a tenant belongs to, ordered by ID.
func (s *Store) TenantGroups(ctx context.Context, tenantID string) ([]api.Group, error) {
	rows, err := s.db.QueryContext(ctx, s.bind(`SELECT `+groupColumns+` FROM groups g
		JOIN group_members m ON m.group_id=g.id WHERE m.tenant_id=? ORDER BY g.id`), tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	groups := []api.Group{}
	for rows.Next() {
		g, err := scanGroup(rows)
		if err != nil {
			return nil, err
		}
		groups = append(groups, g)
	}
	return groups, rows.Err()
}

// GroupByID returns one group's record without its members. A missing group returns sql.ErrNoRows.
func (s *Store) GroupByID(ctx context.Context, id string) (api.Group, error) {
	return scanGroup(s.db.QueryRowContext(ctx, s.bind(`SELECT `+groupColumns+` FROM groups g WHERE g.id=?`), id))
}

// SelectGroup returns the record of the group a tenant acts under. An empty groupID selects the
// tenant's default group. A tenant without a default and a caller outside the group return
// sql.ErrNoRows.
func (s *Store) SelectGroup(ctx context.Context, tenantID, groupID string) (api.Group, error) {
	return scanGroup(s.db.QueryRowContext(ctx, s.bind(`SELECT `+groupColumns+` FROM groups g
		JOIN group_members m ON m.group_id=g.id JOIN tenants t ON t.id=m.tenant_id
		WHERE t.id=? AND g.id=COALESCE(NULLIF(?,''),t.default_group_id)`), tenantID, groupID))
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

// rosterQuery selects each group with the tenant, username and role of every member.
const rosterQuery = `SELECT ` + groupColumns + `,m.tenant_id,t.username,m.role FROM groups g
	LEFT JOIN group_members m ON m.group_id=g.id LEFT JOIN tenants t ON t.id=m.tenant_id`

// roster assembles ordered roster rows into groups. The first row of each group carries no member.
func roster(rows *sql.Rows) ([]api.Group, error) {
	groups := []api.Group{}
	for rows.Next() {
		var g api.Group
		var datasets string
		var warning sql.NullInt64
		var member, username, role sql.NullString
		if err := rows.Scan(&g.ID, &g.ClusterQueue, &g.Cohort, &datasets, &g.BillingState, &g.BalanceMicros, &warning, &member, &username, &role); err != nil {
			return nil, err
		}
		group, err := decodeGroup(g, datasets, warning)
		if err != nil {
			return nil, err
		}
		if len(groups) == 0 || groups[len(groups)-1].ID != group.ID {
			group.Members = []api.GroupMember{}
			groups = append(groups, group)
		}
		if member.Valid {
			groups[len(groups)-1].Members = append(groups[len(groups)-1].Members, api.GroupMember{TenantID: member.String, Username: username.String, Role: role.String})
		}
	}
	return groups, rows.Err()
}

// Groups lists every group with its members ordered by username.
func (s *Store) Groups(ctx context.Context) ([]api.Group, error) {
	rows, err := s.db.QueryContext(ctx, s.bind(rosterQuery+` ORDER BY g.id,t.username,m.tenant_id`))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return roster(rows)
}

// Group returns one group with its members ordered by username to a platform admin or one
// of its administrators. The caller's role is read after the same lock that serializes
// membership changes, so a role revoked before the roster is read denies the request. A
// missing group and a caller outside the group return sql.ErrNoRows.
func (s *Store) Group(ctx context.Context, u api.UserInfo, id string) (group api.Group, err error) {
	err = s.transaction(ctx, func(tx *sql.Tx) error {
		if err := s.authorizeGroupAdmin(ctx, tx, u, id, " FOR SHARE"); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, s.bind(rosterQuery+` WHERE g.id=? ORDER BY g.id,t.username,m.tenant_id`), id)
		if err != nil {
			return err
		}
		defer rows.Close()
		groups, err := roster(rows)
		if err != nil {
			return err
		}
		group = groups[0]
		return nil
	})
	return group, err
}
