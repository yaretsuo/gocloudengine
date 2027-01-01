package files

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/yaretsuo/gocloudengine/internal/apikey"
	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/httpx"
)

type folderResponse struct {
	ID        uuid.UUID  `json:"id"`
	ParentID  *uuid.UUID `json:"parent_id"`
	Name      string     `json:"name"`
	Starred   bool       `json:"starred"`
	CreatedAt time.Time  `json:"created_at"`
}

type folderListResponse struct {
	Items      []folderResponse `json:"items"`
	NextCursor *string          `json:"next_cursor"`
	HasMore    bool             `json:"has_more"`
}

type createFolderRequest struct {
	Name     string       `json:"name"`
	ParentID nullableUUID `json:"parent_id"`
}

type updateFolderRequest struct {
	Name     *string      `json:"name"`
	ParentID nullableUUID `json:"parent_id"`
}

func (h *Handler) CreateFolder(w http.ResponseWriter, r *http.Request) {
	ownerID, ok := httpx.UserID(r.Context())
	if !ok {
		httpx.WriteError(w, r, apperr.Unauthorized("authentication required"))
		return
	}
	var req createFolderRequest
	if err := httpx.DecodeJSON(w, r, &req, 1<<20); err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), metadataTimeout)
	defer cancel()
	folder, err := h.svc.CreateFolder(ctx, ownerID, req.Name, req.ParentID.Value)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.JSON(w, http.StatusCreated, newFolderResponse(folder))
}

func (h *Handler) ListFolders(w http.ResponseWriter, r *http.Request) {
	ownerID, ok := httpx.UserID(r.Context())
	if !ok {
		httpx.WriteError(w, r, apperr.Unauthorized("authentication required"))
		return
	}
	parentID, err := uuidQueryParam(r, "parent_id")
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	limit := DefaultFolderPageSize
	if raw := r.URL.Query().Get("limit"); raw != "" {
		n, e := strconv.Atoi(raw)
		if e != nil || n < 1 || n > MaxFolderPageSize {
			httpx.WriteError(w, r, apperr.Validation("folder limit must be between 1 and 1000"))
			return
		}
		limit = n
	}
	ctx, cancel := context.WithTimeout(r.Context(), metadataTimeout)
	defer cancel()
	page, err := h.svc.ListFolders(ctx, ownerID, parentID, limit, r.URL.Query().Get("cursor"))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	items := make([]folderResponse, 0, len(page.Items))
	for _, f := range page.Items {
		items = append(items, newFolderResponse(f))
	}
	httpx.JSON(w, http.StatusOK, folderListResponse{Items: items, NextCursor: folderNextCursor(page.NextCursor), HasMore: page.NextCursor != ""})
}

func (h *Handler) GetFolder(w http.ResponseWriter, r *http.Request) {
	ownerID, id, ok := h.ownerAndID(w, r, "folder")
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), metadataTimeout)
	defer cancel()
	folder, err := h.svc.GetFolder(ctx, ownerID, id)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.JSON(w, http.StatusOK, newFolderResponse(folder))
}

func (h *Handler) UpdateFolder(w http.ResponseWriter, r *http.Request) {
	ownerID, id, ok := h.ownerAndID(w, r, "folder")
	if !ok {
		return
	}
	expected, err := sourceCondition(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var req updateFolderRequest
	if err := httpx.DecodeJSON(w, r, &req, 1<<20); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if req.Name == nil && !req.ParentID.Set {
		httpx.WriteError(w, r, apperr.Validation("nothing to update"))
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), metadataTimeout)
	defer cancel()
	folder, err := h.svc.UpdateFolder(ctx, ownerID, id, FolderUpdate{
		expected:   expected,
		Name:       req.Name,
		MoveParent: req.ParentID.Set,
		ParentID:   req.ParentID.Value,
	})
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if p, ok := apikey.From(ctx); ok && !p.Permissions.Allows(apikey.Read) {
		httpx.NoContent(w)
		return
	}
	httpx.JSON(w, http.StatusOK, newFolderResponse(folder))
}

func (h *Handler) DeleteFolder(w http.ResponseWriter, r *http.Request) {
	ownerID, id, ok := h.ownerAndID(w, r, "folder")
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
	if err := h.svc.deleteFolder(ctx, ownerID, id, expected); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.NoContent(w)
}

func newFolderResponse(f Folder) folderResponse {
	return folderResponse{
		ID:        f.ID,
		ParentID:  f.ParentID,
		Name:      f.Name,
		Starred:   f.Starred,
		CreatedAt: f.CreatedAt,
	}
}

func folderNextCursor(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}
