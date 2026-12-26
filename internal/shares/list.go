package shares

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/yaretsuo/gocloudengine/internal/apperr"
)

const sharePageSize = 50

// ActiveShare identifies a public link without exposing its capability token.
type ActiveShare struct {
	ID        uuid.UUID `json:"id"`
	FileID    uuid.UUID `json:"file_id"`
	FileName  string    `json:"file_name"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

// ActivePage holds a page of active links and an optional continuation cursor.
type ActivePage struct {
	Items      []ActiveShare `json:"items"`
	NextCursor string        `json:"next_cursor,omitempty"`
}

// List returns active links and a cursor for the next page.
func (s *Service) List(ctx context.Context, owner uuid.UUID, cursor string) (ActivePage, error) {
	var after *uuid.UUID
	if cursor != "" {
		id, err := uuid.Parse(cursor)
		if err != nil {
			return ActivePage{}, apperr.Validation("invalid cursor")
		}
		after = &id
	}
	items, err := s.repo.ListActive(ctx, owner, s.now(), after, sharePageSize+1)
	if err != nil {
		return ActivePage{}, err
	}
	page := ActivePage{Items: items}
	if len(items) > sharePageSize {
		page.Items, page.NextCursor = items[:sharePageSize], items[sharePageSize-1].ID.String()
	}
	return page, nil
}

// ListActive reads links by ID through the owner-scoped active file row.
func (r *PostgresRepository) ListActive(ctx context.Context, owner uuid.UUID, now time.Time, after *uuid.UUID, limit int) ([]ActiveShare, error) {
	const query = `
	SELECT s.id,s.file_id,f.name,s.created_at,s.expires_at
	FROM shares s JOIN files f ON f.id=s.file_id
	WHERE f.owner_id=$1 AND f.deleted_at IS NULL AND s.expires_at>$2
	  AND ($3::uuid IS NULL OR s.id>$3)
	ORDER BY s.id LIMIT $4`
	rows, err := r.db.QueryContext(ctx, query, owner, now, after, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	items := make([]ActiveShare, 0, limit)
	for rows.Next() {
		var item ActiveShare
		if err := rows.Scan(&item.ID, &item.FileID, &item.FileName, &item.CreatedAt, &item.ExpiresAt); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}
