package files

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"mime"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/yaretsuo/gocloudengine/internal/apikey"
	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/httpx"
)

type Handler struct {
	svc          *Service
	maxUpload    int64
	keyDownloads struct {
		sync.Mutex
		active int
		owners map[uuid.UUID]int
	}
}

func NewHandler(svc *Service, maxUpload int64) *Handler {
	return &Handler{svc: svc, maxUpload: maxUpload}
}

// MediaSource shares the owner-scoped metadata and storage checks with downloads.
func (h *Handler) MediaSource() *Service { return h.svc }

// CheckDownload performs owner/active-file admission without opening a reader.
func (h *Handler) CheckDownload(ctx context.Context, owner, file uuid.UUID) (int64, error) {
	f, err := h.svc.Get(ctx, owner, file)
	return f.Generation, err
}

func (h *Handler) uploadLimit() (int64, bool) {
	if h.svc.uploader == nil {
		return h.maxUpload, false
	}
	limit := h.svc.uploader.MaxUploadBytes()
	if h.maxUpload > 0 {
		limit = min(limit, h.maxUpload)
	}
	return limit, limit > 0 && limit <= math.MaxInt64-multipartSlack
}

// UploadLimits describes the configured per-file ceiling. The pipeline still
// checks staging, journal capacity and the owner's live reservation and quota.
func (h *Handler) UploadLimits(w http.ResponseWriter, r *http.Request) {
	if _, ok := httpx.UserID(r.Context()); !ok {
		httpx.WriteError(w, r, apperr.Unauthorized("authentication required"))
		return
	}
	limit, enabled := h.uploadLimit()
	w.Header().Set("Cache-Control", "private, no-store")
	httpx.JSON(w, http.StatusOK, struct {
		MaxFileBytes int64 `json:"max_file_bytes"`
		Enabled      bool  `json:"enabled"`
	}{limit, enabled})
}

func (h *Handler) Upload(w http.ResponseWriter, r *http.Request) {
	ownerID, ok := httpx.UserID(r.Context())
	if !ok {
		httpx.WriteError(w, r, apperr.Unauthorized("authentication required"))
		return
	}
	folderID, err := folderIDFromQuery(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	limit, enabled := h.uploadLimit()
	if !enabled || r.ContentLength > limit+multipartSlack {
		// Avoid draining a large rejected HTTP/1 request. HTTP/2 keeps its
		// own stream lifecycle. Per-part and raw-body limits still apply.
		if r.ProtoMajor == 1 {
			r.Close = true
			w.Header().Set("Connection", "close")
		}
		if !enabled {
			writeUploadError(w, r, UploadUnavailable())
		} else {
			writeUploadError(w, r, apperr.PayloadTooLarge("request exceeds the maximum upload size"))
		}
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, limit+multipartSlack)
	f, err := h.svc.UploadHTTP(w, r, ownerID, folderID)
	if err != nil {
		writeUploadError(w, r, err)
		return
	}

	if r.Context().Err() != nil {
		return
	}
	w.Header().Set("Location", "/api/v1/files/"+f.ID.String())
	if key, ok := apikey.From(r.Context()); ok && !key.Permissions.Allows(apikey.Read) {
		// As with resumable uploads, an auto-renamed file would disclose
		// existing names. Return only the identifier of the new object.
		httpx.JSON(w, http.StatusCreated, struct {
			ID uuid.UUID `json:"id"`
		}{f.ID})
		return
	}
	httpx.JSON(w, http.StatusCreated, newFileResponse(f))
}

func (h *Handler) List(w http.ResponseWriter, r *http.Request) {
	ownerID, ok := httpx.UserID(r.Context())
	if !ok {
		httpx.WriteError(w, r, apperr.Unauthorized("authentication required"))
		return
	}
	folderID, err := folderIDFromQuery(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	limit, err := limitFromQuery(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), metadataTimeout)
	defer cancel()
	page, err := h.svc.List(ctx, ownerID, folderID, limit, r.URL.Query().Get("cursor"))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	items := make([]fileResponse, 0, len(page.Items))
	for _, f := range page.Items {
		items = append(items, newFileResponse(f))
	}
	var next *string
	if page.NextCursor != "" {
		next = &page.NextCursor
	}
	httpx.JSON(w, http.StatusOK, listResponse{Items: items, NextCursor: next})
}

func (h *Handler) Get(w http.ResponseWriter, r *http.Request) {
	ownerID, id, ok := h.ownerAndID(w, r, "file")
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), metadataTimeout)
	defer cancel()

	f, err := h.svc.Get(ctx, ownerID, id)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.JSON(w, http.StatusOK, newFileResponse(f))
}

// Bound long-lived readers separately from request rate, using the same
// per-owner and process ceilings as the media player. Never queue readers.
func (h *Handler) acquireKeyDownload(owner uuid.UUID) (release func(), ok bool) {
	const perOwner, global = 4, 32
	d := &h.keyDownloads
	d.Lock()
	defer d.Unlock()
	if d.active >= global || d.owners[owner] >= perOwner {
		return nil, false
	}
	if d.owners == nil {
		d.owners = make(map[uuid.UUID]int)
	}
	d.active++
	d.owners[owner]++
	return func() {
		d.Lock()
		defer d.Unlock()
		d.active--
		d.owners[owner]--
		if d.owners[owner] == 0 {
			delete(d.owners, owner)
		}
	}, true
}

func (h *Handler) Download(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ownerID, id, ok := h.ownerAndID(w, r, "file")
	if !ok {
		return
	}
	if _, personal := apikey.From(r.Context()); personal {
		release, ok := h.acquireKeyDownload(ownerID)
		if !ok {
			w.Header().Set("Retry-After", "1")
			httpx.WriteError(w, r, apperr.New(http.StatusTooManyRequests, "rate_limited", "too many active downloads"))
			return
		}
		defer release()
	}
	ctx, cancel := context.WithTimeout(r.Context(), metadataTimeout)
	if chi.URLParam(r, "vid") != "" {
		ref, err := RequestContent(r)
		if err != nil {
			cancel()
			httpx.WriteError(w, r, err)
			return
		}
		ctx = WithContent(ctx, ref)
	}
	d, err := h.svc.Download(ctx, ownerID, id)
	cancel()
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	defer d.Body.Close()

	disposition := mime.FormatMediaType("attachment", map[string]string{"filename": d.File.Name})
	if disposition == "" {
		disposition = "attachment"
	}
	w.Header().Set("Content-Type", d.File.MIME)
	w.Header().Set("Content-Disposition", disposition)
	w.Header().Set("X-Content-SHA256", hex.EncodeToString(d.File.SHA256))

	w.Header().Set("ETag", `"`+d.File.VersionID.String()+"-"+strconv.FormatInt(d.File.Generation, 10)+`"`)
	httpx.ServeDownload(w, r, d.File.Name, time.Time{}, d.Body)
}

func (h *Handler) Update(w http.ResponseWriter, r *http.Request) {
	ownerID, id, ok := h.ownerAndID(w, r, "file")
	if !ok {
		return
	}

	expected, err := sourceCondition(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var req updateRequest
	if err := httpx.DecodeJSON(w, r, &req, 1<<20); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if req.Name == nil && !req.FolderID.Set {
		httpx.WriteError(w, r, apperr.Validation("nothing to update"))
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), metadataTimeout)
	defer cancel()
	f, err := h.svc.Update(ctx, ownerID, id, Update{
		expected:   expected,
		Name:       req.Name,
		MoveFolder: req.FolderID.Set,
		FolderID:   req.FolderID.Value,
	})
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if p, ok := apikey.From(ctx); ok && !p.Permissions.Allows(apikey.Read) {
		httpx.NoContent(w)
		return
	}
	httpx.JSON(w, http.StatusOK, newFileResponse(f))
}

func (h *Handler) Delete(w http.ResponseWriter, r *http.Request) {
	ownerID, id, ok := h.ownerAndID(w, r, "file")
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), metadataTimeout)
	defer cancel()
	expected, err := sourceCondition(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if err := h.svc.deleteFile(ctx, ownerID, id, expected); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.NoContent(w)
}

func (h *Handler) ownerAndID(w http.ResponseWriter, r *http.Request, kind string) (uuid.UUID, uuid.UUID, bool) {
	ownerID, ok := httpx.UserID(r.Context())
	if !ok {
		httpx.WriteError(w, r, apperr.Unauthorized("authentication required"))
		return uuid.Nil, uuid.Nil, false
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpx.WriteError(w, r, apperr.Validation("invalid "+kind+" id"))
		return uuid.Nil, uuid.Nil, false
	}
	return ownerID, id, true
}

type fileResponse struct {
	VersionID  uuid.UUID  `json:"version_id"`
	Generation int64      `json:"generation"`
	ID         uuid.UUID  `json:"id"`
	FolderID   *uuid.UUID `json:"folder_id"`
	Name       string     `json:"name"`
	Size       int64      `json:"size"`
	SizeExact  string     `json:"size_exact,omitempty"`
	MIME       string     `json:"mime"`
	SHA256     string     `json:"sha256"`
	Starred    bool       `json:"starred"`
	CreatedAt  time.Time  `json:"created_at"`
}

func newFileResponse(f File) fileResponse {
	return fileResponse{
		VersionID: f.VersionID, Generation: f.Generation,
		ID:        f.ID,
		FolderID:  f.FolderID,
		Name:      f.Name,
		Size:      f.Size,
		SizeExact: exactFileSize(f.Size),
		MIME:      f.MIME,
		SHA256:    hex.EncodeToString(f.SHA256),
		Starred:   f.Starred,
		CreatedAt: f.CreatedAt,
	}
}

// Keep the existing numeric field and supply an exact value where JSON readers
// using IEEE-754 cannot safely represent the size of legacy file records.
func exactFileSize(size int64) string {
	if size <= 1<<53-1 {
		return ""
	}
	return strconv.FormatInt(size, 10)
}

type listResponse struct {
	Items      []fileResponse `json:"items"`
	NextCursor *string        `json:"next_cursor"`
}

type updateRequest struct {
	Name     *string      `json:"name"`
	FolderID nullableUUID `json:"folder_id"`
}

type nullableUUID struct {
	Set   bool
	Value *uuid.UUID
}

func (n *nullableUUID) UnmarshalJSON(data []byte) error {
	n.Set = true
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		n.Value = nil
		return nil
	}
	var raw string
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	id, err := uuid.Parse(raw)
	if err != nil {
		return err
	}
	n.Value = &id
	return nil
}

func writeUploadError(w http.ResponseWriter, r *http.Request, err error) {
	var maxErr *http.MaxBytesError
	if errors.As(err, &maxErr) {
		err = apperr.PayloadTooLarge("request body is too large")
	}
	// A browser may receive the status and headers of an early rejection
	// before transport closure interrupts the JSON body.
	var app *apperr.Error
	if errors.As(err, &app) && (app.Status == http.StatusRequestEntityTooLarge || app.Status == http.StatusServiceUnavailable) {
		w.Header().Set("X-Upload-Error-Code", app.Code)
	}
	httpx.WriteError(w, r, err)
}

func folderIDFromQuery(r *http.Request) (*uuid.UUID, error) {
	return uuidQueryParam(r, "folder_id")
}

// uuidQueryParam parses an optional UUID query parameter. An empty value means
// "not provided" and yields nil.
func uuidQueryParam(r *http.Request, key string) (*uuid.UUID, error) {
	raw := r.URL.Query().Get(key)
	if raw == "" {
		return nil, nil
	}
	id, err := uuid.Parse(raw)
	if err != nil {
		return nil, apperr.Validation("invalid " + key)
	}
	return &id, nil
}

func limitFromQuery(r *http.Request) (int, error) {
	raw := r.URL.Query().Get("limit")
	if raw == "" {
		return DefaultPageSize, nil
	}
	limit, err := strconv.Atoi(raw)
	if err != nil || limit < 1 || limit > MaxPageSize {
		return 0, apperr.Validation("limit must be between 1 and 200")
	}
	return limit, nil
}
