package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"github.com/google/uuid"
)

const artifactVersionFields = "v.id,a.id,a.owner,a.name,a.type,v.version,v.status"
const artifactVersionJoin = " FROM artifact_versions v JOIN artifacts a ON a.id=v.artifact_id"
const artifactFields = "a.id,a.owner,a.name,a.type,a.description,a.tags_json"

// Group ownership is encoded in the owner namespace as group/<id>.
const artifactGroupAccess = `(owner NOT LIKE 'group/%' OR EXISTS (
	SELECT 1 FROM group_members m WHERE owner=('group/' || m.group_id) AND m.tenant_id=?
))`

// approvedArtifact is true for an artifact with an approved version.
const approvedArtifact = "EXISTS (SELECT 1 FROM artifact_versions p WHERE p.artifact_id=a.id AND p.status='approved')"

// readableArtifact is true for each artifact a caller may read by ID: one they created, one
// owned by a group they belong to, or one with an approved version.
const readableArtifact = "NOT a.deleted AND " + artifactGroupAccess + " AND (a.tenant_id=? OR " + approvedArtifact + ")"

// A listing acts under one group. It holds the caller's personal artifacts, the artifacts that
// group owns and the public artifacts, and only these rows are ever filtered, searched or paged.
const listedArtifact = "NOT a.deleted AND (a.tenant_id=? OR " + approvedArtifact + ") AND (a.owner NOT LIKE 'group/%' OR (a.owner=? AND " + artifactGroupAccess + "))"

func scanArtifactVersion(row scanner) (api.ArtifactVersion, error) {
	var v api.ArtifactVersion
	err := row.Scan(&v.ID, &v.ArtifactID, &v.Owner, &v.Name, &v.Type, &v.Version, &v.Status)
	return v, err
}

// scanArtifact reads a row of artifactFields followed by the tenant that created the artifact.
func scanArtifact(row scanner, tenantID string) (api.Artifact, error) {
	var a api.Artifact
	var tags, owner string
	if err := row.Scan(&a.ID, &a.Owner, &a.Name, &a.Type, &a.Description, &tags, &owner); err != nil {
		return a, err
	}
	if err := json.Unmarshal([]byte(tags), &a.Tags); err != nil {
		return a, err
	}
	if a.Tags == nil {
		a.Tags = []string{}
	}
	a.Owned = owner == tenantID
	return a, nil
}

func (s *Store) CreateArtifact(ctx context.Context, tenantID, owner, kind, name, description string, tags []string) (api.Artifact, api.ArtifactVersion, error) {
	if tags == nil {
		tags = []string{}
	}
	encoded, err := json.Marshal(tags)
	if err != nil {
		return api.Artifact{}, api.ArtifactVersion{}, err
	}
	a := api.Artifact{ID: uuid.NewString(), Owner: owner, Name: name, Type: kind, Description: description, Tags: tags}
	v := api.ArtifactVersion{ID: uuid.NewString(), ArtifactID: a.ID, Owner: owner, Name: name, Type: kind, Version: 1, Status: "private"}
	err = s.transaction(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, s.bind(`INSERT INTO artifacts(id,tenant_id,owner,name,type,description,tags_json)
			SELECT ?,?,?,?,?,?,? WHERE NOT ? OR EXISTS (SELECT 1 FROM group_members WHERE group_id=? AND tenant_id=?)
			ON CONFLICT(owner,name) DO NOTHING`), a.ID, tenantID, owner, name, kind, description, string(encoded),
			strings.HasPrefix(owner, "group/"), strings.TrimPrefix(owner, "group/"), tenantID)
		if err := artifactChanged(result, err, "artifact name is already reserved"); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, s.bind("INSERT INTO artifact_versions(id,artifact_id,version,status) VALUES(?,?,1,'private')"), v.ID, a.ID)
		return err
	})
	a.Versions = []api.ArtifactVersion{v}
	return a, v, err
}

func artifactChanged(result sql.Result, err error, message string) error {
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n == 0 {
		return api.Error{Code: "CONFLICT", Message: message}
	}
	return err
}

func (s *Store) AddArtifactVersion(ctx context.Context, tenantID, id string) (api.ArtifactVersion, error) {
	var v api.ArtifactVersion
	err := s.transaction(ctx, func(tx *sql.Tx) error {
		// Serialize version allocation and deletion on the artifact row.
		result, err := tx.ExecContext(ctx, s.bind("UPDATE artifacts SET deleted=FALSE WHERE id=? AND tenant_id=? AND NOT deleted AND "+artifactGroupAccess), id, tenantID, tenantID)
		if err := artifactChanged(result, err, "artifact is unavailable"); err != nil {
			return err
		}
		v, err = scanArtifactVersion(tx.QueryRowContext(ctx, s.bind("SELECT "+artifactVersionFields+artifactVersionJoin+" WHERE a.id=? ORDER BY v.version DESC LIMIT 1"), id))
		if err != nil {
			return err
		}
		v.ID, v.Version, v.Status = uuid.NewString(), v.Version+1, "private"
		_, err = tx.ExecContext(ctx, s.bind("INSERT INTO artifact_versions(id,artifact_id,version,status) VALUES(?,?,?,'private')"), v.ID, id, v.Version)
		return err
	})
	return v, err
}

func (s *Store) DeleteArtifact(ctx context.Context, tenantID, id string, admin bool) error {
	result, err := s.db.ExecContext(ctx, s.bind(`UPDATE artifacts SET deleted=TRUE WHERE id=? AND ((tenant_id=? AND `+artifactGroupAccess+`) OR ?) AND NOT deleted
		AND NOT EXISTS (SELECT 1 FROM artifact_versions WHERE artifact_id=artifacts.id AND status='copying')`), id, tenantID, tenantID, admin)
	return artifactChanged(result, err, "artifact is unavailable or has a copy in progress")
}

// Artifacts returns one page of the listing that acts under a group the caller belongs to,
// each artifact with the versions the caller may see, and the number of artifacts that match.
// A visibility, a type, a name and a tag narrow these rows before they are counted, ordered and
// paged, so anything outside the listing is never returned, matched or counted.
func (s *Store) Artifacts(ctx context.Context, tenantID, groupID string, opt api.ArtifactListOptions) ([]api.Artifact, int, error) {
	where := " WHERE " + listedArtifact
	args := []any{tenantID, "group/" + groupID, tenantID}
	switch opt.Visibility {
	case api.ArtifactPrivate:
		where += " AND a.owner NOT LIKE 'group/%' AND NOT " + approvedArtifact
	case api.ArtifactGroup:
		where += " AND a.owner LIKE 'group/%'"
	case api.ArtifactPublic:
		where += " AND a.owner NOT LIKE 'group/%' AND " + approvedArtifact
	}
	if opt.Type != "" {
		where += " AND a.type=?"
		args = append(args, opt.Type)
	}
	if text := strings.TrimSpace(opt.Query); text != "" {
		where += " AND LOWER(a.name) LIKE LOWER(?) ESCAPE '!'"
		args = append(args, likeContains(text))
	}
	// Tags are stored as a JSON list of labels, so a quoted tag matches one whole element.
	if tag := strings.ToLower(strings.TrimSpace(opt.Tag)); tag != "" {
		where += " AND LOWER(a.tags_json) LIKE LOWER(?) ESCAPE '!'"
		args = append(args, `%"`+likeEscape(tag)+`"%`)
	}
	var total int
	if err := s.db.QueryRowContext(ctx, s.bind("SELECT COUNT(*) FROM artifacts a"+where), args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	// A limit of zero leaves the count alone, for a page filled before the registry's rows.
	rows, err := s.db.QueryContext(ctx, s.bind("SELECT "+artifactFields+",a.tenant_id FROM artifacts a"+where+
		" ORDER BY a.owner,a.name,a.id LIMIT ? OFFSET ?"), append(args, opt.Limit, opt.Offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []api.Artifact{}
	for rows.Next() {
		a, err := scanArtifact(rows, tenantID)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	ids := make([]string, len(out))
	for i, a := range out {
		ids[i] = a.ID
	}
	versions, err := s.artifactVersions(ctx, tenantID, ids)
	if err != nil {
		return nil, 0, err
	}
	for i := range out {
		out[i].Versions = versions[out[i].ID]
	}
	return out, total, nil
}

// Artifact returns by ID one artifact the caller may read, inside or outside the listing of
// any one group, or sql.ErrNoRows.
func (s *Store) Artifact(ctx context.Context, tenantID, id string) (api.Artifact, error) {
	a, err := scanArtifact(s.db.QueryRowContext(ctx, s.bind("SELECT "+artifactFields+",a.tenant_id FROM artifacts a WHERE a.id=? AND "+readableArtifact),
		id, tenantID, tenantID), tenantID)
	if err != nil {
		return a, err
	}
	versions, err := s.artifactVersions(ctx, tenantID, []string{id})
	if err != nil {
		return a, err
	}
	a.Versions = versions[id]
	return a, nil
}

// artifactVersions returns by artifact ID the versions its caller may see: every version of
// their own artifacts and the approved versions of all others.
func (s *Store) artifactVersions(ctx context.Context, tenantID string, ids []string) (map[string][]api.ArtifactVersion, error) {
	out := map[string][]api.ArtifactVersion{}
	if len(ids) == 0 {
		return out, nil
	}
	args := make([]any, 0, len(ids)+1)
	for _, id := range ids {
		out[id] = []api.ArtifactVersion{}
		args = append(args, id)
	}
	args = append(args, tenantID)
	rows, err := s.db.QueryContext(ctx, s.bind("SELECT "+artifactVersionFields+artifactVersionJoin+" WHERE a.id IN ("+
		strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")+") AND (a.tenant_id=? OR v.status='approved')"+
		" ORDER BY a.owner,a.name,a.id,v.version"), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		v, err := scanArtifactVersion(rows)
		if err != nil {
			return nil, err
		}
		out[v.ArtifactID] = append(out[v.ArtifactID], v)
	}
	return out, rows.Err()
}

// UpdateArtifact changes the description or tags of an artifact its creator can still reach, and
// returns the artifact. An omitted field keeps its value and empty tags remove every tag.
func (s *Store) UpdateArtifact(ctx context.Context, tenantID, id string, p api.ArtifactPatch) (api.Artifact, error) {
	var tags *string
	if p.Tags != nil {
		encoded, err := json.Marshal(p.Tags)
		if err != nil {
			return api.Artifact{}, err
		}
		value := string(encoded)
		tags = &value
	}
	result, err := s.db.ExecContext(ctx, s.bind("UPDATE artifacts SET description=COALESCE(?,description),tags_json=COALESCE(?,tags_json)"+
		" WHERE id=? AND tenant_id=? AND NOT deleted AND "+artifactGroupAccess), p.Description, tags, id, tenantID, tenantID)
	if err := artifactChanged(result, err, "artifact is unavailable"); err != nil {
		return api.Artifact{}, err
	}
	return s.Artifact(ctx, tenantID, id)
}
func (s *Store) ArtifactBinding(ctx context.Context, namespace, owner, name string, version int, private bool) (api.ArtifactVersion, error) {
	return scanArtifactVersion(s.db.QueryRowContext(ctx, s.bind("SELECT "+artifactVersionFields+artifactVersionJoin+
		" JOIN tenants t ON t.id=a.tenant_id WHERE NOT a.deleted AND a.name=? AND v.version=?"+
		" AND ((? AND t.namespace=? AND a.owner NOT LIKE 'group/%') OR (NOT ? AND a.owner=? AND v.status='approved'"+
		" AND "+strings.Replace(artifactGroupAccess, "m.tenant_id=?", "m.tenant_id=(SELECT id FROM tenants WHERE namespace=?)", 1)+"))"),
		name, version, private, namespace, private, owner, namespace))
}

func (s *Store) PrivateArtifactVersion(ctx context.Context, tenantID, id string, version int) (api.ArtifactVersion, error) {
	return scanArtifactVersion(s.db.QueryRowContext(ctx, s.bind("SELECT "+artifactVersionFields+artifactVersionJoin+
		" WHERE NOT a.deleted AND a.tenant_id=? AND a.id=? AND v.version=? AND v.status='private' AND "+artifactGroupAccess), tenantID, id, version, tenantID))
}

func (s *Store) PublicApproval(ctx context.Context, fallback bool) (bool, error) {
	var required bool
	err := s.db.QueryRowContext(ctx, "SELECT enabled FROM platform_settings WHERE name='require_public_approval'").Scan(&required)
	if errors.Is(err, sql.ErrNoRows) {
		return fallback, nil
	}
	return required, err
}

func (s *Store) SetPublicApproval(ctx context.Context, required bool, actor string) error {
	return s.setApprovalSetting(ctx, "require_public_approval", required, actor)
}

func (s *Store) SetTenantApprovalExempt(ctx context.Context, tenantID string, exempt bool, actor string) error {
	if _, err := s.Tenant(ctx, tenantID); err != nil {
		return err
	}
	return s.setApprovalSetting(ctx, "approval_exempt:"+tenantID, exempt, actor)
}

func (s *Store) setApprovalSetting(ctx context.Context, key string, enabled bool, actor string) error {
	return s.transaction(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, s.bind(`INSERT INTO platform_settings(name,enabled) VALUES(?,?)
			ON CONFLICT(name) DO UPDATE SET enabled=excluded.enabled`), key, enabled); err != nil {
			return err
		}
		return s.audit(ctx, tx, actor, "storage.settings.update", key, catalogJSON(enabled))
	})
}

func (s *Store) RequestPublication(ctx context.Context, tenantID, id string, version int, fallback, admin bool) (api.ArtifactVersion, error) {
	var v api.ArtifactVersion
	err := s.transaction(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, s.bind(`UPDATE artifacts SET deleted=FALSE WHERE id=? AND NOT deleted
			AND ((tenant_id=? AND `+artifactGroupAccess+`) OR (? AND owner NOT LIKE 'group/%'))`), id, tenantID, tenantID, admin)
		if err := artifactChanged(result, err, "artifact is unavailable"); err != nil {
			return err
		}
		err = tx.QueryRowContext(ctx, "SELECT enabled FROM platform_settings WHERE name='require_public_approval'").Scan(&fallback)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		v, err = scanArtifactVersion(tx.QueryRowContext(ctx, s.bind("SELECT "+artifactVersionFields+artifactVersionJoin+" WHERE a.id=? AND v.version=?"), id, version))
		if err != nil || v.Status == "pending_approval" || v.Status == "copying" || v.Status == "approved" {
			return err
		}
		if strings.HasPrefix(v.Owner, "group/") {
			v.Status = "copying"
			return s.setPublication(ctx, tx, v)
		}
		var exempt bool
		err = tx.QueryRowContext(ctx, s.bind(`SELECT p.enabled FROM platform_settings p JOIN artifacts a
			ON p.name=('approval_exempt:' || a.tenant_id) WHERE a.id=?`), id).Scan(&exempt)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		v.Status = "copying"
		if fallback && !exempt {
			v.Status = "pending_approval"
		}
		return s.setPublication(ctx, tx, v)
	})
	return v, err
}

func (s *Store) setPublication(ctx context.Context, tx *sql.Tx, v api.ArtifactVersion) error {
	_, err := tx.ExecContext(ctx, s.bind(`UPDATE artifact_versions SET status=?,
		copy_attempt=copy_attempt+CASE WHEN ?='copying' THEN 1 ELSE 0 END, predecessor=(
		SELECT COALESCE(MAX(version),0) FROM artifact_versions WHERE artifact_id=? AND version<? AND status='approved'
	) WHERE id=?`), v.Status, v.Status, v.ArtifactID, v.Version, v.ID)
	return err
}

func (s *Store) DecidePublication(ctx context.Context, id, actor string, approve bool) (api.ArtifactVersion, error) {
	var v api.ArtifactVersion
	err := s.transaction(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, s.bind(`UPDATE artifacts SET deleted=FALSE WHERE NOT deleted
			AND id=(SELECT artifact_id FROM artifact_versions WHERE id=?)`), id)
		if err := artifactChanged(result, err, "artifact is unavailable"); err != nil {
			return err
		}
		v, err = scanArtifactVersion(tx.QueryRowContext(ctx, s.bind("SELECT "+artifactVersionFields+artifactVersionJoin+" WHERE v.id=? AND v.status='pending_approval'"), id))
		if err != nil {
			return err
		}
		v.Status = "rejected"
		action := "artifact.reject"
		if approve {
			v.Status, action = "copying", "artifact.approve"
		}
		if err := s.setPublication(ctx, tx, v); err != nil {
			return err
		}
		return s.audit(ctx, tx, actor, action, id, catalogJSON(v))
	})
	return v, err
}

type ArtifactCopy struct {
	api.ArtifactVersion
	Namespace   string
	Predecessor int
	Attempt     int
}

func (s *Store) ArtifactCopies(ctx context.Context, status string) ([]ArtifactCopy, error) {
	rows, err := s.db.QueryContext(ctx, s.bind("SELECT "+artifactVersionFields+",t.namespace,v.predecessor,v.copy_attempt"+artifactVersionJoin+
		" JOIN tenants t ON a.tenant_id=t.id WHERE NOT a.deleted AND v.status=? ORDER BY a.owner,a.name,v.version"), status)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ArtifactCopy{}
	for rows.Next() {
		var c ArtifactCopy
		if err := rows.Scan(&c.ID, &c.ArtifactID, &c.Owner, &c.Name, &c.Type, &c.Version, &c.Status, &c.Namespace, &c.Predecessor, &c.Attempt); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Store) FinishArtifactCopy(ctx context.Context, id string, attempt int, success bool) error {
	status := "failed"
	if success {
		status = "approved"
	}
	_, err := s.db.ExecContext(ctx, s.bind("UPDATE artifact_versions SET status=? WHERE id=? AND copy_attempt=? AND status='copying'"), status, id, attempt)
	return err
}
