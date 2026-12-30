package users

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/httpx"
	"github.com/yaretsuo/gocloudengine/internal/resource"
)

type Handler struct {
	svc *Service
}

func NewHandler(svc *Service) *Handler { return &Handler{svc: svc} }

type meResponse struct {
	ID              uuid.UUID `json:"id"`
	Email           string    `json:"email"`
	Role            string    `json:"role"`
	StartPage       string    `json:"start_page"`
	TOTPEnabled     bool      `json:"totp_enabled"`
	QuotaBytes      int64     `json:"quota_bytes"`
	QuotaBytesExact string    `json:"quota_bytes_exact"`
	QuotaUnlimited  bool      `json:"quota_unlimited"`
	UsedBytes       int64     `json:"used_bytes"`
	UsedBytesExact  string    `json:"used_bytes_exact"`
	ReservedBytes   int64     `json:"reserved_bytes"`
	CreatedAt       time.Time `json:"created_at"`
}

func (h *Handler) Me(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	userID, ok := httpx.UserID(r.Context())
	if !ok {
		httpx.WriteError(w, r, apperr.Unauthorized("authentication required"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	p, err := h.svc.Profile(ctx, userID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	quota := max(0, p.QuotaBytes)
	httpx.JSON(w, http.StatusOK, meResponse{
		ID:              p.ID,
		Email:           p.Email,
		Role:            httpx.UserRole(r.Context()),
		StartPage:       p.StartPage,
		TOTPEnabled:     p.TOTPEnabled,
		QuotaBytes:      quota,
		QuotaBytesExact: strconv.FormatInt(quota, 10),
		QuotaUnlimited:  p.QuotaBytes == resource.UnlimitedQuota,
		UsedBytes:       p.UsedBytes,
		UsedBytesExact:  strconv.FormatInt(p.UsedBytes, 10),
		ReservedBytes:   p.ReservedBytes,
		CreatedAt:       p.CreatedAt,
	})
}

// UpdatePreferences updates the authenticated account's workspace preferences.
func (h *Handler) UpdatePreferences(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	userID, ok := httpx.UserID(r.Context())
	if !ok {
		httpx.WriteError(w, r, apperr.Unauthorized("authentication required"))
		return
	}
	var req struct {
		StartPage string `json:"start_page"`
	}
	if err := httpx.DecodeJSON(w, r, &req, 1024); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	if err := h.svc.SetStartPage(ctx, userID, req.StartPage); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.NoContent(w)
}
