package maintenance

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/google/uuid"
)

// HistoryKeys runs under the file or trash-root purge fence and owner lock.
// Retain all metadata if any unlink fails, even after partial success.
func (pg *PostgresStore) HistoryKeys(ctx context.Context, victim FileRef) ([]string, error) {
	rows, err := pg.db.QueryContext(ctx, `SELECT storage_key FROM file_versions
    WHERE owner_id=$1 AND file_id=$2 AND archived_at IS NOT NULL FOR UPDATE`, victim.OwnerID, victim.ID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var keys []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, err
		}
		keys = append(keys, key)
	}
	return keys, rows.Err()
}

// DueVersions lists a bounded batch of archived versions due for cleanup.
func (pg *PostgresStore) DueVersions(ctx context.Context) ([]FileRef, error) {
	rows, err := pg.db.QueryContext(ctx, `SELECT id,owner_id FROM file_versions
    WHERE archived_at IS NOT NULL AND cleanup_next_at<=now() ORDER BY cleanup_next_at,id LIMIT 32`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var victims []FileRef
	for rows.Next() {
		var f FileRef
		if err := rows.Scan(&f.ID, &f.OwnerID); err != nil {
			return nil, err
		}
		victims = append(victims, f)
	}
	return victims, rows.Err()
}

// ClaimVersion marks an eligible archive for purge and schedules a retry.
func (pg *PostgresStore) ClaimVersion(ctx context.Context, f FileRef) (bool, error) {
	res, err := pg.db.ExecContext(ctx, `UPDATE file_versions SET purge_started=true,cleanup_next_at=now()+interval '1 minute'
    WHERE owner_id=$1 AND id=$2 AND archived_at IS NOT NULL AND cleanup_next_at<=now()
    AND (purge_started OR archived_at<=now()-interval '30 days')`, f.OwnerID, f.ID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// LockedVersion locks a claimed archive and returns its storage key.
func (pg *PostgresStore) LockedVersion(ctx context.Context, f FileRef) (string, error) {
	var key string
	err := pg.db.QueryRowContext(ctx, `SELECT storage_key FROM file_versions
    WHERE owner_id=$1 AND id=$2 AND purge_started AND archived_at IS NOT NULL FOR UPDATE`, f.OwnerID, f.ID).Scan(&key)
	return key, err
}

// DeleteVersion removes the claimed version record after durable unlink.
func (pg *PostgresStore) DeleteVersion(ctx context.Context, owner, id uuid.UUID) error {
	_, err := pg.db.ExecContext(ctx, `DELETE FROM file_versions WHERE owner_id=$1 AND id=$2 AND purge_started`, owner, id)
	return err
}

// Only a confirmed fence COMMIT permits unlink. A crash or uncertain
// commit leaves a retryable row, still charged to quota.
func (s *Service) purgeVersions(ctx context.Context, stats *Stats) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	victims, err := s.store.DueVersions(ctx)
	if err != nil {
		return err
	}
	var problems []error
	for _, f := range victims {
		if ctx.Err() != nil {
			return errors.Join(append(problems, ctx.Err())...)
		}
		var claimed bool
		err := s.withLockedOwner(ctx, f, func(ctx context.Context, store Store) error {
			var err error
			claimed, err = store.ClaimVersion(ctx, f)
			return err
		})
		if err == nil && claimed {
			err = s.withLockedOwner(ctx, f, func(ctx context.Context, store Store) error {
				key, err := store.LockedVersion(ctx, f)
				if errors.Is(err, sql.ErrNoRows) {
					return nil
				} // concurrently purged file
				if err != nil {
					return err
				}
				if err = s.storage.Delete(ctx, key); err != nil {
					return err
				}
				return store.DeleteVersion(ctx, f.OwnerID, f.ID)
			})
			if err == nil {
				stats.Versions++
			}
		}
		if err != nil {
			problems = append(problems, err)
		}
	}
	return errors.Join(problems...)
}
