package auth

import (
	"context"
	"net/http"
	"time"

	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/httpx"
)

const handlerTimeout = 10 * time.Second

type Handler struct {
	svc *Service
}

func NewHandler(svc *Service) *Handler { return &Handler{svc: svc} }

type loginRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
	TOTPCode string `json:"totp_code"`
}

type refreshRequest struct {
	RefreshToken string `json:"refresh_token"`
}

func (h *Handler) Login(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")

	var req loginRequest
	if err := httpx.DecodeJSON(w, r, &req, 1<<20); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if req.Email == "" || req.Password == "" {
		httpx.WriteError(w, r, apperr.Validation("email and password are required"))
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), handlerTimeout)
	defer cancel()
	pair, err := h.svc.Login(ctx, req.Email, req.Password, req.TOTPCode, r.UserAgent())
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.JSON(w, http.StatusOK, pair)
}

func (h *Handler) Refresh(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")

	var req refreshRequest
	if err := httpx.DecodeJSON(w, r, &req, 1<<20); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if req.RefreshToken == "" {
		httpx.WriteError(w, r, apperr.Validation("refresh_token is required"))
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), handlerTimeout)
	defer cancel()
	pair, err := h.svc.Refresh(ctx, req.RefreshToken, r.UserAgent())
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.JSON(w, http.StatusOK, pair)
}

func (h *Handler) Logout(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")

	var req refreshRequest
	if err := httpx.DecodeJSON(w, r, &req, 1<<20); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if req.RefreshToken == "" {
		httpx.WriteError(w, r, apperr.Validation("refresh_token is required"))
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), handlerTimeout)
	defer cancel()
	if err := h.svc.Logout(ctx, req.RefreshToken); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.NoContent(w)
}

type totpSetupRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

type totpConfirmRequest struct {
	Email string `json:"email"`
	Code  string `json:"code"`
}

type totpConfirmResponse struct {
	Enabled bool `json:"enabled"`
}

// SetupOTP verifies the caller's credentials and persists a freshly generated
// TOTP secret, returning the enrollment challenge (secret, QR code, otpauth URL).
// The factor becomes mandatory at login once the user confirms the code via
// ConfirmOTP.
func (h *Handler) SetupOTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")

	var req totpSetupRequest
	if err := httpx.DecodeJSON(w, r, &req, 1<<20); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if req.Email == "" || req.Password == "" {
		httpx.WriteError(w, r, apperr.Validation("email and password are required"))
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), handlerTimeout)
	defer cancel()
	setup, err := h.svc.SetupTOTP(ctx, req.Email, req.Password)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.JSON(w, http.StatusOK, setup)
}

// ConfirmOTP validates the TOTP code the user entered during enrollment. On
// success the persisted secret becomes the active second factor.
func (h *Handler) ConfirmOTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")

	var req totpConfirmRequest
	if err := httpx.DecodeJSON(w, r, &req, 1<<20); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if req.Email == "" || req.Code == "" {
		httpx.WriteError(w, r, apperr.Validation("email and code are required"))
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), handlerTimeout)
	defer cancel()
	if err := h.svc.ConfirmTOTP(ctx, req.Email, req.Code); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.JSON(w, http.StatusOK, totpConfirmResponse{Enabled: true})
}
