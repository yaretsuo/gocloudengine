package files

import (
	"context"
	"encoding/json"

	"github.com/google/uuid"

	"github.com/yaretsuo/gocloudengine/internal/apperr"
)

// TrashTarget identifies a retained object to fence for permanent deletion.
type TrashTarget struct {
	ID   uuid.UUID `json:"id"`
	Kind string    `json:"kind"`
}

// WithTrashPurgeWake connects newly committed fences to the existing janitor.
func (s *Service) WithTrashPurgeWake(wake func()) *Service {
	clone := *s
	clone.wakeJanitor = wake
	return &clone
}

// PurgeTrash durably schedules the selected items and their retained contents.
func (s *Service) PurgeTrash(ctx context.Context, owner uuid.UUID, targets []TrashTarget) (int64, error) {
	if len(targets) < 1 || len(targets) > 100 {
		return 0, apperr.Validation("select between 1 and 100 trash items")
	}
	for _, item := range targets {
		if item.ID == uuid.Nil || (item.Kind != "file" && item.Kind != "folder") {
			return 0, apperr.Validation("invalid trash item")
		}
	}
	return s.queueTrashPurge(ctx, owner, targets)
}

// EmptyTrash durably schedules all of the owner's retained items.
func (s *Service) EmptyTrash(ctx context.Context, owner uuid.UUID) (int64, error) {
	return s.queueTrashPurge(ctx, owner, nil)
}

func (s *Service) queueTrashPurge(ctx context.Context, owner uuid.UUID, targets []TrashTarget) (queued int64, err error) {
	err = s.withOwnerTx(ctx, owner, func(ctx context.Context, repo Repository) error {
		queued, err = repo.QueueTrashPurge(ctx, owner, targets)
		return err
	})
	if err == nil && queued > 0 && s.wakeJanitor != nil {
		s.wakeJanitor()
	}
	return queued, err
}

// TrashPurgePending reports whether fenced rows still await cleanup.
func (s *Service) TrashPurgePending(ctx context.Context, owner uuid.UUID) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, catalogReadTimeout)
	defer cancel()
	return s.repo.TrashPurgePending(ctx, owner)
}

// Verify the entire request before setting the durable fence. A selected
// folder includes all of its retained descendants, even older deletions.
const queueTrashSQL = `
WITH RECURSIVE requested AS (
    SELECT DISTINCT id,kind FROM jsonb_to_recordset($2::jsonb) AS t(id uuid,kind text)
), matched_files AS (
    SELECT f.id FROM files f JOIN requested r ON r.kind='file' AND f.id=r.id
    WHERE f.owner_id=$1 AND f.deleted_at IS NOT NULL
), matched_folders AS (
    SELECT f.id FROM folders f JOIN requested r ON r.kind='folder' AND f.id=r.id
    WHERE f.owner_id=$1 AND f.deleted_at IS NOT NULL
), verified AS (
    SELECT (SELECT count(*) FROM requested) =
        (SELECT count(*) FROM matched_files) + (SELECT count(*) FROM matched_folders) AS ok
), tree AS (
    SELECT id FROM matched_folders
    UNION
    SELECT f.id FROM folders f JOIN tree t ON f.parent_id=t.id
    WHERE f.owner_id=$1 AND f.deleted_at IS NOT NULL
), queued_files AS (
    UPDATE files SET purge_started=true
    WHERE owner_id=$1 AND deleted_at IS NOT NULL AND NOT purge_started AND (SELECT ok FROM verified)
      AND (id IN (SELECT id FROM matched_files) OR folder_id IN (SELECT id FROM tree))
    RETURNING id
), queued_folders AS (
    UPDATE folders SET purge_started=true
    WHERE owner_id=$1 AND deleted_at IS NOT NULL AND NOT purge_started AND (SELECT ok FROM verified)
      AND id IN (SELECT id FROM tree)
    RETURNING id
)
SELECT ok,(SELECT count(*) FROM queued_files)+(SELECT count(*) FROM queued_folders) FROM verified`

// QueueTrashPurge marks selected tombstones under the owner's lock. Nil targets select the whole trash.
func (r *PostgresRepository) QueueTrashPurge(ctx context.Context, owner uuid.UUID, targets []TrashTarget) (int64, error) {
	var queued int64
	if targets == nil {
		err := r.db.QueryRowContext(ctx, `
			WITH queued_files AS (
			    UPDATE files SET purge_started=true
			    WHERE owner_id=$1 AND deleted_at IS NOT NULL AND NOT purge_started RETURNING id
			), queued_folders AS (
			    UPDATE folders SET purge_started=true
			    WHERE owner_id=$1 AND deleted_at IS NOT NULL AND NOT purge_started RETURNING id
			)
			SELECT (SELECT count(*) FROM queued_files)+(SELECT count(*) FROM queued_folders)`, owner).Scan(&queued)
		return queued, err
	}
	payload, err := json.Marshal(targets)
	if err != nil {
		return 0, err
	}
	var verified bool
	err = r.db.QueryRowContext(ctx, queueTrashSQL, owner, string(payload)).Scan(&verified, &queued)
	if err == nil && !verified {
		err = apperr.NotFound("trash item not found")
	}
	return queued, err
}

// TrashPurgePending checks the owner's durable purge flags.
func (r *PostgresRepository) TrashPurgePending(ctx context.Context, owner uuid.UUID) (bool, error) {
	var pending bool
	err := r.db.QueryRowContext(ctx, `SELECT
	    EXISTS(SELECT 1 FROM files WHERE owner_id=$1 AND deleted_at IS NOT NULL AND purge_started) OR
	    EXISTS(SELECT 1 FROM folders WHERE owner_id=$1 AND deleted_at IS NOT NULL AND purge_started)`, owner).Scan(&pending)
	return pending, err
}
