package files

import (
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"

	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/httpx"
)

// Search returns one page of active objects matching the requested name.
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
	query := r.URL.Query()
	page, err := h.svc.Search(r.Context(), owner, query.Get("q"), limit, query.Get("cursor"))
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
		Destination nullableUUID `json:"destination_id"`
	}
	if r.ContentLength != 0 {
		if err := httpx.DecodeJSON(w, r, &req, 4096); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
	}
	err := h.svc.Restore(r.Context(), owner, id, chi.URLParam(r, "kind"), TrashRestore{
		UseDestination: req.Destination.Set,
		DestinationID:  req.Destination.Value,
	})
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.NoContent(w)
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
