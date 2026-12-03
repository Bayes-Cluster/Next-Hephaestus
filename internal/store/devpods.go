package store

import "context"

// DevPodDeletion is an idle deletion the reaper staged before claiming the
// Deployment with its finalizer. The row outlives the leader that staged it,
// and the finalizer keeps the instance in the cluster until the row is settled.
type DevPodDeletion struct {
	Namespace, Name, UID string
	// ResourceVersion is the version a replayed deletion is guarded by: the one
	// staged, then the one the claim took hold at.
	ResourceVersion string
}

const devPodDeletionFields = "namespace,name,uid,resource_version"

func (s *Store) StageDevPodDeletion(ctx context.Context, d DevPodDeletion) error {
	// An instance is staged once; a later pass settles the row that already exists.
	_, err := s.db.ExecContext(ctx, s.bind("INSERT INTO devpod_deletions ("+devPodDeletionFields+") VALUES (?,?,?,?) ON CONFLICT (uid) DO NOTHING"),
		d.Namespace, d.Name, d.UID, d.ResourceVersion)
	return err
}

func (s *Store) CommitDevPodDeletion(ctx context.Context, d DevPodDeletion) error {
	_, err := s.db.ExecContext(ctx, s.bind("UPDATE devpod_deletions SET resource_version=? WHERE uid=?"), d.ResourceVersion, d.UID)
	return err
}

func (s *Store) DevPodDeletions(ctx context.Context) ([]DevPodDeletion, error) {
	if s == nil {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx, "SELECT "+devPodDeletionFields+" FROM devpod_deletions")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	deletions := []DevPodDeletion{}
	for rows.Next() {
		var d DevPodDeletion
		if err := rows.Scan(&d.Namespace, &d.Name, &d.UID, &d.ResourceVersion); err != nil {
			return nil, err
		}
		deletions = append(deletions, d)
	}
	return deletions, rows.Err()
}

func (s *Store) ForgetDevPodDeletion(ctx context.Context, uid string) error {
	_, err := s.db.ExecContext(ctx, s.bind("DELETE FROM devpod_deletions WHERE uid=?"), uid)
	return err
}
