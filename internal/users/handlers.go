package users

import (
	"context"
	"net/http"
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
	ID             uuid.UUID `json:"id"`
	Email          string    `json:"email"`
	Role           string    `json:"role"`
	QuotaBytes     int64     `json:"quota_bytes"`
	QuotaUnlimited bool      `json:"quota_unlimited"`
	UsedBytes      int64     `json:"used_bytes"`
	ReservedBytes  int64     `json:"reserved_bytes"`
	CreatedAt      time.Time `json:"created_at"`
}

func (h *Handler) Me(w http.ResponseWriter, r *http.Request) {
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
	httpx.JSON(w, http.StatusOK, meResponse{
		ID:             p.ID,
		Email:          p.Email,
		Role:           httpx.UserRole(r.Context()),
		QuotaBytes:     max(0, p.QuotaBytes),
		QuotaUnlimited: p.QuotaBytes == resource.UnlimitedQuota,
		UsedBytes:      p.UsedBytes,
		ReservedBytes:  p.ReservedBytes,
		CreatedAt:      p.CreatedAt,
	})
}
