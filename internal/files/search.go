package files

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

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
	ModifiedAt    time.Time       `json:"modified_at"`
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

// Search retains the original name-only service entry point.
func (s *Service) Search(ctx context.Context, owner uuid.UUID, term string, limit int, cursor string) (ObjectPage[SearchResult], error) {
	return s.search(ctx, owner, url.Values{"q": {term}, "cursor": {cursor}}, limit)
}

func (s *Service) search(ctx context.Context, owner uuid.UUID, query url.Values, limit int) (ObjectPage[SearchResult], error) {
	var page ObjectPage[SearchResult]
	f, err := parseSearch(query)
	if err != nil {
		return page, err
	}
	limit, err = catalogLimit(limit)
	if err != nil {
		return page, err
	}
	after, err := s.searchAfter(owner, f, query.Get("cursor"))
	if err != nil {
		return page, err
	}
	ctx, cancel := context.WithTimeout(ctx, catalogReadTimeout)
	defer cancel()
	items, err := s.repo.Search(ctx, owner, f, after, limit+1)
	if err != nil {
		return page, err
	}
	page.Items = items
	if len(items) > limit {
		page.Items = items[:limit]
		page.NextCursor = s.searchCursor(owner, f, items[limit-1])
	}
	return page, nil
}

const mimeCategory = `CASE
 WHEN mime_type LIKE 'image/%' THEN 'image'
 WHEN mime_type LIKE 'audio/%' THEN 'audio'
 WHEN mime_type LIKE 'video/%' THEN 'video'
 WHEN mime_type LIKE 'text/%' OR mime_type IN ('application/json','application/xml') THEN 'text'
 WHEN mime_type='application/pdf' THEN 'pdf'
 WHEN mime_type IN ('application/zip','application/x-zip-compressed','application/x-tar','application/gzip',
 'application/x-gzip','application/x-7z-compressed','application/vnd.rar','application/x-rar-compressed','application/x-bzip2') THEN 'archive'
 WHEN mime_type IN ('application/msword','application/vnd.ms-excel','application/vnd.ms-powerpoint')
 OR mime_type LIKE 'application/vnd.openxmlformats-officedocument.%'
 OR mime_type LIKE 'application/vnd.oasis.opendocument.%' THEN 'office'
 ELSE 'other' END`

// Only fixed expressions, operators and placeholders enter SQL. Bound each
// source before merging, then build paths and duplicate flags for one page.
func searchQuery(owner uuid.UUID, f searchFilters, after *searchPosition, limit int) (string, []any) {
	args := []any{owner, limit}
	bind := func(v any) string {
		args = append(args, v)
		return "$" + strconv.Itoa(len(args))
	}
	dir, op := " DESC", "<"
	if f.Direction == "asc" {
		dir, op = " ASC", ">"
	}
	order := " ORDER BY sort_value" + dir + ",id" + dir
	merged := order + `,kind COLLATE "C"` + dir + " LIMIT $2"
	where := "owner_id=$1 AND deleted_at IS NULL"
	if f.Query != "" {
		where += " AND lower(name) LIKE lower(" + bind("%"+escapeSearch.Replace(f.Query)+"%") + ")"
	}
	for _, b := range []struct {
		expr string
		at   *time.Time
	}{
		{"created_at >= ", f.CreatedFrom}, {"created_at < ", f.CreatedBefore},
		{"COALESCE(modified_at,created_at) >= ", f.ModifiedFrom}, {"COALESCE(modified_at,created_at) < ", f.ModifiedBefore},
	} {
		if b.at != nil {
			where += " AND " + b.expr + bind(*b.at)
		}
	}
	location := ""
	if f.Folder == "root" {
		location = " IS NULL"
	} else if f.Folder != "" {
		location = "=" + bind(f.Folder) + "::uuid"
	}
	var position string
	if after != nil {
		switch f.Sort {
		case "name":
			position = "lower(" + bind(after.Name) + ")"
		case "size":
			position = bind(after.Size)
		default:
			position = bind(time.UnixMicro(after.At))
		}
		position = "(" + position + "," + bind(after.ID) + ")"
	}
	var branches []string
	branch := func(kind, table, parent, columns, predicate string) {
		key := searchSort[f.Sort]
		if kind == "folder" && f.Sort == "size" {
			key = "(-1::bigint)"
		}
		if location != "" {
			predicate += " AND " + parent + location
		}
		if after != nil {
			// A UUID can occur in both tables. In C order file < folder.
			compare := op
			if (op == "<" && kind < after.Kind) || (op == ">" && kind > after.Kind) {
				compare += "="
			}
			predicate += " AND (" + key + ",id)" + compare + position
		}
		branches = append(branches, "(SELECT id,"+parent+" AS parent_id,name,created_at,COALESCE(modified_at,created_at) AS modified_at,"+
			columns+",'"+kind+"'::text AS kind,starred_at IS NOT NULL AS starred,"+key+" AS sort_value FROM "+table+
			" WHERE "+where+predicate+order+" LIMIT $2)")
	}
	if f.Type != "folder" {
		predicate := ""
		if f.MinSize != nil {
			predicate += " AND size >= " + bind(*f.MinSize)
		}
		if f.MaxSize != nil {
			predicate += " AND size <= " + bind(*f.MaxSize)
		}
		if f.Type != "" && f.Type != "file" {
			category := strings.ReplaceAll(mimeCategory, "mime_type", "lower(btrim(split_part(mime,';',1)))")
			predicate += " AND (" + category + ")=" + bind(f.Type)
		}
		branch("file", "files", "folder_id", "size,mime", predicate)
	}
	if (f.Type == "" || f.Type == "folder") && f.MinSize == nil && f.MaxSize == nil {
		branch("folder", "folders", "parent_id", "NULL::bigint AS size,''::text AS mime", "")
	}
	query := "WITH page AS MATERIALIZED (SELECT * FROM (" + strings.Join(branches, " UNION ALL ") + ") results" + merged + ")" + searchDetails + merged
	return query, args
}

const searchDetails = `
SELECT p.id,p.kind,p.name,anc.path || '/' || p.name,anc.items,p.parent_id,p.created_at,p.modified_at,p.size,p.mime,p.starred,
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
`

// Search reads a bounded page of matching live objects.
func (r *PostgresRepository) Search(ctx context.Context, owner uuid.UUID, f searchFilters, after *searchPosition, limit int) ([]SearchResult, error) {
	query, args := searchQuery(owner, f, after, limit)
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	items := make([]SearchResult, 0, limit)
	for rows.Next() {
		var item SearchResult
		if err := rows.Scan(&item.ID, &item.Kind, &item.Name, &item.Path, &item.Ancestors, &item.ParentID,
			&item.CreatedAt, &item.ModifiedAt, &item.Size, &item.MIME, &item.Starred, &item.DuplicateName); err != nil {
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
