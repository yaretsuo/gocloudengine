package files

import (
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/httpx"
)

// Search returns one page of active objects matching the requested filters.
func (h *Handler) Search(w http.ResponseWriter, r *http.Request) {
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
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		httpx.WriteError(w, r, apperr.Validation("invalid search query"))
		return
	}
	page, err := h.svc.search(r.Context(), owner, query, limit)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.JSON(w, http.StatusOK, page)
}

// Trash lists retained files and folders for the authenticated owner.
func (h *Handler) Trash(w http.ResponseWriter, r *http.Request) {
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
	page, err := h.svc.Trash(r.Context(), owner, limit, r.URL.Query().Get("cursor"))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.JSON(w, http.StatusOK, page)
}

// Restore revives a retained object in its original or selected location.
func (h *Handler) Restore(w http.ResponseWriter, r *http.Request) {
	owner, id, ok := h.ownerAndID(w, r, "object")
	if !ok {
		return
	}
	var req struct {
		ExpectedDeletion *time.Time   `json:"expected_deleted_at"`
		Destination      nullableUUID `json:"destination_id"`
	}
	if r.ContentLength != 0 {
		if err := httpx.DecodeJSON(w, r, &req, 4096); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
	}
	err := h.svc.Restore(r.Context(), owner, id, chi.URLParam(r, "kind"), TrashRestore{
		ExpectedDeletion: req.ExpectedDeletion, UseDestination: req.Destination.Set,
		DestinationID: req.Destination.Value,
	})
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.NoContent(w)
}

// PurgeTrash schedules selected tombstones for the janitor.
func (h *Handler) PurgeTrash(w http.ResponseWriter, r *http.Request) {
	owner, ok := httpx.UserID(r.Context())
	if !ok {
		httpx.WriteError(w, r, apperr.Unauthorized("authentication required"))
		return
	}
	var req struct {
		Items []TrashTarget `json:"items"`
	}
	if err := httpx.DecodeJSON(w, r, &req, 8192); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	queued, err := h.svc.PurgeTrash(r.Context(), owner, req.Items)
	writeTrashQueued(w, r, queued, err)
}

// EmptyTrash schedules every retained item belonging to the caller.
func (h *Handler) EmptyTrash(w http.ResponseWriter, r *http.Request) {
	owner, ok := httpx.UserID(r.Context())
	if !ok {
		httpx.WriteError(w, r, apperr.Unauthorized("authentication required"))
		return
	}
	queued, err := h.svc.EmptyTrash(r.Context(), owner)
	writeTrashQueued(w, r, queued, err)
}

func writeTrashQueued(w http.ResponseWriter, r *http.Request, queued int64, err error) {
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.JSON(w, http.StatusAccepted, struct {
		Queued int64 `json:"queued"`
	}{queued})
}

// TrashPurgeStatus reports whether the caller has items awaiting the janitor.
func (h *Handler) TrashPurgeStatus(w http.ResponseWriter, r *http.Request) {
	owner, ok := httpx.UserID(r.Context())
	if !ok {
		httpx.WriteError(w, r, apperr.Unauthorized("authentication required"))
		return
	}
	pending, err := h.svc.TrashPurgePending(r.Context(), owner)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	httpx.JSON(w, http.StatusOK, struct {
		Pending bool `json:"pending"`
	}{pending})
}

func catalogLimitFromQuery(r *http.Request) (int, error) {
	raw := r.URL.Query().Get("limit")
	if raw == "" {
		return 0, nil
	}
	limit, err := strconv.Atoi(raw)
	if err != nil || limit == 0 {
		return 0, apperr.Validation("limit must be between 1 and 100")
	}
	return limit, nil
}
