package files

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/yaretsuo/gocloudengine/internal/apikey"
	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/httpx"
)

// ContentRef is carried across ticket redemption and native media requests.
// A zero version addresses the live pointer. A nonzero generation pins it.
type ContentRef struct {
	Version    uuid.UUID
	Generation int64
}
type contentKey struct{}

// WithContent binds a content reference to a read request.
func WithContent(ctx context.Context, ref ContentRef) context.Context {
	return context.WithValue(ctx, contentKey{}, ref)
}

// RequestContent parses the optional version ID from the route.
func RequestContent(r *http.Request) (ContentRef, error) {
	var ref ContentRef
	if raw := chi.URLParam(r, "vid"); raw != "" {
		id, err := uuid.Parse(raw)
		if err != nil || id == uuid.Nil {
			return ref, apperr.NotFound("version not found")
		}
		ref.Version = id
	}
	return ref, nil
}

// Version describes a visible file revision and its retention dates.
type Version struct {
	fileResponse
	ArchivedAt *time.Time `json:"archived_at"`
	ExpiresAt  *time.Time `json:"expires_at"`
}

const visibleVersions = ` FROM files f JOIN file_versions v ON v.owner_id=f.owner_id AND v.file_id=f.id
 JOIN users u ON u.id=f.owner_id WHERE f.owner_id=$1 AND f.id=$2 AND f.deleted_at IS NULL
 AND u.deletion_started_at IS NULL AND NOT v.purge_started
 AND (v.archived_at IS NULL OR v.archived_at>clock_timestamp()-interval '30 days')`

// VersionByID returns the requested visible revision of an owned file.
func (r *PostgresRepository) VersionByID(ctx context.Context, owner, id, version uuid.UUID) (File, error) {
	return scanFile(r.db.QueryRowContext(ctx, `SELECT f.id,f.owner_id,f.folder_id,f.name,v.size,v.mime,v.sha256,v.storage_key,
 v.created_at,f.deleted_at,f.starred_at IS NOT NULL,v.id,f.content_generation`+visibleVersions+` AND v.id=$3`, owner, id, version))
}

// Versions lists visible revisions with the current one first.
func (r *PostgresRepository) Versions(ctx context.Context, owner, id uuid.UUID, after *uuid.UUID, limit int) ([]Version, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT f.name,v.size,v.mime,encode(v.sha256,'hex'),v.created_at,v.id,f.content_generation,v.archived_at,
 v.archived_at+interval '30 days'`+visibleVersions+`
 AND ($3::uuid IS NULL OR (COALESCE(v.archived_at,'infinity'),v.id)<(
    SELECT COALESCE(a.archived_at,'infinity'),a.id FROM file_versions a
    WHERE a.owner_id=$1 AND a.file_id=$2 AND a.id=$3 AND NOT a.purge_started
    AND (a.archived_at IS NULL OR a.archived_at>now()-interval '30 days')))
 ORDER BY v.archived_at DESC NULLS FIRST,v.id DESC LIMIT $4`, owner, id, after, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	list := make([]Version, 0, limit)
	for rows.Next() {
		var v Version
		v.ID = id
		if err := rows.Scan(&v.Name, &v.Size, &v.MIME, &v.SHA256, &v.CreatedAt, &v.VersionID, &v.Generation, &v.ArchivedAt, &v.ExpiresAt); err != nil {
			return nil, err
		}
		v.SizeExact = exactFileSize(v.Size)
		list = append(list, v)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(list) == 0 && after == nil {
		return nil, apperr.NotFound("file not found")
	}
	return list, nil
}

// VersionAction identifies a mutation and the file generation it expects.
type VersionAction struct {
	RequestID  uuid.UUID `json:"request_id"`
	Generation int64     `json:"expected_generation"`
}

// ChangeVersion restores or marks an archive for purge under the caller's owner lock.
// Receipts and the mutation commit together.
// After receipt expiry, generation CAS or the irreversible purge fence still
// prevents replay of a successful mutation.
func (r *PostgresRepository) ChangeVersion(ctx context.Context, owner, id, vid uuid.UUID, a VersionAction, restore bool) error {
	f, err := r.FileByID(ctx, owner, id)
	if err != nil {
		return err
	}
	var same bool
	err = r.db.QueryRowContext(ctx, `SELECT (file_id=$3 AND version_id=$4 AND expected_generation=$5 AND restore=$6 AND api_key_id IS NOT DISTINCT FROM $7)
 FROM version_actions WHERE owner_id=$1 AND request_id=$2`, owner, a.RequestID, id, vid, a.Generation, restore, apikey.ID(ctx)).Scan(&same)
	if err == nil {
		if same {
			return nil
		}
		return apperr.Conflict("request ID already used")
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if f.Generation != a.Generation || vid == f.VersionID {
		return apperr.Conflict("file changed, refresh version history")
	}
	query := `UPDATE file_versions SET purge_started=true,cleanup_next_at=clock_timestamp()
 WHERE owner_id=$1 AND file_id=$2 AND id=$3 AND NOT purge_started AND archived_at>clock_timestamp()-interval '30 days'`
	if restore {
		query = `UPDATE files SET current_version_id=$3 WHERE owner_id=$1 AND id=$2 AND deleted_at IS NULL
 AND EXISTS(SELECT 1 FROM file_versions WHERE owner_id=$1 AND file_id=$2 AND id=$3
 AND NOT purge_started AND archived_at>clock_timestamp()-interval '30 days')`
	}
	res, err := r.db.ExecContext(ctx, query, owner, id, vid)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return apperr.NotFound("version not found")
	}
	if _, err = r.db.ExecContext(ctx, `DELETE FROM version_actions WHERE owner_id=$1 AND file_id=$2 AND created_at<clock_timestamp()-interval '24 hours'`, owner, id); err != nil {
		return err
	}
	res, err = r.db.ExecContext(ctx, `INSERT INTO version_actions(owner_id,request_id,file_id,version_id,expected_generation,restore,api_key_id)
 SELECT $1,$2,$3,$4,$5,$6,$7 WHERE (SELECT count(*) FROM version_actions WHERE owner_id=$1 AND file_id=$3)<256`, owner, a.RequestID, id, vid, a.Generation, restore, apikey.ID(ctx))
	if err != nil {
		return err
	}
	n, err = res.RowsAffected()
	if err == nil && n == 0 {
		return apperr.New(429, "version_limit", "too many version actions")
	}
	return err
}

// Versions serves one page of file history.
func (h *Handler) Versions(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	owner, id, ok := h.ownerAndID(w, r, "file")
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), metadataTimeout)
	defer cancel()
	limit := 11
	var after *uuid.UUID
	for key, values := range r.URL.Query() {
		if len(values) != 1 {
			httpx.WriteError(w, r, apperr.Validation("duplicate version parameter"))
			return
		}
		switch key {
		case "limit":
			n, err := strconv.Atoi(values[0])
			if err != nil || n < 1 || n > 11 {
				httpx.WriteError(w, r, apperr.Validation("limit must be 1 to 11"))
				return
			}
			limit = n
		case "after":
			v, err := uuid.Parse(values[0])
			if err != nil || v == uuid.Nil {
				httpx.WriteError(w, r, apperr.Validation("invalid version cursor"))
				return
			}
			after = &v
		default:
			httpx.WriteError(w, r, apperr.Validation("unknown version parameter"))
			return
		}
	}
	versions, err := h.svc.repo.Versions(ctx, owner, id, after, limit)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.JSON(w, 200, versions)
}

// ChangeVersion handles a request to restore or delete an archived revision.
func (h *Handler) ChangeVersion(w http.ResponseWriter, r *http.Request) {
	owner, id, ok := h.ownerAndID(w, r, "file")
	if !ok {
		return
	}
	ref, err := RequestContent(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var a VersionAction
	if err = httpx.DecodeJSON(w, r, &a, 1024); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if a.RequestID == uuid.Nil || a.Generation < 1 {
		httpx.WriteError(w, r, apperr.Validation("request ID and generation required"))
		return
	}
	restore := r.Method == http.MethodPost
	err = h.svc.withOwnerTx(r.Context(), owner, func(ctx context.Context, repo Repository) error {
		return repo.ChangeVersion(ctx, owner, id, ref.Version, a, restore)
	})
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if !restore && h.svc.wakeJanitor != nil {
		h.svc.wakeJanitor()
	}
	w.WriteHeader(http.StatusNoContent)
}
