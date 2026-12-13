package files

import (
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"net/http"

	"github.com/google/uuid"

	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/httpx"
	"github.com/yaretsuo/gocloudengine/internal/storage"
)

// Copy creates an independent file from an authorized source snapshot.
func (h *Handler) Copy(w http.ResponseWriter, r *http.Request) {
	owner, id, ok := h.ownerAndID(w, r, "file")
	if !ok {
		return
	}
	var req struct {
		Destination nullableUUID `json:"destination_id"`
	}
	if err := httpx.DecodeJSON(w, r, &req, 4096); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if !req.Destination.Set {
		httpx.WriteError(w, r, apperr.Validation("destination_id is required"))
		return
	}
	file, err := h.svc.Copy(r.Context(), owner, id, req.Destination.Value)
	if err != nil {
		writeUploadError(w, r, err)
		return
	}
	httpx.JSON(w, http.StatusCreated, newFileResponse(file))
}

// Copy snapshots a live source under the same owner lock as move, trash and
// purge. Local.Open pins the immutable inode through unlink. No bytes are
// streamed until that transaction commits and the upload pipeline admits T1.
func (s *Service) Copy(ctx context.Context, owner, id uuid.UUID, dest *uuid.UUID) (File, error) {
	return s.Upload(ctx, UploadInput{
		OwnerID: owner, FolderID: dest,
		OpenCopySource: func(ctx context.Context) (File, io.ReadCloser, error) {
			return s.openCopySource(ctx, owner, id, dest)
		},
	})
}

func (s *Service) openCopySource(ctx context.Context, owner, id uuid.UUID, dest *uuid.UUID) (File, io.ReadCloser, error) {
	var source File
	var reader io.ReadSeekCloser
	err := s.withOwnerTx(ctx, owner, func(ctx context.Context, repo Repository) error {
		var err error
		source, err = repo.FileByID(ctx, owner, id)
		if err != nil {
			return err
		}
		if dest != nil {
			owned, err := repo.FolderOwned(ctx, owner, *dest)
			if err != nil {
				return err
			}
			if !owned {
				return apperr.NotFound("folder not found")
			}
		}
		if source.Size > s.uploader.MaxUploadBytes() {
			return apperr.PayloadTooLarge("file exceeds the copy size limit")
		}
		if source.Size < 0 || len(source.SHA256) != sha256.Size {
			return apperr.Conflict("source integrity cannot be verified")
		}
		var n int64
		reader, n, err = s.storage.Open(ctx, source.StorageKey)
		if errors.Is(err, storage.ErrNotFound) || (err == nil && n != source.Size) {
			return apperr.Conflict("source content is unavailable or changed")
		}
		return err
	})
	// In particular, COMMIT can fail after Open succeeded.
	return source, reader, err
}
