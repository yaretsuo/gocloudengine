package files

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"golang.org/x/text/unicode/norm"

	"github.com/yaretsuo/gocloudengine/internal/apperr"
)

const catalogReadTimeout = 3 * time.Second

type objectCursor struct {
	at   time.Time
	id   uuid.UUID
	kind string
}

func decodeObjectCursor(raw string) (objectCursor, error) {
	if raw == "" {
		return objectCursor{}, nil
	}
	if len(raw) > 128 {
		return objectCursor{}, apperr.Validation("invalid cursor")
	}
	decoded, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return objectCursor{}, apperr.Validation("invalid cursor")
	}
	kind, pos, ok := strings.Cut(string(decoded), ":")
	if !ok || (kind != "file" && kind != "folder") {
		return objectCursor{}, apperr.Validation("invalid cursor")
	}
	c, err := decodeCursor(pos)
	if err != nil || c.CreatedAt.Year() < 1 || c.CreatedAt.Year() > 9999 {
		return objectCursor{}, apperr.Validation("invalid cursor")
	}
	return objectCursor{at: c.CreatedAt, id: c.ID, kind: kind}, nil
}

func (c objectCursor) encode() string {
	pos := encodeCursor(Cursor{CreatedAt: c.at, ID: c.id})
	return base64.RawURLEncoding.EncodeToString([]byte(c.kind + ":" + pos))
}

func catalogLimit(limit int) (int, error) {
	if limit == 0 {
		return 50, nil
	}
	if limit < 1 || limit > 100 {
		return 0, apperr.Validation("limit must be between 1 and 100")
	}
	return limit, nil
}

// SearchResult identifies an active object and its containing folders.
type SearchResult struct {
	ID            uuid.UUID       `json:"id"`
	Kind          string          `json:"kind"`
	Name          string          `json:"name"`
	Path          string          `json:"path"`
	Ancestors     json.RawMessage `json:"ancestors"`
	ParentID      *uuid.UUID      `json:"parent_id"`
	CreatedAt     time.Time       `json:"created_at"`
	Size          *int64          `json:"size,omitempty"`
	SizeExact     string          `json:"size_exact,omitempty"`
	MIME          string          `json:"mime,omitempty"`
	Starred       bool            `json:"starred"`
	DuplicateName bool            `json:"duplicate_name,omitempty"`
}

// ObjectPage holds a page of catalog items and an optional continuation cursor.
type ObjectPage[T any] struct {
	Items      []T    `json:"items"`
	NextCursor string `json:"next_cursor,omitempty"`
}

var escapeSearch = strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`)

// Search finds active names across all directories belonging to the owner.
func (s *Service) Search(ctx context.Context, owner uuid.UUID, term string, limit int, cursor string) (ObjectPage[SearchResult], error) {
	term = strings.TrimSpace(term)
	if term == "" || !utf8.ValidString(term) || utf8.RuneCountInString(term) > 255 || strings.ContainsRune(term, 0) {
		return ObjectPage[SearchResult]{}, apperr.Validation("q must contain 1 to 255 characters")
	}
	limit, err := catalogLimit(limit)
	if err != nil {
		return ObjectPage[SearchResult]{}, err
	}
	after, err := decodeObjectCursor(cursor)
	if err != nil {
		return ObjectPage[SearchResult]{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, catalogReadTimeout)
	defer cancel()
	pattern := "%" + escapeSearch.Replace(norm.NFC.String(term)) + "%"
	items, err := s.repo.Search(ctx, owner, pattern, after, limit+1)
	if err != nil {
		return ObjectPage[SearchResult]{}, err
	}
	page := ObjectPage[SearchResult]{Items: items}
	if len(items) > limit {
		last := items[limit-1]
		page.Items, page.NextCursor = items[:limit], (objectCursor{last.CreatedAt, last.ID, last.Kind}).encode()
	}
	return page, nil
}

// Build paths only for the selected page. Folder traversal is owner-scoped at
// each step and active folder membership is maintained by the tree mutations.
const searchSQL = `
WITH page AS MATERIALIZED (
    SELECT * FROM (
        (SELECT id,folder_id AS parent_id,name,created_at,size,mime,'file'::text AS kind,starred_at IS NOT NULL AS starred FROM files
         WHERE owner_id=$1 AND deleted_at IS NULL AND lower(name) LIKE lower($2)
           AND (created_at,id)<=(COALESCE($3::timestamptz,'infinity'),$4)
           AND ((created_at,id,'file'::text)<(COALESCE($3::timestamptz,'infinity'),$4,$5))
         ORDER BY created_at DESC,id DESC LIMIT $6)
        UNION ALL
        (SELECT id,parent_id,name,created_at,NULL::bigint,''::text,'folder'::text,starred_at IS NOT NULL FROM folders
         WHERE owner_id=$1 AND deleted_at IS NULL AND lower(name) LIKE lower($2)
           AND (created_at,id)<=(COALESCE($3::timestamptz,'infinity'),$4)
           AND ((created_at,id,'folder'::text)<(COALESCE($3::timestamptz,'infinity'),$4,$5))
         ORDER BY created_at DESC,id DESC LIMIT $6)
    ) results ORDER BY created_at DESC,id DESC,kind DESC LIMIT $6
)
SELECT p.id,p.kind,p.name,anc.path || '/' || p.name,anc.items,p.parent_id,p.created_at,p.size,p.mime,p.starred,
       CASE
           WHEN p.kind<>'file' THEN false
           WHEN p.parent_id IS NULL THEN EXISTS (
               SELECT 1 FROM files f WHERE f.owner_id=$1 AND f.folder_id IS NULL
                 AND f.deleted_at IS NULL AND lower(f.name)=lower(p.name) AND f.id<>p.id
           )
           ELSE EXISTS (
               SELECT 1 FROM files f WHERE f.owner_id=$1 AND f.folder_id=p.parent_id
                 AND f.deleted_at IS NULL AND lower(f.name)=lower(p.name) AND f.id<>p.id
           )
       END
FROM page p CROSS JOIN LATERAL (
    WITH RECURSIVE tree AS (
        SELECT id,parent_id,name,1 AS depth FROM folders
        WHERE id=p.parent_id AND owner_id=$1 AND deleted_at IS NULL
        UNION ALL
        SELECT f.id,f.parent_id,f.name,t.depth+1 FROM folders f JOIN tree t ON f.id=t.parent_id
        WHERE f.owner_id=$1 AND f.deleted_at IS NULL AND t.depth<24
    )
    SELECT CASE WHEN bool_or(depth=24 AND parent_id IS NOT NULL) THEN '/…' ELSE '' END
           || COALESCE('/' || string_agg(name,'/' ORDER BY depth DESC),'') AS path,
           COALESCE(jsonb_agg(jsonb_build_object('id',id,'name',name) ORDER BY depth DESC),'[]') AS items
    FROM tree
) anc
ORDER BY p.created_at DESC,p.id DESC,p.kind DESC`

// Search reads matching objects in creation order using a keyset cursor.
func (r *PostgresRepository) Search(ctx context.Context, owner uuid.UUID, pattern string, after objectCursor, limit int) ([]SearchResult, error) {
	rows, err := r.db.QueryContext(ctx, searchSQL, owner, pattern, cursorTime(after.at), after.id, after.kind, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	items := make([]SearchResult, 0, limit)
	for rows.Next() {
		var item SearchResult
		if err := rows.Scan(&item.ID, &item.Kind, &item.Name, &item.Path, &item.Ancestors, &item.ParentID,
			&item.CreatedAt, &item.Size, &item.MIME, &item.Starred, &item.DuplicateName); err != nil {
			return nil, err
		}
		if item.Size != nil {
			item.SizeExact = exactFileSize(*item.Size)
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func cursorTime(at time.Time) any {
	if at.IsZero() {
		return nil
	}
	return at
}
