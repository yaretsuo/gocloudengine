package shares

import (
	"context"
	"encoding/hex"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/files"
	"github.com/yaretsuo/gocloudengine/internal/httpx"
)

const metadataTimeout = 10 * time.Second

type Handler struct {
	svc *Service
}

func NewHandler(svc *Service) *Handler {
	return &Handler{svc: svc}
}

type createRequest struct {
	ExpiresInSeconds *int64 `json:"expires_in_seconds"`
}

type createResponse struct {
	ID        uuid.UUID `json:"id"`
	FileID    uuid.UUID `json:"file_id"`
	Token     string    `json:"token"`
	URL       string    `json:"url"`
	ExpiresAt time.Time `json:"expires_at"`
}

func (h *Handler) Create(w http.ResponseWriter, r *http.Request) {
	ownerID, ok := httpx.UserID(r.Context())
	if !ok {
		httpx.WriteError(w, r, apperr.Unauthorized("authentication required"))
		return
	}
	fileID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpx.WriteError(w, r, apperr.Validation("invalid file id"))
		return
	}

	var req createRequest
	if r.ContentLength != 0 {
		if err := httpx.DecodeJSON(w, r, &req, 1<<20); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
	}

	ctx, cancel := context.WithTimeout(r.Context(), metadataTimeout)
	defer cancel()
	created, err := h.svc.Create(ctx, CreateInput{
		OwnerID:          ownerID,
		FileID:           fileID,
		ExpiresInSeconds: req.ExpiresInSeconds,
	})
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	w.Header().Set("Location", "/api/v1/shares/"+created.Share.ID.String())
	httpx.JSON(w, http.StatusCreated, createResponse{
		ID:        created.Share.ID,
		FileID:    created.Share.FileID,
		Token:     created.Token,
		URL:       created.URL,
		ExpiresAt: created.Share.ExpiresAt,
	})
}

func (h *Handler) Revoke(w http.ResponseWriter, r *http.Request) {
	ownerID, ok := httpx.UserID(r.Context())
	if !ok {
		httpx.WriteError(w, r, apperr.Unauthorized("authentication required"))
		return
	}
	shareID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpx.WriteError(w, r, apperr.Validation("invalid share id"))
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), metadataTimeout)
	defer cancel()
	if err := h.svc.Revoke(ctx, ownerID, shareID); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.NoContent(w)
}

// PublicDownload is unauthenticated: the token is the only capability. Expiry is
// enforced by the service/repository before any bytes are opened.
func (h *Handler) PublicDownload(unavailable http.HandlerFunc, landing func(http.ResponseWriter, *http.Request, files.File)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), metadataTimeout)
		download, err := h.svc.Open(ctx, chi.URLParam(r, "token"))
		cancel()
		if err != nil {
			if apperr.IsNotFound(err) {
				w.Header().Set("Cache-Control", "private, no-store")
				w.Header().Add("Vary", "Accept")
				if acceptsSharePage(r) {
					unavailable(w, r)
					return
				}
			}
			httpx.WriteError(w, r, err)
			return
		}
		defer download.Body.Close()

		w.Header().Set("Cache-Control", "private, no-store")
		w.Header().Add("Vary", "Accept, Sec-Fetch-Mode, Range")
		if showDownloadPage(r) {
			landing(w, r, download.File)
			return
		}

		disposition := mime.FormatMediaType("attachment", map[string]string{"filename": download.File.Name})
		if disposition == "" {
			disposition = "attachment"
		}
		w.Header().Set("Content-Type", download.File.MIME)
		w.Header().Set("Content-Disposition", disposition)
		w.Header().Set("X-Content-SHA256", hex.EncodeToString(download.File.SHA256))

		httpx.ServeDownload(w, r, download.File.Name, download.File.CreatedAt, download.Body)
	}
}

// Ordinary browser navigation gets the download page. Direct clients and
// explicit downloads keep the original attachment response, including Range.
func showDownloadPage(r *http.Request) bool {
	return r.Method == http.MethodGet && r.Header.Get("Sec-Fetch-Mode") == "navigate" &&
		r.Header.Get("Range") == "" && r.URL.Query().Get("download") != "1" && acceptsSharePage(r)
}

// Require an explicit HTML preference. Script clients with a wildcard or an
// equally preferred JSON type continue to receive the error envelope.
func acceptsSharePage(r *http.Request) bool {
	var html, json float64
	for _, header := range r.Header.Values("Accept") {
		for _, value := range strings.Split(header, ",") {
			kind, params, err := mime.ParseMediaType(value)
			if err != nil {
				continue
			}
			q := 1.0
			if raw, ok := params["q"]; ok {
				q, err = strconv.ParseFloat(raw, 64)
				if err != nil || !(q >= 0 && q <= 1) {
					continue
				}
			}
			switch kind {
			case "text/html":
				html = max(html, q)
			case "application/json":
				json = max(json, q)
			}
		}
	}
	return html > json
}

// List exposes active public-link metadata to the owning account.
func (h *Handler) List(w http.ResponseWriter, r *http.Request) {
	owner, ok := httpx.UserID(r.Context())
	if !ok {
		httpx.WriteError(w, r, apperr.Unauthorized("authentication required"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	page, err := h.svc.List(ctx, owner, r.URL.Query().Get("cursor"))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.JSON(w, http.StatusOK, page)
}
