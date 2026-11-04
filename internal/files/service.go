package files

import (
	"bufio"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/storage"
)

const (
	DefaultPageSize = 50
	MaxPageSize     = 200
	metadataTimeout = 10 * time.Second
	txTimeout       = 15 * time.Second
	cleanupTimeout  = 5 * time.Second
	sniffLen        = 512
	defaultMIMEType = "application/octet-stream"
	multipartSlack  = 4 << 20
)

type Service struct {
	repo      Repository
	tx        database.Transactor
	storage   storage.Storage
	maxUpload int64
	now       func() time.Time
	log       *slog.Logger
}

func NewService(repo Repository, tx database.Transactor, store storage.Storage, maxUpload int64, log *slog.Logger) *Service {
	if log == nil {
		log = slog.Default()
	}
	return &Service{
		repo:      repo,
		tx:        tx,
		storage:   store,
		maxUpload: maxUpload,
		now:       time.Now,
		log:       log,
	}
}

type UploadInput struct {
	OwnerID  uuid.UUID
	FolderID *uuid.UUID
	Name     string
	Reader   io.Reader
}

// Upload streams the input to storage while hashing it, then commits metadata in
// a transaction. Transaction errors leave the object intact: COMMIT may have
// succeeded even when its response was lost.
func (s *Service) Upload(ctx context.Context, in UploadInput) (File, error) {
	name, err := SanitizeName(in.Name)
	if err != nil {
		return File{}, err
	}
	if in.Reader == nil {
		return File{}, apperr.Validation("file part is required")
	}

	metaCtx, cancel := context.WithTimeout(ctx, metadataTimeout)
	if in.FolderID != nil {
		owned, err := s.repo.FolderOwned(metaCtx, in.OwnerID, *in.FolderID)
		if err != nil {
			cancel()
			return File{}, err
		}
		if !owned {
			cancel()
			return File{}, apperr.NotFound("folder not found")
		}
	}
	quota, used, err := s.repo.QuotaUsage(metaCtx, in.OwnerID)
	cancel()
	if err != nil {
		return File{}, err
	}

	available := quota - used
	if available < 0 {
		available = 0
	}
	readLimit := min(available, s.maxUpload)
	limited := io.LimitReader(in.Reader, readLimit+1)

	buffered := bufio.NewReaderSize(limited, sniffLen)
	head, err := buffered.Peek(sniffLen)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, bufio.ErrBufferFull) {
		return File{}, fmt.Errorf("sniff upload: %w", err)
	}
	contentType := detectMIME(head, name)

	key := storage.NewKey()
	hasher := sha256.New()
	written, err := s.storage.Put(ctx, key, io.TeeReader(buffered, hasher))
	if err != nil {
		return File{}, fmt.Errorf("store upload: %w", err)
	}

	if written > s.maxUpload {
		s.cleanup(ctx, key)
		return File{}, apperr.PayloadTooLarge("file exceeds the maximum upload size")
	}
	if written > available {
		s.cleanup(ctx, key)
		return File{}, apperr.QuotaExceeded("storage quota exceeded")
	}

	f := File{
		OwnerID:    in.OwnerID,
		FolderID:   in.FolderID,
		Name:       name,
		Size:       written,
		MIME:       contentType,
		SHA256:     hasher.Sum(nil),
		StorageKey: key,
	}

	txCtx, cancel := context.WithTimeout(ctx, txTimeout)
	defer cancel()
	err = s.tx.WithTx(txCtx, func(ctx context.Context, q database.Querier) error {
		repo := s.repo.WithTx(q)

		quota, err := repo.LockUserQuota(ctx, in.OwnerID)
		if err != nil {
			return err
		}
		used, err := repo.UsedBytes(ctx, in.OwnerID)
		if err != nil {
			return err
		}
		if written > quota-used {
			return apperr.QuotaExceeded("storage quota exceeded")
		}
		if in.FolderID != nil {
			owned, err := repo.FolderOwned(ctx, in.OwnerID, *in.FolderID)
			if err != nil {
				return err
			}
			if !owned {
				return apperr.NotFound("folder not found")
			}
		}

		created, err := repo.CreateFile(ctx, f)
		if err != nil {
			return err
		}
		f = created
		return nil
	})
	if err != nil {
		// WithTx cannot distinguish a rollback from an unknown COMMIT outcome.
		// Keep the blob until a safe operation-based reconciliation exists.
		s.log.Warn("upload transaction failed; retaining object",
			"storage_key", key, "owner_id", in.OwnerID, "error", err)
		return File{}, err
	}
	return f, nil
}

func (s *Service) List(ctx context.Context, ownerID uuid.UUID, folderID *uuid.UUID, limit int, rawCursor string) (Page, error) {
	if limit <= 0 {
		limit = DefaultPageSize
	}
	if limit > MaxPageSize {
		return Page{}, apperr.Validation(fmt.Sprintf("limit must be at most %d", MaxPageSize))
	}
	if folderID != nil {
		owned, err := s.repo.FolderOwned(ctx, ownerID, *folderID)
		if err != nil {
			return Page{}, err
		}
		if !owned {
			return Page{}, apperr.NotFound("folder not found")
		}
	}

	var after *Cursor
	if rawCursor != "" {
		c, err := decodeCursor(rawCursor)
		if err != nil {
			return Page{}, err
		}
		after = &c
	}

	items, err := s.repo.ListFiles(ctx, ownerID, folderID, after, limit+1)
	if err != nil {
		return Page{}, err
	}

	next := ""
	if len(items) > limit {
		next = cursorFromFile(items[limit-1])
		items = items[:limit]
	}
	return Page{Items: items, NextCursor: next}, nil
}

func (s *Service) Get(ctx context.Context, ownerID, id uuid.UUID) (File, error) {
	return s.repo.FileByID(ctx, ownerID, id)
}

// Download opens the stored object and verifies that its size matches metadata.
func (s *Service) Download(ctx context.Context, ownerID, id uuid.UUID) (Download, error) {
	f, err := s.repo.FileByID(ctx, ownerID, id)
	if err != nil {
		return Download{}, err
	}
	body, size, err := s.storage.Open(ctx, f.StorageKey)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			s.log.Error("file object is missing from storage",
				"file_id", f.ID, "storage_key", f.StorageKey)
			return Download{}, apperr.Internal(fmt.Errorf("file content is unavailable"))
		}
		return Download{}, err
	}
	if size != f.Size {
		_ = body.Close()
		s.log.Error("file object size mismatch",
			"file_id", f.ID, "storage_key", f.StorageKey, "db_size", f.Size, "disk_size", size)
		return Download{}, apperr.Internal(fmt.Errorf("file content is corrupted"))
	}
	return Download{File: f, Body: body, Size: size}, nil
}

type Update struct {
	Name       *string
	MoveFolder bool // when true, FolderID is applied (nil means the root)
	FolderID   *uuid.UUID
}

func (s *Service) Update(ctx context.Context, ownerID, id uuid.UUID, upd Update) (File, error) {
	if upd.Name == nil && !upd.MoveFolder {
		return File{}, apperr.Validation("nothing to update")
	}

	var name string
	if upd.Name != nil {
		var err error
		name, err = SanitizeName(*upd.Name)
		if err != nil {
			return File{}, err
		}
	}

	txCtx, cancel := context.WithTimeout(ctx, txTimeout)
	defer cancel()

	var updated File
	err := s.tx.WithTx(txCtx, func(ctx context.Context, q database.Querier) error {
		repo := s.repo.WithTx(q)
		var err error
		if upd.MoveFolder {
			// Serialize changes to tree membership with folder create, move and
			// deletion. Uploads lock the same owner row via LockUserQuota.
			if err := repo.LockOwner(ctx, ownerID); err != nil {
				return err
			}
			if upd.FolderID != nil {
				owned, err := repo.FolderOwned(ctx, ownerID, *upd.FolderID)
				if err != nil {
					return err
				}
				if !owned {
					return apperr.NotFound("folder not found")
				}
			}
			updated, err = repo.MoveFile(ctx, ownerID, id, upd.FolderID)
			if err != nil {
				return err
			}
		}
		if upd.Name != nil {
			updated, err = repo.RenameFile(ctx, ownerID, id, name)
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return File{}, err
	}
	return updated, nil
}

func (s *Service) Delete(ctx context.Context, ownerID, id uuid.UUID) error {
	_, err := s.repo.SoftDeleteFile(ctx, ownerID, id, s.now())
	return err
}

func (s *Service) cleanup(ctx context.Context, key string) {
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()
	if err := s.storage.Delete(cleanupCtx, key); err != nil {
		s.log.Error("failed to remove orphaned object", "storage_key", key, "error", err)
	}
}

func detectMIME(head []byte, name string) string {
	if len(head) == 0 {
		return defaultMIMEType
	}
	contentType := http.DetectContentType(head)
	if contentType == defaultMIMEType {
		if byExt := mime.TypeByExtension(strings.ToLower(filepath.Ext(name))); byExt != "" {
			return byExt
		}
	}
	return contentType
}
