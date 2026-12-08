package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"golang.org/x/text/unicode/norm"
)

// membershipColumns selects a membership with its group's display name and status, and whether
// it is the tenant's default group.
const membershipColumns = `m.group_id,g.display_name,m.role,COALESCE(m.group_id=t.default_group_id,FALSE),g.status`

// groupColumns selects a group's display name, description, status, queue binding, dataset
// allowlist and billing state.
const groupColumns = `g.id,g.display_name,g.description,g.status,g.cluster_queue,g.cohort,g.allowed_datasets,g.billing_state,g.balance_micros,g.warning_since`

func scanMembership(row scanner) (m api.GroupMembership, err error) {
	err = row.Scan(&m.ID, &m.DisplayName, &m.Role, &m.Default, &m.Status)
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
	if err := row.Scan(&g.ID, &g.DisplayName, &g.Description, &g.Status, &g.ClusterQueue, &g.Cohort, &datasets, &g.BillingState, &g.BalanceMicros, &warning); err != nil {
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

const (
	maxGroupDisplayName = 80
	maxGroupDescription = 500
	randomGroupIDLength = 8
)

// maxGroupSlug keeps a generated ID short enough to read and type.
const maxGroupSlug = 20

func validGroupName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > maxGroupDisplayName {
		return "", api.Error{Code: "INVALID_ARGUMENT", Message: fmt.Sprintf("display name must have 1 to %d characters", maxGroupDisplayName)}
	}
	return withoutNUL(name, "display name")
}

func validGroupDescription(description string) (string, error) {
	description = strings.TrimSpace(description)
	if utf8.RuneCountInString(description) > maxGroupDescription {
		return "", api.Error{Code: "INVALID_ARGUMENT", Message: fmt.Sprintf("description must have at most %d characters", maxGroupDescription)}
	}
	return withoutNUL(description, "description")
}

// withoutNUL refuses the one character PostgreSQL cannot store in a text column, so that a
// request carrying one fails like any other invalid input instead of at the write.
func withoutNUL(value, field string) (string, error) {
	if strings.ContainsRune(value, 0) {
		return "", api.Error{Code: "INVALID_ARGUMENT", Message: field + " must not contain NUL characters"}
	}
	return value, nil
}

// groupSlug spells a display name as an RFC 1123 label: its letters and digits in lower case,
// separated by single hyphens and at most maxGroupSlug characters long. A name without any,
// such as one written in Chinese, spells none.
func groupSlug(name string) string {
	var slug strings.Builder
	separator := false
	for _, r := range norm.NFD.String(strings.ToLower(name)) {
		// A combining mark only accents the letter before it, as in "École".
		if unicode.Is(unicode.Mn, r) {
			continue
		}
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			if separator && slug.Len() > 0 {
				slug.WriteByte('-')
			}
			slug.WriteRune(r)
			separator = false
		} else {
			separator = true
		}
	}
	s := slug.String()
	if len(s) > maxGroupSlug {
		// Cut back to a word boundary, unless that would drop most of what fits.
		if cut := strings.LastIndexByte(s[:maxGroupSlug+1], '-'); cut >= maxGroupSlug/2 {
			return s[:cut]
		}
		return s[:maxGroupSlug]
	}
	return s
}

const randomIDSymbols = "abcdefghijklmnopqrstuvwxyz23456789"

// randomGroupID returns the ID of a group whose display name spells no letters or digits.
func randomGroupID() (string, error) {
	var entropy [randomGroupIDLength]byte
	if _, err := rand.Read(entropy[:]); err != nil {
		return "", err
	}
	id := make([]byte, randomGroupIDLength)
	for i, b := range entropy {
		id[i] = randomIDSymbols[int(b)%len(randomIDSymbols)]
	}
	return string(id), nil
}

// CreateGroup adds a group under a display name. Its ID is the name spelled as an RFC 1123
// label, or random when the name spells none, and never changes afterwards. The next number
// is appended while another group already has the ID, so groups of the same name created at
// the same time still get different IDs.
func (s *Store) CreateGroup(ctx context.Context, req api.CreateGroupRequest, actor string) (group api.Group, err error) {
	if req.DisplayName, err = validGroupName(req.DisplayName); err != nil {
		return group, err
	}
	if req.Description, err = validGroupDescription(req.Description); err != nil {
		return group, err
	}
	slug := groupSlug(req.DisplayName)
	candidate := func(n int) (string, error) {
		switch {
		case slug == "":
			return randomGroupID()
		case n > 0:
			return fmt.Sprintf("%s-%d", slug, n+1), nil
		}
		return slug, nil
	}
	detail, err := json.Marshal(req)
	if err != nil {
		return group, err
	}
	err = s.transaction(ctx, func(tx *sql.Tx) error {
		for n := 0; ; n++ {
			id, err := candidate(n)
			if err != nil {
				return err
			}
			result, err := tx.ExecContext(ctx, s.bind(`INSERT INTO groups (id,display_name,description) VALUES (?,?,?) ON CONFLICT (id) DO NOTHING`), id, req.DisplayName, req.Description)
			if err != nil {
				return err
			}
			count, err := result.RowsAffected()
			if err != nil {
				return err
			}
			if count == 0 {
				continue
			}
			// Check after inserting, when a concurrent deletion of this ID has finished.
			deleted, err := s.groupIDRetired(ctx, tx, id)
			if err != nil {
				return err
			}
			if deleted {
				if _, err := tx.ExecContext(ctx, s.bind("DELETE FROM groups WHERE id=?"), id); err != nil {
					return err
				}
				continue
			}
			group = api.Group{ID: id, DisplayName: req.DisplayName, Description: req.Description, Status: "active",
				AllowedDatasets: []string{}, BillingState: "normal", Members: []api.GroupMember{}}
			return s.audit(ctx, tx, actor, "group.create", id, string(detail))
		}
	})
	return group, err
}

// UpdateGroup renames a group or changes its description, queue binding, cohort or dataset
// allowlist and audits the change. The ID never changes. A missing group returns sql.ErrNoRows.
func (s *Store) UpdateGroup(ctx context.Context, id string, p api.GroupPatch, actor string) error {
	var name, description *string
	if p.DisplayName != nil {
		valid, err := validGroupName(*p.DisplayName)
		if err != nil {
			return err
		}
		name = &valid
	}
	if p.Description != nil {
		valid, err := validGroupDescription(*p.Description)
		if err != nil {
			return err
		}
		description = &valid
	}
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
		result, err := tx.ExecContext(ctx, s.bind(`UPDATE groups SET display_name=COALESCE(?,display_name),description=COALESCE(?,description),
			status=COALESCE(?,status),cluster_queue=COALESCE(?,cluster_queue),cohort=COALESCE(?,cohort),
			allowed_datasets=COALESCE(?,allowed_datasets) WHERE id=?`), name, description, p.Status, p.ClusterQueue, p.Cohort, datasets, id)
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
// platform admin or one of the group's administrators when the change is made. A suspended
// tenant cannot join the group, and the change is refused when it would leave the group without
// an administrator whose tenant is active while at least one other member remains. An unknown
// group or tenant and a caller outside the group return sql.ErrNoRows.
func (s *Store) SetGroupMember(ctx context.Context, u api.UserInfo, groupID, tenantID, role string) error {
	return s.WithGroupSubmissionLock(ctx, groupID, func(ctx context.Context) error {
		return s.setGroupMember(ctx, u, groupID, tenantID, role)
	})
}

func (s *Store) setGroupMember(ctx context.Context, u api.UserInfo, groupID, tenantID, role string) error {
	return s.transaction(ctx, func(tx *sql.Tx) error {
		if err := s.authorizeGroupAdmin(ctx, tx, u, groupID, " FOR UPDATE"); err != nil {
			return err
		}
		var status string
		if err := tx.QueryRowContext(ctx, s.bind(`SELECT status FROM tenants WHERE id=?`), tenantID).Scan(&status); err != nil {
			return err
		}
		// A suspended tenant is refused only when it would join the group: changing or removing
		// an existing membership stays with the administrator, and a pending tenant may be
		// pre-assigned before its approval.
		var role0 string
		memberErr := tx.QueryRowContext(ctx, s.bind(`SELECT role FROM group_members WHERE group_id=? AND tenant_id=?`), groupID, tenantID).Scan(&role0)
		if !errors.Is(memberErr, sql.ErrNoRows) && memberErr != nil {
			return memberErr
		}
		if status == "suspended" && errors.Is(memberErr, sql.ErrNoRows) {
			return api.Error{Code: "FORBIDDEN", Message: "tenant is suspended"}
		}
		if err := s.guardLastAdmin(ctx, tx, groupID, tenantID, false, role); err != nil {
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
// removed, and the removal is refused when it would leave the group without an administrator
// whose tenant is active while at least one other member remains. A missing group or
// membership and a caller outside the group return sql.ErrNoRows.
func (s *Store) RemoveGroupMember(ctx context.Context, u api.UserInfo, groupID, tenantID string) error {
	return s.WithGroupSubmissionLock(ctx, groupID, func(ctx context.Context) error {
		return s.removeGroupMember(ctx, u, groupID, tenantID)
	})
}

func (s *Store) removeGroupMember(ctx context.Context, u api.UserInfo, groupID, tenantID string) error {
	return s.transaction(ctx, func(tx *sql.Tx) error {
		if err := s.authorizeGroupAdmin(ctx, tx, u, groupID, " FOR UPDATE"); err != nil {
			return err
		}
		if err := s.guardLastAdmin(ctx, tx, groupID, tenantID, true, ""); err != nil {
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

// guardLastAdmin refuses a membership change that would leave the group with no administrator
// whose tenant is active while at least one other member remains. A sole member can always
// leave, because an empty group can be deleted. The caller's transaction holds the group row
// lock, so concurrent membership changes serialize on it.
func (s *Store) guardLastAdmin(ctx context.Context, tx *sql.Tx, groupID, tenantID string, removing bool, newRole string) error {
	var role, status string
	err := tx.QueryRowContext(ctx, s.bind(`SELECT m.role,t.status FROM group_members m JOIN tenants t ON t.id=m.tenant_id
		WHERE m.group_id=? AND m.tenant_id=?`), groupID, tenantID).Scan(&role, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return nil // Adding a member never removes an administrator.
	}
	if err != nil {
		return err
	}
	if role != "admin" || !removing && newRole == "admin" {
		return nil
	}
	var members, activeAdmins int
	if err := tx.QueryRowContext(ctx, s.bind(`SELECT COUNT(*),
		COALESCE(SUM(CASE WHEN m.role='admin' AND t.status='active' THEN 1 ELSE 0 END),0)
		FROM group_members m JOIN tenants t ON t.id=m.tenant_id WHERE m.group_id=?`), groupID).Scan(&members, &activeAdmins); err != nil {
		return err
	}
	// Only a change that removes the target's active administratorship can empty the count.
	if status == "active" {
		activeAdmins--
	}
	if removing {
		members--
	}
	if activeAdmins <= 0 && members >= 1 {
		return api.Error{Code: "CONFLICT", Message: "group needs an active administrator"}
	}
	return nil
}

// MemberLookup lists the active tenants whose username contains the search text, so a group
// administrator can add a member without access to the platform tenant list. An exact username
// match sorts first, so a lookup used as a resolver cannot miss behind ten partial matches. It
// admits only the administrators of the group and caps the page.
func (s *Store) MemberLookup(ctx context.Context, u api.UserInfo, groupID, q string, limit int) ([]api.GroupMemberCandidate, error) {
	var candidates []api.GroupMemberCandidate
	err := s.transaction(ctx, func(tx *sql.Tx) error {
		if err := s.authorizeGroupAdmin(ctx, tx, u, groupID, " FOR SHARE"); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, s.bind(`SELECT id,username FROM tenants
			WHERE status='active' AND username LIKE ? ESCAPE '!' ORDER BY (username=?) DESC, username LIMIT ?`),
			likeContains(strings.TrimSpace(q)), strings.TrimSpace(q), limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		candidates = []api.GroupMemberCandidate{}
		for rows.Next() {
			var c api.GroupMemberCandidate
			if err := rows.Scan(&c.ID, &c.Username); err != nil {
				return err
			}
			candidates = append(candidates, c)
		}
		return rows.Err()
	})
	return candidates, err
}

// nameOrder lists groups under the names they are shown by.
const nameOrder = `LOWER(g.display_name),g.id`

// GroupsForTenant lists a tenant's memberships ordered by display name.
func (s *Store) GroupsForTenant(ctx context.Context, tenantID string) ([]api.GroupMembership, error) {
	rows, err := s.db.QueryContext(ctx, s.bind(`SELECT `+membershipColumns+` FROM group_members m
		JOIN groups g ON g.id=m.group_id JOIN tenants t ON t.id=m.tenant_id WHERE m.tenant_id=? ORDER BY `+nameOrder), tenantID)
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

// GroupRole returns a tenant's role in a group: "admin" or "member". A caller outside the
// group and a missing group return sql.ErrNoRows.
func (s *Store) GroupRole(ctx context.Context, tenantID, groupID string) (string, error) {
	var role string
	return role, s.db.QueryRowContext(ctx, s.bind(`SELECT role FROM group_members WHERE tenant_id=? AND group_id=?`), tenantID, groupID).Scan(&role)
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
		// An archived group is not a usable default; the NOT EXISTS in the update keeps the
		// refusal atomic if the group is archived while this transaction runs.
		var status string
		if err := tx.QueryRowContext(ctx, s.bind("SELECT status FROM groups WHERE id=?"), groupID).Scan(&status); err != nil {
			return err
		}
		if status == "archived" {
			return api.Error{Code: "CONFLICT", Message: "group is archived"}
		}
		res, err := tx.ExecContext(ctx, s.bind(`UPDATE tenants SET default_group_id=? WHERE id=?
			AND EXISTS (SELECT 1 FROM group_members WHERE tenant_id=tenants.id AND group_id=?)
			AND NOT EXISTS (SELECT 1 FROM groups WHERE id=? AND status='archived')`),
			groupID, tenantID, groupID, groupID)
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
		if err := rows.Scan(&g.ID, &g.DisplayName, &g.Description, &g.Status, &g.ClusterQueue, &g.Cohort, &datasets, &g.BillingState, &g.BalanceMicros, &warning, &member, &username, &role); err != nil {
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

// Groups lists every group ordered by display name, with its members ordered by username.
func (s *Store) Groups(ctx context.Context) ([]api.Group, error) {
	rows, err := s.db.QueryContext(ctx, s.bind(rosterQuery+` ORDER BY `+nameOrder+`,t.username,m.tenant_id`))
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
