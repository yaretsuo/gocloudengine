package files

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/httpx"
)

type Handler struct {
	svc       *Service
	maxUpload int64
}

func NewHandler(svc *Service, maxUpload int64) *Handler {
	return &Handler{svc: svc, maxUpload: maxUpload}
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

	r.Body = http.MaxBytesReader(w, r.Body, h.maxUpload+multipartSlack)
	mr, err := r.MultipartReader()
	if err != nil {
		httpx.WriteError(w, r, apperr.Validation("multipart/form-data body is required"))
		return
	}

	part, err := findFilePart(mr)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			httpx.WriteError(w, r, apperr.PayloadTooLarge("request body is too large"))
			return
		}
		httpx.WriteError(w, r, apperr.Validation("invalid multipart body"))
		return
	}
	if part == nil {
		httpx.WriteError(w, r, apperr.Validation(`multipart part "file" is required`))
		return
	}
	defer part.Close()

	f, err := h.svc.Upload(r.Context(), UploadInput{
		OwnerID:  ownerID,
		FolderID: folderID,
		Name:     part.FileName(),
		Reader:   part,
	})
	if err != nil {
		writeUploadError(w, r, err)
		return
	}

	w.Header().Set("Location", "/api/v1/files/"+f.ID.String())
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

func (h *Handler) Download(w http.ResponseWriter, r *http.Request) {
	ownerID, id, ok := h.ownerAndID(w, r, "file")
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), metadataTimeout)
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

	http.ServeContent(w, r, d.File.Name, d.File.CreatedAt, d.Body)
}

func (h *Handler) Update(w http.ResponseWriter, r *http.Request) {
	ownerID, id, ok := h.ownerAndID(w, r, "file")
	if !ok {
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
		Name:       req.Name,
		MoveFolder: req.FolderID.Set,
		FolderID:   req.FolderID.Value,
	})
	if err != nil {
		httpx.WriteError(w, r, err)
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
	if err := h.svc.Delete(ctx, ownerID, id); err != nil {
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
	ID        uuid.UUID  `json:"id"`
	FolderID  *uuid.UUID `json:"folder_id"`
	Name      string     `json:"name"`
	Size      int64      `json:"size"`
	MIME      string     `json:"mime"`
	SHA256    string     `json:"sha256"`
	CreatedAt time.Time  `json:"created_at"`
}

func newFileResponse(f File) fileResponse {
	return fileResponse{
		ID:        f.ID,
		FolderID:  f.FolderID,
		Name:      f.Name,
		Size:      f.Size,
		MIME:      f.MIME,
		SHA256:    hex.EncodeToString(f.SHA256),
		CreatedAt: f.CreatedAt,
	}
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

func findFilePart(mr *multipart.Reader) (*multipart.Part, error) {
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		if part.FormName() == "file" {
			if part.FileName() == "" {
				_ = part.Close()
				return nil, apperr.Validation(`multipart part "file" must have a filename`)
			}
			return part, nil
		}
		_ = part.Close()
	}
}

func writeUploadError(w http.ResponseWriter, r *http.Request, err error) {
	var maxErr *http.MaxBytesError
	if errors.As(err, &maxErr) {
		httpx.WriteError(w, r, apperr.PayloadTooLarge("request body is too large"))
		return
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
