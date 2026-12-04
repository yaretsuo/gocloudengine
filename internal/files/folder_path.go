package files

import (
	"context"
	"net/http"

	"github.com/google/uuid"

	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/httpx"
)

// FolderCrumb is the metadata needed to navigate to a folder in a breadcrumb.
type FolderCrumb struct {
	ID   uuid.UUID `json:"id"`
	Name string    `json:"name"`
}

// FolderPath returns the selected folder and up to 24 ancestors in display order.
func (r *PostgresRepository) FolderPath(ctx context.Context, ownerID, id uuid.UUID) ([]FolderCrumb, error) {
	const query = `
	WITH RECURSIVE tree AS (
	    SELECT id,parent_id,name,0 AS depth FROM folders
	    WHERE id=$2 AND owner_id=$1 AND deleted_at IS NULL
	    UNION ALL
	    SELECT f.id,f.parent_id,f.name,t.depth+1 FROM folders f JOIN tree t ON f.id=t.parent_id
	    WHERE f.owner_id=$1 AND f.deleted_at IS NULL AND t.depth<24
	)
	SELECT id,name FROM tree ORDER BY depth DESC`
	rows, err := r.db.QueryContext(ctx, query, ownerID, id)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	path := make([]FolderCrumb, 0, 4)
	for rows.Next() {
		var crumb FolderCrumb
		if err := rows.Scan(&crumb.ID, &crumb.Name); err != nil {
			return nil, err
		}
		path = append(path, crumb)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(path) == 0 {
		return nil, apperr.NotFound("folder not found")
	}
	return path, nil
}

// FolderPath reads the active breadcrumb for one owner.
func (s *Service) FolderPath(ctx context.Context, owner, id uuid.UUID) ([]FolderCrumb, error) {
	return s.repo.FolderPath(ctx, owner, id)
}

// FolderPath serves the metadata for opening a bookmarked folder.
func (h *Handler) FolderPath(w http.ResponseWriter, r *http.Request) {
	owner, id, ok := h.ownerAndID(w, r, "folder")
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), catalogReadTimeout)
	defer cancel()
	path, err := h.svc.FolderPath(ctx, owner, id)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.JSON(w, http.StatusOK, path)
}
