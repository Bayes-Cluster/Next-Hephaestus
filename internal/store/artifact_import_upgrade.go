package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// upgradeArtifactImportStates rebuilds artifact_imports with the explicit phase and origin
// columns. Earlier rows carry their state in sentinels: the source names an awaiting upload
// ('archive-pending') or the confirmed archive ('archive:...'), a paused recovery is a
// recovery_until of -1, and a status of 'importing' means awaiting, importing or paused.
//
// The rebuild follows the in-repo precedent for durable rows and has no rollback path
// (AGENTS.md rule 1): an old binary cannot start against the rebuilt table, because its base
// list still creates the status index, so roll forward.
func (s *Store) upgradeArtifactImportStates(ctx context.Context, tx *sql.Tx) error {
	phase := "SELECT COUNT(*) FROM pragma_table_info('artifact_imports') WHERE name='phase'"
	if s.postgres {
		phase = "SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='artifact_imports' AND column_name='phase'"
	}
	var built int
	if err := tx.QueryRowContext(ctx, phase).Scan(&built); err != nil {
		return err
	}
	if built > 0 {
		return nil
	}
	// A database from before the archive-recovery migration has no recovery_until column yet;
	// the copy below reads it, so retire that migration into the rebuild.
	recovery := "SELECT COUNT(*) FROM pragma_table_info('artifact_imports') WHERE name='recovery_until'"
	if s.postgres {
		recovery = "SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='artifact_imports' AND column_name='recovery_until'"
	}
	var hasRecovery int
	if err := tx.QueryRowContext(ctx, recovery).Scan(&hasRecovery); err != nil {
		return err
	}
	if hasRecovery == 0 {
		if _, err := tx.ExecContext(ctx, s.bind("ALTER TABLE artifact_imports ADD COLUMN recovery_until BIGINT NOT NULL DEFAULT 0")); err != nil {
			return err
		}
	}
	// The origin classifies by source, not by the idempotency-key prefix: a job save's
	// client-chosen key may start with the upload prefix, and only the archive sources are
	// uploads. The phase reads a waiting upload before the old status fallback, so an
	// awaiting row never becomes an importing one with an empty source.
	stmts := []string{
		`CREATE TABLE artifact_imports_new (
			version_id TEXT PRIMARY KEY REFERENCES artifact_versions(id), tenant_id TEXT NOT NULL REFERENCES tenants(id),
			group_id TEXT NOT NULL, source TEXT NOT NULL DEFAULT '', job_uid TEXT NOT NULL DEFAULT '', idempotency_key TEXT NOT NULL,
			phase TEXT NOT NULL CHECK (phase IN ('awaiting_upload','importing','recovery_paused','imported','failed')),
			origin TEXT NOT NULL CHECK (origin IN ('upload','manual')), error TEXT NOT NULL DEFAULT '',
			created_at BIGINT NOT NULL, recovery_until BIGINT NOT NULL DEFAULT 0, UNIQUE (tenant_id,idempotency_key))`,
		`INSERT INTO artifact_imports_new
			SELECT version_id,tenant_id,group_id,
				CASE WHEN source='archive-pending' THEN '' ELSE source END,
				job_uid,idempotency_key,
				CASE WHEN recovery_until=-1 THEN 'recovery_paused'
					WHEN source='archive-pending' AND status='importing' THEN 'awaiting_upload'
					ELSE status END,
				CASE WHEN source='archive-pending' OR source LIKE 'archive:%' THEN 'upload' ELSE 'manual' END,
				error,created_at,CASE WHEN recovery_until=-1 THEN 0 ELSE recovery_until END
			FROM artifact_imports`,
		`DROP TABLE artifact_imports`,
		`ALTER TABLE artifact_imports_new RENAME TO artifact_imports`,
	}
	for _, stmt := range stmts {
		if _, err := tx.ExecContext(ctx, s.bind(stmt)); err != nil {
			return fmt.Errorf("%s: %w", firstLine(stmt), err)
		}
	}
	return nil
}

func firstLine(stmt string) string {
	if i := strings.IndexByte(stmt, '\n'); i >= 0 {
		return stmt[:i]
	}
	return stmt
}
