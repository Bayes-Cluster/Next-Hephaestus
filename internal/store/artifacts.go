package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"github.com/google/uuid"
)

// Each version is read with the import recorded for it, when it has one. A deleted version
// leaves every read through this join, which covers listings, saved saves, imports and copies.
const artifactVersionFields = "v.id,a.id,a.owner,a.name,a.type,v.version,v.status,i.phase,i.error,i.job_uid,COALESCE((i.phase='failed' AND i.origin='upload'),FALSE),v.size_bytes"
const artifactVersionJoin = " FROM artifact_versions v JOIN artifacts a ON a.id=v.artifact_id AND NOT v.deleted LEFT JOIN artifact_imports i ON i.version_id=v.id"
const artifactFields = "a.id,a.owner,a.name,a.type,a.description,a.tags_json"

// Group ownership is encoded in the owner namespace as group/<id>.
const artifactGroupAccess = `(owner NOT LIKE 'group/%' OR EXISTS (
	SELECT 1 FROM group_members m WHERE owner=('group/' || m.group_id) AND m.tenant_id=?
))`

// groupAdminAccess is true when the caller administers the group that owns the artifact.
const groupAdminAccess = `EXISTS (
	SELECT 1 FROM group_members m WHERE a.owner=('group/' || m.group_id) AND m.tenant_id=? AND m.role='admin'
)`

type importColumns struct {
	status, message, job sql.NullString
	canRetryArchive      bool
}

func (c importColumns) state() *api.ArtifactImportState {
	if !c.status.Valid {
		return nil
	}
	return &api.ArtifactImportState{Status: c.status.String, Error: c.message.String, JobUID: c.job.String, CanRetryArchive: c.canRetryArchive}
}

// approvedArtifact is true for an artifact with an approved version.
const approvedArtifact = "EXISTS (SELECT 1 FROM artifact_versions p WHERE p.artifact_id=a.id AND p.status='approved')"

// readArtifact admits the caller to an artifact. A personal artifact is the caller's own or
// has an approved version; a group artifact never leaves its group — its members read it with
// every version, approved or not.
const readArtifact = "NOT a.deleted AND ((a.owner NOT LIKE 'group/%' AND (a.tenant_id=? OR " + approvedArtifact + "))" +
	" OR (a.owner LIKE 'group/%' AND " + artifactGroupAccess + "))"

// readVersion narrows the versions of an admitted artifact the caller sees: all of their own
// personal ones and of their group's, the approved ones of every other personal artifact.
const readVersion = "((a.owner NOT LIKE 'group/%' AND (a.tenant_id=? OR v.status='approved'))" +
	" OR (a.owner LIKE 'group/%' AND " + artifactGroupAccess + "))"

// manageArtifact admits the creator while still in the owning group and a group administrator;
// the statements that carry a platform-administrator override add it beside this predicate.
const manageArtifact = "((a.tenant_id=? AND " + artifactGroupAccess + ") OR " + groupAdminAccess + ")"

// A listing acts under one group. It holds the caller's personal artifacts, the artifacts that
// group owns and the public artifacts, and only these rows are ever filtered, searched or paged.
const listedArtifact = "NOT a.deleted AND ((a.owner NOT LIKE 'group/%' AND (a.tenant_id=? OR " + approvedArtifact + "))" +
	" OR (a.owner=? AND " + artifactGroupAccess + "))"

func scanArtifactVersion(row scanner) (api.ArtifactVersion, error) {
	var v api.ArtifactVersion
	var i importColumns
	err := row.Scan(&v.ID, &v.ArtifactID, &v.Owner, &v.Name, &v.Type, &v.Version, &v.Status, &i.status, &i.message, &i.job, &i.canRetryArchive, &v.SizeBytes)
	v.Import = i.state()
	return v, err
}

// scanArtifact reads a row of managedFields: the artifact's own columns, the managed and
// created flags, and the tenant that created the artifact.
func scanArtifact(row scanner, tenantID string) (api.Artifact, error) {
	var a api.Artifact
	var tags, owner string
	var managed, created bool
	if err := row.Scan(&a.ID, &a.Owner, &a.Name, &a.Type, &a.Description, &tags, &managed, &created, &owner); err != nil {
		return a, err
	}
	if err := json.Unmarshal([]byte(tags), &a.Tags); err != nil {
		return a, err
	}
	if a.Tags == nil {
		a.Tags = []string{}
	}
	a.Owned = managed
	a.Creator = created
	return a, nil
}

// managedFields selects the artifact columns scanArtifact reads: the artifact's own fields, the
// caller's manage permission — the creator while still in the owning group, or a group
// administrator — the creator flag, which is the creator's only while the creator is still a
// member of the owning group, and the creator tenant.
const managedFields = artifactFields + `,(
	(a.tenant_id=? AND (a.owner NOT LIKE 'group/%' OR EXISTS (
		SELECT 1 FROM group_members m WHERE a.owner=('group/' || m.group_id) AND m.tenant_id=?
	)))
	OR EXISTS (SELECT 1 FROM group_members m WHERE a.owner=('group/' || m.group_id) AND m.tenant_id=? AND m.role='admin')
) AS managed, (
	a.tenant_id=? AND (a.owner NOT LIKE 'group/%' OR EXISTS (
		SELECT 1 FROM group_members m WHERE a.owner=('group/' || m.group_id) AND m.tenant_id=?
	))
) AS created, a.tenant_id`

func (s *Store) CreateArtifact(ctx context.Context, tenantID, owner, kind, name, description string, tags []string) (api.Artifact, api.ArtifactVersion, error) {
	if tags == nil {
		tags = []string{}
	}
	a := api.Artifact{ID: uuid.NewString(), Owner: owner, Name: name, Type: kind, Description: description, Tags: tags}
	v := api.ArtifactVersion{ID: uuid.NewString(), ArtifactID: a.ID, Owner: owner, Name: name, Type: kind, Version: 1, Status: "private"}
	err := s.transaction(ctx, func(tx *sql.Tx) error {
		if err := s.insertArtifact(ctx, tx, a, tenantID); err != nil {
			return err
		}
		return s.insertArtifactVersion(ctx, tx, v.ID, a.ID, 1)
	})
	a.Versions = []api.ArtifactVersion{v}
	return a, v, err
}

// insertArtifact registers an artifact with its description and tags. A group artifact requires
// the caller's membership and an active group, and a deleted artifact keeps its name reserved.
func (s *Store) insertArtifact(ctx context.Context, tx *sql.Tx, a api.Artifact, tenantID string) error {
	group, groupOwned := strings.CutPrefix(a.Owner, "group/")
	if groupOwned {
		if err := s.guardGroupReference(ctx, tx, group); err != nil {
			return err
		}
		var status string
		if err := tx.QueryRowContext(ctx, s.bind("SELECT status FROM groups WHERE id=?"), group).Scan(&status); err != nil {
			return err
		}
		if status == "archived" {
			return api.Error{Code: "CONFLICT", Message: "group is archived"}
		}
	}
	tags := a.Tags
	if tags == nil {
		tags = []string{}
	}
	encoded, err := json.Marshal(tags)
	if err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, s.bind(`INSERT INTO artifacts(id,tenant_id,owner,name,type,description,tags_json)
		SELECT ?,?,?,?,?,?,? WHERE NOT ? OR EXISTS (SELECT 1 FROM group_members WHERE group_id=? AND tenant_id=?)
		ON CONFLICT(owner,name) DO NOTHING`), a.ID, tenantID, a.Owner, a.Name, a.Type, a.Description, string(encoded),
		groupOwned, group, tenantID)
	return artifactChanged(result, err, "artifact name is already reserved")
}

func (s *Store) insertArtifactVersion(ctx context.Context, tx *sql.Tx, id, artifactID string, version int) error {
	_, err := tx.ExecContext(ctx, s.bind("INSERT INTO artifact_versions(id,artifact_id,version,status) VALUES(?,?,?,'private')"), id, artifactID, version)
	return err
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
		next, err := s.nextArtifactVersion(ctx, tx, tenantID, id, uuid.NewString())
		v = next
		return err
	})
	return v, err
}

// nextArtifactVersion allocates the version after the latest one, counting deleted versions so
// a number is never reused. The update serializes version allocation and deletion on the
// artifact row and admits only the tenant that created the artifact of an active group: an
// archived group adds no versions.
func (s *Store) nextArtifactVersion(ctx context.Context, tx *sql.Tx, tenantID, id, newID string) (api.ArtifactVersion, error) {
	result, err := tx.ExecContext(ctx, s.bind("UPDATE artifacts SET deleted=FALSE WHERE id=? AND tenant_id=? AND NOT deleted AND "+artifactGroupAccess+
		" AND NOT (artifacts.owner LIKE 'group/%' AND EXISTS (SELECT 1 FROM groups WHERE id=SUBSTR(artifacts.owner,7) AND status='archived'))"), id, tenantID, tenantID)
	if err := artifactChanged(result, err, "artifact is unavailable"); err != nil {
		return api.ArtifactVersion{}, err
	}
	var max int
	if err := tx.QueryRowContext(ctx, s.bind("SELECT COALESCE(MAX(version),0) FROM artifact_versions WHERE artifact_id=?"), id).Scan(&max); err != nil {
		return api.ArtifactVersion{}, err
	}
	var owner, name, kind string
	if err := tx.QueryRowContext(ctx, s.bind("SELECT owner,name,type FROM artifacts WHERE id=?"), id).Scan(&owner, &name, &kind); err != nil {
		return api.ArtifactVersion{}, err
	}
	v := api.ArtifactVersion{ID: newID, ArtifactID: id, Owner: owner, Name: name, Type: kind, Version: max + 1, Status: "private"}
	return v, s.insertArtifactVersion(ctx, tx, v.ID, id, v.Version)
}

// JobArtifactSave stores the run directory a finished job retained as a new artifact version.
// The description and tags are stored when the save creates the artifact.
type JobArtifactSave struct {
	TenantID, Key, JobUID, Group, Owner, Type, Name, Source string
	Description                                             string
	Tags                                                    []string
}

// SavedJobArtifact returns the version stored under the idempotency key of a save. A key reused
// for another job or artifact is a conflict.
func (s *Store) SavedJobArtifact(ctx context.Context, save JobArtifactSave) (api.ArtifactVersion, bool, error) {
	v, err := scanArtifactVersion(s.db.QueryRowContext(ctx, s.bind("SELECT "+artifactVersionFields+artifactVersionJoin+
		" WHERE i.tenant_id=? AND i.idempotency_key=?"), save.TenantID, save.Key))
	if errors.Is(err, sql.ErrNoRows) {
		return api.ArtifactVersion{}, false, nil
	}
	if err != nil {
		return api.ArtifactVersion{}, false, err
	}
	if v.Owner != save.Owner || v.Name != save.Name || v.Type != save.Type || v.Import.JobUID != save.JobUID {
		return api.ArtifactVersion{}, true, api.Error{Code: "CONFLICT", Message: "idempotency key is already used for another save"}
	}
	return v, true, nil
}

var (
	errArtifactSaveClaimed = errors.New("a concurrent save claimed the idempotency key")
	errArtifactRegistered  = errors.New("a concurrent save registered the artifact")
)

// SaveJobArtifact allocates the next version of the caller's artifact, creating the artifact with
// version 1 when its owner has no artifact of that name, and records the import its transfer Job
// runs. Only the tenant that created an artifact adds versions to it. A retry or a concurrent
// duplicate that claimed the idempotency key first returns the version that request stored.
func (s *Store) SaveJobArtifact(ctx context.Context, save JobArtifactSave) (api.ArtifactVersion, error) {
	v := api.ArtifactVersion{ID: uuid.NewString(), Owner: save.Owner, Name: save.Name, Type: save.Type, Status: "private"}
	var err error
	// A concurrent save may register the artifact first; the next attempt adds a version to it.
	for range 3 {
		err = s.transaction(ctx, func(tx *sql.Tx) error { return s.saveJobArtifact(ctx, tx, &v, save) })
		if !errors.Is(err, errArtifactRegistered) {
			break
		}
	}
	if err == nil {
		v.Import = &api.ArtifactImportState{Status: "importing", JobUID: save.JobUID}
		return v, nil
	}
	if !errors.Is(err, errArtifactSaveClaimed) {
		return api.ArtifactVersion{}, err
	}
	// The save that claimed the key committed before this transaction rolled back.
	stored, found, err := s.SavedJobArtifact(ctx, save)
	if err == nil && !found {
		err = errArtifactSaveClaimed
	}
	return stored, err
}

func (s *Store) saveJobArtifact(ctx context.Context, tx *sql.Tx, v *api.ArtifactVersion, save JobArtifactSave) error {
	if err := s.guardGroupReference(ctx, tx, save.Group); err != nil {
		return err
	}
	var artifactID, creator, kind string
	err := tx.QueryRowContext(ctx, s.bind("SELECT id,tenant_id,type FROM artifacts WHERE owner=? AND name=?"), save.Owner, save.Name).Scan(&artifactID, &creator, &kind)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		artifactID = uuid.NewString()
		if err := s.insertArtifact(ctx, tx, api.Artifact{ID: artifactID, Owner: save.Owner, Name: save.Name, Type: save.Type,
			Description: save.Description, Tags: save.Tags}, save.TenantID); err != nil {
			if s.artifactRegistered(ctx, tx, save) {
				return errArtifactRegistered
			}
			return err
		}
		v.ArtifactID, v.Version = artifactID, 1
		err = s.insertArtifactVersion(ctx, tx, v.ID, artifactID, 1)
	case err != nil:
		return err
	case kind != save.Type:
		return api.Error{Code: "CONFLICT", Message: "artifact name is already reserved"}
	case creator != save.TenantID:
		return api.Error{Code: "FORBIDDEN", Message: "artifact " + save.Owner + "/" + save.Name + " is not writable by this tenant"}
	default:
		*v, err = s.nextArtifactVersion(ctx, tx, save.TenantID, artifactID, v.ID)
	}
	if err != nil {
		return err
	}
	// The claim comes last so that it rolls back with a failed allocation and the key stays usable.
	result, err := tx.ExecContext(ctx, s.bind(`INSERT INTO artifact_imports
		(version_id,tenant_id,group_id,source,job_uid,idempotency_key,phase,origin,created_at)
		VALUES (?,?,?,?,?,?, 'importing','manual',?) ON CONFLICT (tenant_id,idempotency_key) DO NOTHING`),
		v.ID, save.TenantID, save.Group, save.Source, save.JobUID, save.Key, time.Now().Unix())
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err == nil && n == 0 {
		return errArtifactSaveClaimed
	}
	return err
}

// artifactRegistered reports whether a committed artifact already holds the name a save names.
func (s *Store) artifactRegistered(ctx context.Context, tx *sql.Tx, save JobArtifactSave) bool {
	var id string
	return tx.QueryRowContext(ctx, s.bind("SELECT id FROM artifacts WHERE owner=? AND name=?"), save.Owner, save.Name).Scan(&id) == nil
}

// ArtifactImport is an import whose transfer Job the reconciler drives.
type ArtifactImport struct {
	api.ArtifactVersion
	TenantID      string
	Namespace     string
	Group         string
	Source        string
	CreatedAt     time.Time
	RecoveryUntil int64
}

func (s *Store) ArtifactImports(ctx context.Context) ([]ArtifactImport, error) {
	rows, err := s.db.QueryContext(ctx, s.bind("SELECT "+artifactVersionFields+",i.tenant_id,t.namespace,i.group_id,i.source,i.created_at,i.recovery_until"+artifactVersionJoin+
		" JOIN tenants t ON t.id=i.tenant_id WHERE NOT a.deleted AND i.phase='importing' ORDER BY a.owner,a.name,v.version"))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ArtifactImport{}
	for rows.Next() {
		var c ArtifactImport
		var i importColumns
		var created int64
		if err := rows.Scan(&c.ID, &c.ArtifactID, &c.Owner, &c.Name, &c.Type, &c.Version, &c.Status, &i.status, &i.message, &i.job, &i.canRetryArchive, &c.SizeBytes,
			&c.TenantID, &c.Namespace, &c.Group, &c.Source, &created, &c.RecoveryUntil); err != nil {
			return nil, err
		}
		c.CreatedAt = time.Unix(created, 0)
		out = append(out, c)
	}
	return out, rows.Err()
}

// FinishArtifactImport records how the import Job of a version that is still importing ended.
// size is the bytes the transfer walked when the store has no better source: an archive import
// takes the uploaded object's size from its upload row instead.
func (s *Store) FinishArtifactImport(ctx context.Context, versionID string, success bool, failure string, size int64) error {
	return s.finishArtifactImport(ctx, versionID, "", success, failure, size)
}

func (s *Store) FinishArtifactImportSource(ctx context.Context, versionID, source string, success bool, failure string, size int64) error {
	return s.finishArtifactImport(ctx, versionID, source, success, failure, size)
}

func (s *Store) finishArtifactImport(ctx context.Context, versionID, source string, success bool, failure string, size int64) error {
	status := "imported"
	if !success {
		status = "failed"
	}
	if _, err := s.db.ExecContext(ctx, s.bind("UPDATE artifact_imports SET phase=?,error=? WHERE version_id=? AND phase='importing' AND (?='' OR source=?)"), status, failure, versionID, source, source); err != nil {
		return err
	}
	if !success {
		return nil
	}
	// Both archive success paths reach here, so the upload row's compressed size covers every
	// archive import; a direct import carries the size its Job reported. A retry whose target
	// existed walked nothing and reports zero, which keeps the size already recorded.
	_, err := s.db.ExecContext(ctx, s.bind(`UPDATE artifact_versions SET size_bytes=COALESCE((
		SELECT u.size_bytes FROM artifact_imports i JOIN artifact_uploads u ON 'upload:' || u.id=i.idempotency_key
		WHERE i.version_id=artifact_versions.id),CASE WHEN ?<>0 THEN ? ELSE size_bytes END) WHERE id=?`),
		size, size, versionID)
	return err
}

// DeleteArtifact withdraws an artifact once no copy or import is transferring its versions. The
// artifact row is locked and marked in one statement and the transfers are read in the next: on
// PostgreSQL a re-checked WHERE clause keeps the snapshot of its statement, so a delete that
// waited for a save would otherwise miss the import the save committed meanwhile.
func (s *Store) DeleteArtifact(ctx context.Context, tenantID, id string, admin bool) error {
	return s.transaction(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, s.bind(`UPDATE artifacts AS a SET deleted=TRUE WHERE a.id=? AND NOT a.deleted
			AND (`+manageArtifact+` OR ?)`), id, tenantID, tenantID, tenantID, admin)
		if err := artifactChanged(result, err, "artifact is unavailable"); err != nil {
			return err
		}
		var transferring bool
		if err := tx.QueryRowContext(ctx, s.bind(`SELECT EXISTS (SELECT 1 FROM artifact_versions WHERE artifact_id=? AND status='copying')
			OR EXISTS (SELECT 1 FROM artifact_imports i JOIN artifact_versions v ON v.id=i.version_id WHERE v.artifact_id=?
			AND i.phase IN ('awaiting_upload','importing','recovery_paused'))`),
			id, id).Scan(&transferring); err != nil {
			return err
		}
		if transferring {
			return api.Error{Code: "CONFLICT", Message: "artifact is unavailable or has a transfer in progress"}
		}
		return nil
	})
}

// Artifacts returns one page of the listing that acts under a group the caller belongs to,
// each artifact with the versions the caller may see, and the number of artifacts that match.
// A visibility, a type, a name and a tag narrow these rows before they are counted, ordered and
// paged, so anything outside the listing is never returned, matched or counted.
func (s *Store) Artifacts(ctx context.Context, tenantID, groupID string, opt api.ArtifactListOptions) ([]api.Artifact, int, error) {
	where := " WHERE " + listedArtifact
	// listedArtifact names the caller twice — creator or public reader, then group member — and
	// the acting group between them.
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
	rows, err := s.db.QueryContext(ctx, s.bind("SELECT "+managedFields+" FROM artifacts a"+where+
		" ORDER BY a.owner,a.name,a.id LIMIT ? OFFSET ?"), append([]any{tenantID, tenantID, tenantID, tenantID, tenantID}, append(args, opt.Limit, opt.Offset)...)...)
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

// ReadableArtifactVersion returns one version the caller may read, with its import recorded. A
// platform administrator reads any version that is not deleted: the approval page previews the
// files of a version that is still pending.
func (s *Store) ReadableArtifactVersion(ctx context.Context, tenantID, id string, admin bool) (api.ArtifactVersion, error) {
	// readArtifact and readVersion each name the caller twice: as the creator and as a member
	// of the owning group; the two booleans admit a platform administrator.
	return scanArtifactVersion(s.db.QueryRowContext(ctx, s.bind("SELECT "+artifactVersionFields+artifactVersionJoin+
		" WHERE v.id=? AND ("+readArtifact+" OR ?) AND ("+readVersion+" OR ?) AND (i.phase IS NULL OR i.phase='imported')"),
		id, tenantID, tenantID, admin, tenantID, tenantID, admin))
}

// ArtifactCreatorNamespace returns the namespace of the tenant that created a version's
// artifact, whose private claim holds the version's data.
func (s *Store) ArtifactCreatorNamespace(ctx context.Context, versionID string) (string, error) {
	var namespace string
	err := s.db.QueryRowContext(ctx, s.bind("SELECT t.namespace FROM artifact_versions v"+
		" JOIN artifacts a ON a.id=v.artifact_id AND NOT v.deleted JOIN tenants t ON t.id=a.tenant_id WHERE v.id=?"), versionID).Scan(&namespace)
	return namespace, err
}

// Artifact returns by ID one artifact the caller may read, inside or outside the listing of
// any one group, or sql.ErrNoRows.
func (s *Store) Artifact(ctx context.Context, tenantID, id string) (api.Artifact, error) {
	a, err := scanArtifact(s.db.QueryRowContext(ctx, s.bind("SELECT "+managedFields+" FROM artifacts a WHERE a.id=? AND "+readArtifact),
		tenantID, tenantID, tenantID, tenantID, tenantID, id, tenantID, tenantID), tenantID)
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
	args = append(args, tenantID, tenantID)
	rows, err := s.db.QueryContext(ctx, s.bind("SELECT "+artifactVersionFields+artifactVersionJoin+" WHERE a.id IN ("+
		strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")+") AND "+readVersion+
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

// UpdateArtifact changes the description or tags of an artifact its creator or its group's
// administrator can still reach, and returns the artifact. An omitted field keeps its value and
// empty tags remove every tag.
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
	result, err := s.db.ExecContext(ctx, s.bind("UPDATE artifacts AS a SET description=COALESCE(?,description),tags_json=COALESCE(?,tags_json)"+
		" WHERE a.id=? AND NOT a.deleted AND "+manageArtifact), p.Description, tags, id, tenantID, tenantID, tenantID)
	if err := artifactChanged(result, err, "artifact is unavailable"); err != nil {
		return api.Artifact{}, err
	}
	return s.Artifact(ctx, tenantID, id)
}
func (s *Store) ArtifactBinding(ctx context.Context, namespace, owner, name string, version int, private bool) (api.ArtifactVersion, error) {
	return scanArtifactVersion(s.db.QueryRowContext(ctx, s.bind("SELECT "+artifactVersionFields+artifactVersionJoin+
		" JOIN tenants t ON t.id=a.tenant_id WHERE NOT a.deleted AND a.name=? AND v.version=? AND (i.phase IS NULL OR i.phase='imported')"+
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
		result, err := tx.ExecContext(ctx, s.bind(`UPDATE artifacts AS a SET deleted=FALSE WHERE a.id=? AND NOT a.deleted
			AND NOT (a.owner LIKE 'group/%' AND EXISTS (SELECT 1 FROM groups WHERE id=SUBSTR(a.owner,7) AND status='archived'))
			AND (`+manageArtifact+` OR (? AND a.owner NOT LIKE 'group/%'))`), id, tenantID, tenantID, tenantID, admin)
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
		// The publication Job reads the private directory, which holds complete data only after its import succeeded.
		if v.Import != nil && v.Import.Status != "imported" {
			message := "the version's import is still running"
			if v.Import.Status == "failed" {
				message = "the version's import failed"
			}
			return api.Error{Code: "CONFLICT", Message: message}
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
		var i importColumns
		if err := rows.Scan(&c.ID, &c.ArtifactID, &c.Owner, &c.Name, &c.Type, &c.Version, &c.Status, &i.status, &i.message, &i.job, &i.canRetryArchive, &c.SizeBytes,
			&c.Namespace, &c.Predecessor, &c.Attempt); err != nil {
			return nil, err
		}
		c.Import = i.state()
		out = append(out, c)
	}
	return out, rows.Err()
}

// FinishArtifactCopy records how a publication copy ended and stores the bytes the copy
// walked; a retried copy whose target existed walked nothing and keeps the recorded size.
func (s *Store) FinishArtifactCopy(ctx context.Context, id string, attempt int, success bool, size int64) error {
	status := "failed"
	if success {
		status = "approved"
	}
	_, err := s.db.ExecContext(ctx, s.bind("UPDATE artifact_versions SET status=?,size_bytes=CASE WHEN ?>0 THEN ? ELSE size_bytes END WHERE id=? AND copy_attempt=? AND status='copying'"),
		status, size, size, id, attempt)
	return err
}

// WithdrawArtifactVersion returns a pending or rejected publication request to private. The
// lifecycle changes are status changes: published files stay where they are until the artifact
// is deleted, and nothing is pulled from under a running workload.
func (s *Store) WithdrawArtifactVersion(ctx context.Context, tenantID, id string, version int) (api.ArtifactVersion, error) {
	var v api.ArtifactVersion
	err := s.transaction(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, s.bind("UPDATE artifact_versions SET status='private' WHERE version=? AND status IN ('pending_approval','rejected')"+
			" AND artifact_id IN (SELECT a.id FROM artifacts a WHERE a.id=? AND NOT a.deleted AND "+manageArtifact+")"),
			version, id, tenantID, tenantID, tenantID)
		if err := artifactChanged(result, err, "artifact version is unavailable"); err != nil {
			return err
		}
		v, err = scanArtifactVersion(tx.QueryRowContext(ctx, s.bind("SELECT "+artifactVersionFields+artifactVersionJoin+
			" WHERE a.id=? AND v.version=?"), id, version))
		return err
	})
	return v, err
}

// UnpublishArtifact returns every approved version of the artifact to private. Its published
// files stay on the shared claim, where mounts of running workloads keep serving them. A
// platform admin may unpublish any artifact, like deleting it.
func (s *Store) UnpublishArtifact(ctx context.Context, tenantID, id string, admin bool) error {
	result, err := s.db.ExecContext(ctx, s.bind("UPDATE artifact_versions SET status='private' WHERE status='approved' AND deleted=FALSE"+
		" AND artifact_id IN (SELECT a.id FROM artifacts a WHERE a.id=? AND NOT a.deleted AND ("+manageArtifact+" OR ?))"),
		id, tenantID, tenantID, tenantID, admin)
	return artifactChanged(result, err, "artifact is unavailable")
}

// DeleteArtifactVersion soft-deletes a private, failed or rejected version, never an approved
// or copying one. An import that is still running or an upload whose staging objects the sweep
// has not cleaned yet refuse the deletion, and a soft-deleted version's number is never reused.
// No file is removed.
func (s *Store) DeleteArtifactVersion(ctx context.Context, tenantID, id string, version int) error {
	result, err := s.db.ExecContext(ctx, s.bind(`UPDATE artifact_versions SET deleted=TRUE WHERE deleted=FALSE
		AND version=? AND status IN ('private','failed','rejected')
		AND artifact_id IN (SELECT a.id FROM artifacts a WHERE a.id=? AND NOT a.deleted AND `+manageArtifact+`)
		AND NOT EXISTS (SELECT 1 FROM artifact_imports i WHERE i.version_id=artifact_versions.id AND i.phase IN ('awaiting_upload','importing','recovery_paused'))
		AND NOT EXISTS (SELECT 1 FROM artifact_uploads u WHERE u.version_id=artifact_versions.id AND NOT u.cleaned)`),
		version, id, tenantID, tenantID, tenantID)
	return artifactChanged(result, err, "artifact version is unavailable")
}
