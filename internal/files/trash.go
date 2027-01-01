package files

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/storage"
)

const defaultTrashRetention = 7 * 24 * time.Hour

// WithTrashRetention configures the same retention window as the janitor.
func (s *Service) WithTrashRetention(retention time.Duration) *Service {
	clone := *s
	clone.trashRetention = retention
	return &clone
}

// TrashItem describes one retained object and its restore deadline.
type TrashItem struct {
	ID          uuid.UUID `json:"id"`
	Kind        string    `json:"kind"`
	Name        string    `json:"name"`
	Path        string    `json:"original_path"`
	DeletedAt   time.Time `json:"deleted_at"`
	ExpiresAt   time.Time `json:"expires_at"`
	Independent bool      `json:"independent"`
	Restorable  bool      `json:"restorable"`
	Purging     bool      `json:"purging"`
	SizeExact   string    `json:"size_exact,omitempty"`
	MIME        string    `json:"mime,omitempty"`
}

// Trash returns one page of deleted objects with their retention status.
func (s *Service) Trash(ctx context.Context, owner uuid.UUID, limit int, cursor string) (ObjectPage[TrashItem], error) {
	limit, err := catalogLimit(limit)
	if err != nil {
		return ObjectPage[TrashItem]{}, err
	}
	after, err := decodeObjectCursor(cursor)
	if err != nil {
		return ObjectPage[TrashItem]{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, catalogReadTimeout)
	defer cancel()
	items, err := s.repo.ListTrash(ctx, owner, after, limit+1)
	if err != nil {
		return ObjectPage[TrashItem]{}, err
	}
	now := s.now()
	for i := range items {
		item := &items[i]
		item.ExpiresAt = item.DeletedAt.Add(s.trashRetention)
		item.Restorable = item.Restorable && now.Before(item.ExpiresAt)
	}
	page := ObjectPage[TrashItem]{Items: items}
	if len(items) > limit {
		last := items[limit-1]
		page.Items, page.NextCursor = items[:limit], (objectCursor{last.DeletedAt, last.ID, last.Kind}).encode()
	}
	return page, nil
}

// TrashRestore can override the original parent, including moving to root.
type TrashRestore struct {
	ExpectedDeletion *time.Time
	UseDestination   bool
	DestinationID    *uuid.UUID
}

// TrashRecord holds the metadata needed to restore a deleted object.
type TrashRecord struct {
	parent, root *uuid.UUID
	deletedAt    time.Time
	purging      bool
	key          string
	size         int64
	name         string
}

// Restore revives an eligible object while holding the janitor owner lock.
func (s *Service) Restore(ctx context.Context, owner, id uuid.UUID, kind string, request TrashRestore) error {
	if kind != "file" && kind != "folder" {
		return apperr.Validation("invalid object kind")
	}
	return s.withOwnerTx(ctx, owner, func(ctx context.Context, repo Repository) error {
		item, err := repo.TrashRecord(ctx, owner, id, kind)
		if err != nil {
			return err
		}
		if request.ExpectedDeletion != nil && (kind != "file" || item.root != nil || !item.deletedAt.Equal(*request.ExpectedDeletion)) {
			return apperr.New(http.StatusConflict, "trash_changed", "file is no longer an independent matching trash item")
		}
		if !s.now().Before(item.deletedAt.Add(s.trashRetention)) {
			return apperr.New(http.StatusGone, "trash_expired", "the retention period has ended")
		}
		if item.purging {
			// Preserve the existing response code for tombstones that are no
			// longer restorable, including those fenced by older workers.
			return apperr.New(http.StatusGone, "trash_expired", "the item has been scheduled for permanent deletion")
		}
		dest := item.parent
		if request.UseDestination {
			dest = request.DestinationID
		}
		if dest != nil {
			available, err := repo.FolderOwned(ctx, owner, *dest)
			if err != nil {
				return err
			}
			if !available && !request.UseDestination {
				return apperr.New(http.StatusConflict, "restore_destination_required", "the original folder is unavailable; choose a destination")
			}
			if !available {
				return apperr.NotFound("destination folder not found")
			}
		}

		// Old binaries could unlink a standalone blob before a SQL rollback.
		// Validate ungrouped files under the owner lock, including pre-migration
		// trash. For a tracked tree the root is fenced before any member unlink.
		if kind == "file" && item.root == nil {
			info, err := s.storage.Stat(ctx, item.key)
			if errors.Is(err, storage.ErrNotFound) {
				return apperr.New(http.StatusGone, "trash_content_missing", "the file content is unavailable")
			}
			if err != nil {
				return err
			}
			if info.Size != item.size {
				return apperr.Internal(errors.New("trash file size does not match metadata"))
			}
		}
		if kind == "file" {
			taken, err := repo.FileNameTaken(ctx, owner, dest, item.name, id)
			if err != nil {
				return err
			}
			if taken {
				return fileNameConflict()
			}
		}
		return repo.RestoreTrash(ctx, owner, id, kind, dest, item.root)
	})
}

// Walk only the ancestors needed for a page. A root snapshot contains its
// absolute path. Its descendants are immutable until moved out or restored.
const trashSQL = `
WITH page AS MATERIALIZED (
    SELECT * FROM (
        (SELECT id,folder_id AS parent_id,name,deleted_at,trash_root_id,trash_path,purge_started,'file'::text AS kind,size,mime FROM files
         WHERE owner_id=$1 AND deleted_at IS NOT NULL
           AND (deleted_at,id)<=(COALESCE($2::timestamptz,'infinity'),$3)
           AND (deleted_at,id,'file'::text)<(COALESCE($2::timestamptz,'infinity'),$3,$4)
         ORDER BY deleted_at DESC,id DESC LIMIT $5)
        UNION ALL
        (SELECT id,parent_id,name,deleted_at,trash_root_id,trash_path,purge_started,'folder'::text,NULL::bigint,''::text FROM folders
         WHERE owner_id=$1 AND deleted_at IS NOT NULL
           AND (deleted_at,id)<=(COALESCE($2::timestamptz,'infinity'),$3)
           AND (deleted_at,id,'folder'::text)<(COALESCE($2::timestamptz,'infinity'),$3,$4)
         ORDER BY deleted_at DESC,id DESC LIMIT $5)
    ) results ORDER BY deleted_at DESC,id DESC,kind DESC LIMIT $5
)
SELECT p.id,p.kind,p.name, anc.path,p.deleted_at,COALESCE(p.size::text,''),p.mime,
       NOT p.purge_started AND (p.trash_root_id IS NULL OR (root.id IS NOT NULL AND NOT root.purge_started)),
       p.purge_started OR COALESCE(root.purge_started,false), p.kind='file' AND p.trash_root_id IS NULL
FROM page p
LEFT JOIN folders root ON root.id=p.trash_root_id AND root.owner_id=$1 AND root.deleted_at IS NOT NULL
CROSS JOIN LATERAL (
    WITH RECURSIVE tree AS (
        SELECT p.parent_id,p.name,p.trash_path AS snapshot,0 AS depth
        UNION ALL
        SELECT f.parent_id,f.name,CASE WHEN f.id=p.trash_root_id THEN f.trash_path END,t.depth+1
        FROM folders f JOIN tree t ON f.id=t.parent_id
        WHERE f.owner_id=$1 AND t.snapshot IS NULL AND t.depth<24
    )
    SELECT COALESCE(max(snapshot), CASE WHEN bool_or(depth=24 AND parent_id IS NOT NULL) THEN '/…' ELSE '' END)
           || COALESCE('/' || string_agg(name,'/' ORDER BY depth DESC) FILTER (WHERE snapshot IS NULL),'') AS path
    FROM tree
) anc
ORDER BY p.deleted_at DESC,p.id DESC,p.kind DESC`

// ListTrash reads owner-scoped tombstones in deletion order.
func (r *PostgresRepository) ListTrash(ctx context.Context, owner uuid.UUID, after objectCursor, limit int) ([]TrashItem, error) {
	rows, err := r.db.QueryContext(ctx, trashSQL, owner, cursorTime(after.at), after.id, after.kind, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	items := make([]TrashItem, 0, limit)
	for rows.Next() {
		var item TrashItem
		if err := rows.Scan(&item.ID, &item.Kind, &item.Name, &item.Path, &item.DeletedAt,
			&item.SizeExact, &item.MIME, &item.Restorable, &item.Purging, &item.Independent); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

// TrashRecord reads the tombstone and its durable purge state under the owner lock.
func (r *PostgresRepository) TrashRecord(ctx context.Context, owner, id uuid.UUID, kind string) (TrashRecord, error) {
	source := "files t"
	parent, blob := "t.folder_id", "t.storage_key,t.size"
	if kind == "folder" {
		source, parent, blob = "folders t", "t.parent_id", "'',0::bigint"
	}
	query := `SELECT ` + parent + `,t.trash_root_id,t.deleted_at,t.name,` + blob + `,
	    t.purge_started OR (t.trash_root_id IS NOT NULL AND (root.id IS NULL OR root.purge_started))
	    FROM ` + source + `
	    LEFT JOIN folders root ON root.id=t.trash_root_id AND root.owner_id=t.owner_id AND root.deleted_at IS NOT NULL
	    WHERE t.owner_id=$1 AND t.id=$2 AND t.deleted_at IS NOT NULL`
	var item TrashRecord
	err := r.db.QueryRowContext(ctx, query, owner, id).Scan(&item.parent, &item.root, &item.deletedAt, &item.name, &item.key, &item.size, &item.purging)
	if errors.Is(err, sql.ErrNoRows) {
		return TrashRecord{}, apperr.NotFound("trash item not found")
	}
	return item, err
}

// RestoreTrash clears the selected tombstones and revokes their public links atomically.
func (r *PostgresRepository) RestoreTrash(ctx context.Context, owner, id uuid.UUID, kind string, dest, root *uuid.UUID) error {
	if kind == "file" {
		const query = `
		WITH restored AS (
		    UPDATE files SET folder_id=$3,deleted_at=NULL,trash_root_id=NULL,trash_path=NULL
		    WHERE owner_id=$1 AND id=$2 AND deleted_at IS NOT NULL AND NOT purge_started RETURNING id
		)
		DELETE FROM shares WHERE file_id IN (SELECT id FROM restored)`
		_, err := r.db.ExecContext(ctx, query, owner, id, dest)
		return err
	}
	const query = `
	WITH RECURSIVE tree AS (
	    SELECT id FROM folders WHERE owner_id=$1 AND id=$2 AND deleted_at IS NOT NULL AND NOT purge_started
	    UNION ALL
	    SELECT f.id FROM folders f JOIN tree t ON f.parent_id=t.id
	    WHERE f.owner_id=$1 AND f.deleted_at IS NOT NULL AND f.trash_root_id=$4 AND NOT f.purge_started
	),
	restored_files AS (
	    UPDATE files SET deleted_at=NULL,trash_root_id=NULL,trash_path=NULL
	    WHERE owner_id=$1 AND deleted_at IS NOT NULL AND trash_root_id=$4 AND NOT purge_started
	      AND folder_id IN (SELECT id FROM tree) RETURNING id
	),
	restored_folders AS (
	    UPDATE folders SET parent_id=CASE WHEN id=$2 THEN $3 ELSE parent_id END,
	      deleted_at=NULL,trash_root_id=NULL,trash_path=NULL
	    WHERE owner_id=$1 AND id IN (SELECT id FROM tree) RETURNING id
	)
	DELETE FROM shares WHERE file_id IN (SELECT id FROM restored_files)`
	_, err := r.db.ExecContext(ctx, query, owner, id, dest, root)
	return mapFolderConflict(err)
}

// Use a suffix for very deep paths so delete and catalog reads have a fixed
// ancestry budget. Names cannot contain separators.
const trashSnapshot = `
ancestry AS (
    SELECT parent_id,name,0 AS depth FROM object
    UNION ALL
    SELECT f.parent_id,f.name,a.depth+1 FROM folders f JOIN ancestry a ON f.id=a.parent_id
    WHERE f.owner_id=$1 AND a.depth<24
),
snapshot AS (
    SELECT CASE WHEN bool_or(depth=24 AND parent_id IS NOT NULL) THEN '/…' ELSE '' END
           || '/' || string_agg(name,'/' ORDER BY depth DESC) AS path
    FROM ancestry
)`
