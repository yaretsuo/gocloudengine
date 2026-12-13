package files

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/httpx"
)

// StarTarget identifies a file or folder in a star or unstar request.
type StarTarget struct {
	Kind string    `json:"kind"`
	ID   uuid.UUID `json:"id"`
}

// StarredItem describes an active file or folder in the Starred view.
type StarredItem struct {
	StarTarget
	Name      string     `json:"name"`
	ParentID  *uuid.UUID `json:"parent_id"`
	CreatedAt time.Time  `json:"created_at"`
	StarredAt time.Time  `json:"starred_at"`
	Starred   bool       `json:"starred"`
	Size      *int64     `json:"size,omitempty"`
	SizeExact string     `json:"size_exact,omitempty"`
	MIME      string     `json:"mime,omitempty"`
}

// Starred returns a page of the signed-in user's starred items.
func (h *Handler) Starred(w http.ResponseWriter, r *http.Request) {
	owner, ok := httpx.UserID(r.Context())
	if !ok {
		httpx.WriteError(w, r, apperr.Unauthorized("authentication required"))
		return
	}
	limit, err := catalogLimitFromQuery(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	page, err := h.svc.Starred(r.Context(), owner, limit, r.URL.Query().Get("cursor"))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	httpx.JSON(w, http.StatusOK, page)
}

// SetStarred handles a batch star or unstar request.
func (h *Handler) SetStarred(w http.ResponseWriter, r *http.Request) {
	owner, ok := httpx.UserID(r.Context())
	if !ok {
		httpx.WriteError(w, r, apperr.Unauthorized("authentication required"))
		return
	}
	var req struct {
		Starred *bool        `json:"starred"`
		Items   []StarTarget `json:"items"`
	}
	if err := httpx.DecodeJSON(w, r, &req, 16384); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if req.Starred == nil {
		httpx.WriteError(w, r, apperr.Validation("starred is required"))
		return
	}
	if err := h.svc.SetStarred(r.Context(), owner, req.Items, *req.Starred); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.NoContent(w)
}

// Starred validates the owner-specific cursor and builds the next page.
func (s *Service) Starred(ctx context.Context, owner uuid.UUID, limit int, raw string) (objectPage[StarredItem], error) {
	var page objectPage[StarredItem]
	limit, err := catalogLimit(limit)
	if err != nil {
		return page, err
	}
	prefix := "s1." + owner.String() + "."
	var after objectCursor
	if raw != "" {
		pos, ok := strings.CutPrefix(raw, prefix)
		if !ok || pos == "" {
			return page, apperr.Validation("invalid cursor")
		}
		after, err = decodeObjectCursor(pos)
		if err != nil || after.at.IsZero() {
			return page, apperr.Validation("invalid cursor")
		}
	}
	ctx, cancel := context.WithTimeout(ctx, catalogReadTimeout)
	defer cancel()
	page.Items, err = s.repo.ListStarred(ctx, owner, after, limit+1)
	if err != nil {
		return page, err
	}
	if len(page.Items) > limit {
		last := page.Items[limit-1]
		page.Items = page.Items[:limit]
		page.NextCursor = prefix + (objectCursor{last.StarredAt, last.ID, last.Kind}).encode()
	}
	return page, nil
}

// SoftDeleteFolderTree tombstones descendants in the same owner transaction.
// Bound each index walk before merging. Kind breaks ties across UUID namespaces.
const starredSQL = `
(SELECT id,folder_id AS parent_id,name,created_at,size,mime,starred_at,'file'::text AS kind FROM files
 WHERE owner_id=$1 AND deleted_at IS NULL AND starred_at IS NOT NULL
 AND (starred_at,id)<=(COALESCE($2::timestamptz,'infinity'),$3)
 AND (starred_at,id,'file'::text)<(COALESCE($2::timestamptz,'infinity'),$3,$4)
 ORDER BY starred_at DESC,id DESC LIMIT $5)
UNION ALL
(SELECT id,parent_id,name,created_at,NULL::bigint,''::text,starred_at,'folder'::text FROM folders
 WHERE owner_id=$1 AND deleted_at IS NULL AND starred_at IS NOT NULL
 AND (starred_at,id)<=(COALESCE($2::timestamptz,'infinity'),$3)
 AND (starred_at,id,'folder'::text)<(COALESCE($2::timestamptz,'infinity'),$3,$4)
 ORDER BY starred_at DESC,id DESC LIMIT $5)
ORDER BY starred_at DESC,id DESC,kind DESC LIMIT $5`

// ListStarred merges active files and folders in descending star order.
func (r *PostgresRepository) ListStarred(ctx context.Context, owner uuid.UUID, after objectCursor, limit int) ([]StarredItem, error) {
	rows, err := r.db.QueryContext(ctx, starredSQL, owner, cursorTime(after.at), after.id, after.kind, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	items := make([]StarredItem, 0, limit)
	for rows.Next() {
		var item StarredItem
		if err := rows.Scan(&item.ID, &item.ParentID, &item.Name, &item.CreatedAt, &item.Size, &item.MIME, &item.StarredAt, &item.Kind); err != nil {
			return nil, err
		}
		item.Starred = true
		if item.Size != nil {
			item.SizeExact = exactFileSize(*item.Size)
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

// SetStarred validates the batch and applies it in one owner transaction.
func (s *Service) SetStarred(ctx context.Context, owner uuid.UUID, items []StarTarget, starred bool) error {
	if len(items) < 1 || len(items) > 100 {
		return apperr.Validation("select between 1 and 100 items")
	}
	seen := make(map[StarTarget]bool, len(items))
	for _, item := range items {
		if item.ID == uuid.Nil || (item.Kind != "file" && item.Kind != "folder") || seen[item] {
			return apperr.Validation("invalid or duplicate item")
		}
		seen[item] = true
	}
	var applied bool
	err := s.withOwnerTx(ctx, owner, func(ctx context.Context, repo Repository) error {
		err := repo.SetStarred(ctx, owner, items, starred)
		applied = err == nil
		return err
	})
	if err != nil && applied {
		return apperr.New(http.StatusServiceUnavailable, "starred_outcome_unknown", "Starred update unconfirmed. Refresh to check current marks.")
	}
	return err
}

// Count visible targets in the statement snapshot, including no-ops. A mismatch
// rolls back the entire transaction. Never touch an already correct timestamp.
const setStarredSQL = `
WITH requested AS MATERIALIZED (
 SELECT id,kind FROM jsonb_to_recordset($2::jsonb) AS t(id uuid,kind text)
), active_files AS MATERIALIZED (
 SELECT id FROM files WHERE owner_id=$1 AND deleted_at IS NULL
 AND id IN (SELECT id FROM requested WHERE kind='file')
), active_folders AS MATERIALIZED (
 SELECT id FROM folders WHERE owner_id=$1 AND deleted_at IS NULL
 AND id IN (SELECT id FROM requested WHERE kind='folder')
), mark_files AS (
 UPDATE files SET starred_at=CASE WHEN $3::boolean THEN statement_timestamp() END
 WHERE owner_id=$1 AND id IN (SELECT id FROM active_files) AND (starred_at IS NOT NULL)<>$3
), mark_folders AS (
 UPDATE folders SET starred_at=CASE WHEN $3::boolean THEN statement_timestamp() END
 WHERE owner_id=$1 AND id IN (SELECT id FROM active_folders) AND (starred_at IS NOT NULL)<>$3
)
SELECT (SELECT count(*) FROM active_files)+(SELECT count(*) FROM active_folders)`

// SetStarred updates active targets and reports any missing items to the transaction caller.
func (r *PostgresRepository) SetStarred(ctx context.Context, owner uuid.UUID, items []StarTarget, starred bool) error {
	body, err := json.Marshal(items)
	if err != nil {
		return err
	}
	var matched int
	if err := r.db.QueryRowContext(ctx, setStarredSQL, owner, string(body), starred).Scan(&matched); err != nil {
		return err
	}
	if matched != len(items) {
		return apperr.NotFound("item not found")
	}
	return nil
}
