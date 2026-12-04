package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"github.com/google/uuid"
)

const artifactVersionFields = "v.id,a.id,a.owner,a.name,a.type,v.version,v.status"
const artifactVersionJoin = " FROM artifact_versions v JOIN artifacts a ON a.id=v.artifact_id"

// Group ownership is encoded in the owner namespace as group/<id>.
const artifactGroupAccess = `(owner NOT LIKE 'group/%' OR EXISTS (
	SELECT 1 FROM group_members m WHERE owner=('group/' || m.group_id) AND m.tenant_id=?
))`

func scanArtifactVersion(row scanner) (api.ArtifactVersion, error) {
	var v api.ArtifactVersion
	err := row.Scan(&v.ID, &v.ArtifactID, &v.Owner, &v.Name, &v.Type, &v.Version, &v.Status)
	return v, err
}

func (s *Store) CreateArtifact(ctx context.Context, tenantID, owner, kind, name string) (api.Artifact, api.ArtifactVersion, error) {
	a := api.Artifact{ID: uuid.NewString(), Owner: owner, Name: name, Type: kind}
	v := api.ArtifactVersion{ID: uuid.NewString(), ArtifactID: a.ID, Owner: owner, Name: name, Type: kind, Version: 1, Status: "private"}
	err := s.transaction(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, s.bind(`INSERT INTO artifacts(id,tenant_id,owner,name,type)
			SELECT ?,?,?,?,? WHERE NOT ? OR EXISTS (SELECT 1 FROM group_members WHERE group_id=? AND tenant_id=?)
			ON CONFLICT(owner,name) DO NOTHING`), a.ID, tenantID, owner, name, kind,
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

func (s *Store) Artifacts(ctx context.Context, tenantID, kind string) ([]api.Artifact, error) {
	rows, err := s.db.QueryContext(ctx, s.bind("SELECT "+artifactVersionFields+",a.tenant_id"+artifactVersionJoin+
		" WHERE NOT a.deleted AND (a.tenant_id=? OR v.status='approved') AND "+artifactGroupAccess+
		" AND (?='' OR a.type=?) ORDER BY a.owner,a.name,a.id,v.version"), tenantID, tenantID, kind, kind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []api.Artifact{}
	for rows.Next() {
		var v api.ArtifactVersion
		var ownerTenant string
		if err := rows.Scan(&v.ID, &v.ArtifactID, &v.Owner, &v.Name, &v.Type, &v.Version, &v.Status, &ownerTenant); err != nil {
			return nil, err
		}
		if len(out) == 0 || out[len(out)-1].ID != v.ArtifactID {
			out = append(out, api.Artifact{ID: v.ArtifactID, Owner: v.Owner, Owned: ownerTenant == tenantID, Name: v.Name, Type: v.Type})
		}
		a := &out[len(out)-1]
		a.Versions = append(a.Versions, v)
	}
	return out, rows.Err()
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
