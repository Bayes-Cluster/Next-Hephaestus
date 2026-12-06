package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"github.com/google/uuid"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/jmoiron/sqlx"
	_ "modernc.org/sqlite"
)

type Store struct {
	events           eventSignals
	db               *sql.DB
	lockDB           *sql.DB
	postgres         bool
	avatarUploads    sync.Map // tenant ID to upload completion channel
	groupSubmissions sync.Mutex
}

func Open(ctx context.Context, driver, dsn string) (*Store, error) {
	postgres := driver == "postgres"
	switch driver {
	case "postgres":
		driver = "pgx"
	case "sqlite":
		separator := "?"
		if strings.Contains(dsn, "?") {
			separator = "&"
		}
		dsn += separator + "_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)"
	default:
		return nil, errors.New("unsupported storage driver")
	}
	db, err := sql.Open(driver, dsn)
	if err != nil {
		return nil, err
	}
	s := &Store{db: db, postgres: postgres}
	if !postgres {
		db.SetMaxOpenConns(1)
	}
	if err := s.transaction(ctx, func(tx *sql.Tx) error {
		if postgres {
			if _, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(703046421)"); err != nil {
				return err
			}
		}
		for _, query := range migrations {
			if _, err := tx.ExecContext(ctx, query); err != nil {
				return err
			}
		}
		if err := migrateTenantColumns(ctx, tx, "tenant-default-group", "default_group_id TEXT REFERENCES groups(id)"); err != nil {
			return err
		}
		if err := migrateColumns(ctx, tx, "group-names", "groups", "display_name TEXT NOT NULL DEFAULT ''", "description TEXT NOT NULL DEFAULT ''"); err != nil {
			return err
		}
		if err := migrateColumns(ctx, tx, "group-status", "groups", "status TEXT NOT NULL DEFAULT 'active'"); err != nil {
			return err
		}
		if err := migrateColumns(ctx, tx, "artifact-version-size", "artifact_versions", "size_bytes BIGINT NOT NULL DEFAULT 0"); err != nil {
			return err
		}
		if err := migrateColumns(ctx, tx, "artifact-version-deleted", "artifact_versions", "deleted BOOLEAN NOT NULL DEFAULT FALSE"); err != nil {
			return err
		}
		// job_history.revision was written empty and read nowhere.
		if err := s.dropColumn(ctx, tx, "job_history", "revision"); err != nil {
			return err
		}
		// A group from before display names is shown by the ID it keeps.
		if _, err := tx.ExecContext(ctx, "UPDATE groups SET display_name=id WHERE display_name=''"); err != nil {
			return err
		}
		// Group IDs whose audit trail records a deletion are retired: a new group never takes
		// the ID again. The rows carry the deletion date from the audit entry, and live IDs of
		// groups deleted before the table existed are excluded so their reuse stays possible.
		if _, err := tx.ExecContext(ctx, `INSERT INTO retired_group_ids (group_id,retired_at)
			SELECT target,MAX(created_at) FROM audit_logs WHERE action='group.delete'
			AND target NOT IN (SELECT id FROM groups) GROUP BY target ON CONFLICT DO NOTHING`); err != nil {
			return err
		}
		if err := migrateTenantColumns(ctx, tx, "tenant-storage", "max_storage TEXT NOT NULL DEFAULT ''", "max_volumes BIGINT"); err != nil {
			return err
		}
		if err := migrateTenantColumns(ctx, tx, "tenant-avatar",
			"avatar_seed TEXT NOT NULL DEFAULT ''",
			"avatar_source TEXT NOT NULL DEFAULT '' CHECK (avatar_source IN ('','gravatar','notionists'))",
			"avatar_gitea_synced BOOLEAN NOT NULL DEFAULT FALSE",
			"avatar_png TEXT NOT NULL DEFAULT ''"); err != nil {
			return err
		}
		if err := migrateColumns(ctx, tx, "runtime-settings", "platform_settings", "value_json TEXT"); err != nil {
			return err
		}
		if err := s.upgradeArtifactImportStates(ctx, tx); err != nil {
			return fmt.Errorf("upgrade artifact import states: %w", err)
		}
		if _, err := tx.ExecContext(ctx, "CREATE INDEX IF NOT EXISTS artifact_imports_phase ON artifact_imports (phase)"); err != nil {
			return err
		}
		if err := migrateColumns(ctx, tx, "artifact-metadata", "artifacts",
			"description TEXT NOT NULL DEFAULT ''", "tags_json TEXT NOT NULL DEFAULT '[]'"); err != nil {
			return err
		}
		if err := migrateColumns(ctx, tx, "job-metric-status", "job_metric_cursors",
			"status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('complete','pending','failed'))"); err != nil {
			return err
		}
		return s.migrateEvents(ctx, tx)
	}); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate storage: %w", err)
	}
	if postgres {
		s.lockDB, err = sql.Open(driver, dsn)
		if err != nil {
			db.Close()
			return nil, err
		}
		s.lockDB.SetMaxOpenConns(8)
	}
	return s, nil
}

func (s *Store) Close() error {
	if s.lockDB != nil {
		return errors.Join(s.lockDB.Close(), s.db.Close())
	}
	return s.db.Close()
}

type advisoryTxKey struct{ store *Store }

// WithTenantStorageLock serializes PVC changes and workload submissions across server replicas.
func (s *Store) WithTenantStorageLock(ctx context.Context, namespace string, run func() error) error {
	if !s.postgres {
		return run()
	}
	return s.withAdvisoryLock(ctx, "heph:storage:"+namespace, func(context.Context) error { return run() })
}

// WithGroupSubmissionLock serializes submissions with group deletion and membership changes.
func (s *Store) WithGroupSubmissionLock(ctx context.Context, id string, run func(context.Context) error) error {
	if !s.postgres {
		s.groupSubmissions.Lock()
		defer s.groupSubmissions.Unlock()
		if err := ctx.Err(); err != nil {
			return err
		}
		return run(ctx)
	}
	return s.withAdvisoryLock(ctx, "heph:group:"+id, run)
}

func (s *Store) withAdvisoryLock(ctx context.Context, key string, run func(context.Context) error) error {
	// Lock holders and waiters use a separate pool so callbacks can always
	// acquire business connections. Nested locks share the outer transaction.
	ctxKey := advisoryTxKey{s}
	tx, nested := ctx.Value(ctxKey).(*sql.Tx)
	if !nested {
		var err error
		tx, err = s.lockDB.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		ctx = context.WithValue(ctx, ctxKey, tx)
	}
	if _, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1, 0))", key); err != nil {
		return err
	}
	if err := run(ctx); err != nil || nested {
		return err
	}
	return tx.Commit()
}

// bind translates placeholders in static queries that contain no '?' literals.
func (s *Store) bind(query string) string {
	if !s.postgres {
		return query
	}
	return sqlx.Rebind(sqlx.DOLLAR, query)
}

func (s *Store) transaction(ctx context.Context, run func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	defer s.events.finish(tx, false)
	if err := run(tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.events.finish(tx, true)
	return nil
}

const tenantFields = `id,issuer,COALESCE(subject,''),username,email,namespace,auth_source,gitea_source_id,status,role,isolation_profile,created_at,last_seen_at,max_storage,max_volumes,avatar_seed,avatar_source,avatar_gitea_synced,avatar_png<>'',
	COALESCE((SELECT enabled FROM platform_settings WHERE name='approval_exempt:' || tenants.id), FALSE)`

type scanner interface{ Scan(...any) error }

func scanTenant(row scanner) (api.AdminTenantInfo, error) {
	var t api.AdminTenantInfo
	var created int64
	var last sql.NullInt64
	var hasAvatarPNG bool
	err := row.Scan(&t.ID, &t.Issuer, &t.Subject, &t.Username, &t.Email, &t.Namespace, &t.AuthSource, &t.GiteaSourceID, &t.Status, &t.Role, &t.IsolationProfile, &created, &last, &t.MaxStorage, &t.MaxVolumes, &t.AvatarSeed, &t.AvatarSource, &t.AvatarGiteaSynced, &hasAvatarPNG, &t.PublicApprovalExempt)
	if err != nil {
		return t, err
	}
	t.CreatedAt = time.Unix(created, 0).UTC()
	if hasAvatarPNG && t.AvatarSource == "gravatar" {
		t.AvatarURL = "/api/v1/tenants/" + t.ID + "/avatar"
	}
	t.LastSeenAt = nullableTime(last)
	return t, nil
}

func nullableTime(v sql.NullInt64) *time.Time {
	if !v.Valid {
		return nil
	}
	t := time.Unix(v.Int64, 0).UTC()
	return &t
}

func (s *Store) Tenant(ctx context.Context, id string) (api.AdminTenantInfo, error) {
	t, err := scanTenant(s.db.QueryRowContext(ctx, s.bind("SELECT "+tenantFields+" FROM tenants WHERE id=?"), id))
	if err == nil {
		err = s.ensureAvatarSeed(ctx, &t)
	}
	return t, err
}

func (s *Store) TenantByNamespace(ctx context.Context, namespace string) (api.AdminTenantInfo, error) {
	t, err := scanTenant(s.db.QueryRowContext(ctx, s.bind("SELECT "+tenantFields+" FROM tenants WHERE namespace=?"), namespace))
	if err == nil {
		err = s.ensureAvatarSeed(ctx, &t)
	}
	return t, err
}

func (s *Store) Tenants(ctx context.Context) ([]api.AdminTenantInfo, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+tenantFields+" FROM tenants ORDER BY username,id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []api.AdminTenantInfo{}
	for rows.Next() {
		t, err := scanTenant(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	for i := range out {
		if err := s.ensureAvatarSeed(ctx, &out[i]); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (s *Store) UpsertIdentity(ctx context.Context, u api.UserInfo, approve, admin bool, sourceID *int64) (result api.AdminTenantInfo, err error) {
	status, role := "pending_approval", "member"
	if approve || admin {
		status = "active"
	}
	if admin {
		role = "admin"
	}
	source := "external_sso"
	var sourceNumber int64
	if sourceID != nil {
		sourceNumber = *sourceID
		if sourceNumber == 0 {
			source = "local"
		}
	}
	now := time.Now().Unix()
	seed, err := newAvatarSeed()
	if err != nil {
		return result, err
	}
	err = s.transaction(ctx, func(tx *sql.Tx) error {
		// In generic OIDC mode a verified email can claim a matching pre-provisioned row.
		if sourceID != nil && *sourceID == 0 || sourceID == nil && u.EmailVerified && u.Email != "" {
			query := "UPDATE tenants SET subject=?,auth_source=? WHERE issuer=? AND username=? AND subject IS NULL AND auth_source='local' AND NOT EXISTS (SELECT 1 FROM tenants WHERE issuer=? AND subject=?)"
			args := []any{u.Subject, source, u.Issuer, u.Username, u.Issuer, u.Subject}
			if sourceID == nil {
				query += " AND LOWER(email)=LOWER(?)"
				args = append(args, u.Email)
			}
			if _, err := tx.ExecContext(ctx, s.bind(query), args...); err != nil {
				return err
			}
		}
		id := uuid.NewString()
		selectIdentity := s.bind("SELECT " + tenantFields + " FROM tenants WHERE issuer=? AND subject=?")
		for _, ns := range []string{"u-" + u.Username, "u-" + id} {
			if _, err := tx.ExecContext(ctx, s.bind("INSERT INTO tenants (id,issuer,subject,username,email,namespace,auth_source,gitea_source_id,status,role,created_at,last_seen_at,avatar_seed) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT DO NOTHING"), id, u.Issuer, u.Subject, u.Username, u.Email, ns, source, sourceNumber, status, role, now, now, seed); err != nil {
				return err
			}
			// Returning logins only ever raise role and status so a name added
			// to the admin lists later still bootstraps, a suspension is never
			// lifted by configuration, and manual grants survive.
			if _, err := tx.ExecContext(ctx, s.bind("UPDATE tenants SET username=?,email=?,last_seen_at=?,auth_source=CASE WHEN ? THEN ? ELSE auth_source END,gitea_source_id=CASE WHEN ? THEN ? ELSE gitea_source_id END,avatar_seed=CASE WHEN avatar_seed='' THEN ? ELSE avatar_seed END,status=CASE WHEN ? AND status<>'suspended' THEN 'active' ELSE status END,role=CASE WHEN role='member' AND ? THEN 'admin' ELSE role END WHERE issuer=? AND subject=?"), u.Username, u.Email, now, sourceID != nil, source, sourceID != nil, sourceNumber, seed, approve || admin, admin, u.Issuer, u.Subject); err != nil {
				return err
			}
			result, err = scanTenant(tx.QueryRowContext(ctx, selectIdentity, u.Issuer, u.Subject))
			if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		return err
	})
	return
}

func (s *Store) Preprovision(ctx context.Context, t api.AdminTenantInfo, actor string) (api.AdminTenantInfo, error) {
	t.ID = uuid.NewString()
	seed, err := newAvatarSeed()
	if err != nil {
		return t, err
	}
	err = s.transaction(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, s.bind("INSERT INTO tenants (id,issuer,username,email,namespace,auth_source,status,role,created_at,avatar_seed) VALUES (?,?,?,?,?,'local','active',?,?,?)"), t.ID, t.Issuer, t.Username, t.Email, t.Namespace, t.Role, time.Now().Unix(), seed)
		if err != nil {
			return err
		}
		return s.audit(ctx, tx, actor, "user.create", t.ID, "{}")
	})
	if err != nil {
		return t, err
	}
	return s.Tenant(ctx, t.ID)
}

func (s *Store) Patch(ctx context.Context, id string, p api.TenantPatch, actor string) (t api.AdminTenantInfo, err error) {
	err = s.transaction(ctx, func(tx *sql.Tx) error {
		revoke := false
		if p.Role != nil || p.Status != nil && *p.Status == "suspended" {
			query := "SELECT role,status FROM tenants WHERE id=?"
			if s.postgres {
				query += " FOR NO KEY UPDATE"
			}
			var role, status string
			if err := tx.QueryRowContext(ctx, s.bind(query), id).Scan(&role, &status); err != nil {
				return err
			}
			revoke = p.Role != nil && *p.Role != role || p.Status != nil && *p.Status == "suspended" && status != "suspended"
		}
		_, err := tx.ExecContext(ctx, s.bind(`UPDATE tenants SET status=COALESCE(?,status),role=COALESCE(?,role),isolation_profile=COALESCE(?,isolation_profile),
			max_storage=COALESCE(?,max_storage),max_volumes=CASE WHEN ? THEN NULL ELSE COALESCE(?,max_volumes) END WHERE id=?`),
			p.Status, p.Role, p.IsolationProfile, p.MaxStorage, p.ResetMaxVolumes, p.MaxVolumes, id)
		if err != nil {
			return err
		}
		t, err = scanTenant(tx.QueryRowContext(ctx, s.bind("SELECT "+tenantFields+" FROM tenants WHERE id=?"), id))
		if err != nil {
			return err
		}
		if revoke {
			if _, err := tx.ExecContext(ctx, s.bind("DELETE FROM sessions WHERE tenant_id=?"), id); err != nil {
				return err
			}
		}
		detail, err := json.Marshal(p)
		if err != nil {
			return err
		}
		return s.audit(ctx, tx, actor, "tenant.update", id, string(detail))
	})
	return
}

func (s *Store) audit(ctx context.Context, tx *sql.Tx, actor, action, target, detail string) error {
	_, err := tx.ExecContext(ctx, s.bind("INSERT INTO audit_logs (id,actor,action,target,detail_json,created_at) VALUES (?,?,?,?,?,?)"), uuid.NewString(), actor, action, target, detail, time.Now().Unix())
	return err
}

// likeEscape makes text literal for LIKE, whose escape character is '!'.
func likeEscape(text string) string {
	return strings.NewReplacer("!", "!!", "%", "!%", "_", "!_").Replace(text)
}

// likeContains is the LIKE pattern for text that contains the given text.
func likeContains(text string) string { return "%" + likeEscape(text) + "%" }

func (s *Store) Audit(ctx context.Context, actor, action, target, detail string) error {
	return s.transaction(ctx, func(tx *sql.Tx) error { return s.audit(ctx, tx, actor, action, target, detail) })
}

func (s *Store) SuspendUsers(ctx context.Context, ids []string, actor, name string) error {
	return s.transaction(ctx, func(tx *sql.Tx) error {
		for _, id := range ids {
			if _, err := tx.ExecContext(ctx, s.bind("UPDATE tenants SET status='suspended' WHERE id=?"), id); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, s.bind("DELETE FROM sessions WHERE tenant_id=?"), id); err != nil {
				return err
			}
		}
		return s.audit(ctx, tx, actor, "user.delete", name, "{}")
	})
}

func (s *Store) AuditPage(ctx context.Context, limit, offset int, search string) ([]api.AuditEntry, int, error) {
	where := ""
	var args []any
	if term := strings.TrimSpace(search); term != "" {
		pattern := likeContains(term)
		where = " WHERE LOWER(actor) LIKE LOWER(?) ESCAPE '!' OR LOWER(action) LIKE LOWER(?) ESCAPE '!' OR LOWER(target) LIKE LOWER(?) ESCAPE '!' OR LOWER(detail_json) LIKE LOWER(?) ESCAPE '!'"
		args = []any{pattern, pattern, pattern, pattern}
	}
	var total int
	if err := s.db.QueryRowContext(ctx, s.bind("SELECT COUNT(*) FROM audit_logs"+where), args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := s.db.QueryContext(ctx, s.bind("SELECT id,actor,action,target,detail_json,created_at FROM audit_logs"+where+" ORDER BY created_at DESC,id LIMIT ? OFFSET ?"), append(args, limit, offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	entries := []api.AuditEntry{}
	for rows.Next() {
		var a api.AuditEntry
		var created int64
		if err := rows.Scan(&a.ID, &a.Actor, &a.Action, &a.Target, &a.Detail, &created); err != nil {
			return nil, 0, err
		}
		a.CreatedAt = time.Unix(created, 0).UTC()
		entries = append(entries, a)
	}
	return entries, total, rows.Err()
}
