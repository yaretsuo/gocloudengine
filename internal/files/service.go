package files

import (
	"context"
	"crypto/rand"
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

	"github.com/yaretsuo/gocloudengine/internal/apikey"
	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/storage"
)

const (
	DefaultPageSize = 50
	MaxPageSize     = 200
	metadataTimeout = 10 * time.Second
	txTimeout       = 15 * time.Second
	defaultMIMEType = "application/octet-stream"
	multipartSlack  = 4 << 20
)

type Service struct {
	searchKey      [32]byte
	trashRetention time.Duration
	wakeJanitor    func()
	uploader       UploadWriter
	repo           Repository
	tx             database.Transactor
	storage        storage.Storage
	maxUpload      int64
	now            func() time.Time
	log            *slog.Logger
}

func NewService(repo Repository, tx database.Transactor, store storage.Storage, maxUpload int64, log *slog.Logger) *Service {
	if log == nil {
		log = slog.Default()
	}
	var key [32]byte
	rand.Read(key[:])
	return &Service{
		searchKey:      key,
		trashRetention: defaultTrashRetention,
		repo:           repo,
		tx:             tx,
		storage:        store,
		maxUpload:      maxUpload,
		now:            time.Now,
		log:            log,
	}
}

type UploadInput struct {
	OwnerID  uuid.UUID
	FolderID *uuid.UUID
	Name     string
	Reader   io.Reader
	// OpenCopySource runs only after runtime admission. The pipeline owns
	// any returned reader, even if the snapshot transaction failed.
	OpenCopySource func(context.Context) (File, io.ReadCloser, error)
}

// UploadWriter is injected by the composition root. Without it, both entry
// points fail closed; there is no legacy storage/metadata fallback.
type UploadWriter interface {
	MaxUploadBytes() int64
	Upload(context.Context, UploadInput) (File, error)
	UploadHTTP(http.ResponseWriter, *http.Request, uuid.UUID, *uuid.UUID) (File, error)
}

func (s *Service) WithUploader(writer UploadWriter) (*Service, error) {
	if writer == nil || writer.MaxUploadBytes() <= 0 || s.maxUpload < 0 ||
		(s.maxUpload > 0 && writer.MaxUploadBytes() > s.maxUpload) {
		return nil, fmt.Errorf("upload writer exceeds service size policy")
	}
	clone := *s
	clone.uploader = writer
	return &clone, nil
}

func UploadUnavailable() error {
	return apperr.New(http.StatusServiceUnavailable, "upload_unavailable", "uploads are temporarily unavailable")
}

func (s *Service) Upload(ctx context.Context, in UploadInput) (File, error) {
	if s.uploader == nil {
		return File{}, UploadUnavailable()
	}
	return s.uploader.Upload(ctx, in)
}

func (s *Service) UploadHTTP(w http.ResponseWriter, r *http.Request, owner uuid.UUID, folder *uuid.UUID) (File, error) {
	if s.uploader == nil {
		return File{}, UploadUnavailable()
	}
	return s.uploader.UploadHTTP(w, r, owner, folder)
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
	ref, _ := ctx.Value(contentKey{}).(ContentRef)
	var f File
	var err error
	if ref.Version != uuid.Nil {
		f, err = s.repo.VersionByID(ctx, ownerID, id, ref.Version)
	} else {
		f, err = s.repo.FileByID(ctx, ownerID, id)
	}
	if err == nil && ref.Generation != 0 && ref.Generation != f.Generation {
		return File{}, apperr.NotFound("content changed")
	}
	return f, err
}

// Download acquires metadata/content under ctx. On success the caller owns
// Body and must close it after serving (also HEAD/Range). The body outlives ctx
// as specified by storage.Storage.Open; ctx is not a transfer deadline.
func (s *Service) Download(ctx context.Context, ownerID, id uuid.UUID) (Download, error) {
	f, err := s.Get(ctx, ownerID, id)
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
	expected   nullableUUID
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

	var updated File
	err := s.withOwnerTx(ctx, ownerID, func(ctx context.Context, repo Repository) error {
		current, err := repo.FileByID(ctx, ownerID, id)
		if err != nil {
			return err
		}
		if err := upd.expected.checkParent(current.FolderID); err != nil {
			return err
		}
		dest, finalName := current.FolderID, current.Name
		if upd.MoveFolder {
			if upd.FolderID != nil {
				owned, err := repo.FolderOwned(ctx, ownerID, *upd.FolderID)
				if err != nil {
					return err
				}
				if !owned {
					return apperr.NotFound("folder not found")
				}
			}
			dest = upd.FolderID
		}
		if upd.Name != nil {
			finalName = name
		}
		if finalName != current.Name || nullUUID(dest) != nullUUID(current.FolderID) {
			taken, err := repo.FileNameTaken(ctx, ownerID, dest, finalName, id)
			if err != nil {
				return err
			}
			if taken {
				return fileNameConflict()
			}
		}
		updated = current
		if upd.MoveFolder {
			updated, err = repo.MoveFile(ctx, ownerID, id, dest)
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
	return s.deleteFile(ctx, ownerID, id, nullableUUID{})
}

func (s *Service) deleteFile(ctx context.Context, ownerID, id uuid.UUID, expected nullableUUID) error {
	return s.withOwnerTx(ctx, ownerID, func(ctx context.Context, repo Repository) error {
		if expected.Set {
			current, err := repo.FileByID(ctx, ownerID, id)
			if err != nil {
				return err
			}
			if err := expected.checkParent(current.FolderID); err != nil {
				return err
			}
		}
		_, err := repo.SoftDeleteFile(ctx, ownerID, id, s.now())
		return err
	})
}

func DetectMIME(head []byte, name string) string {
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

// Mutations serialize on the same row as upload accounting and the janitor.
// Read committed gives subsequent statements a fresh snapshot after locking.
func (s *Service) withOwnerTx(ctx context.Context, owner uuid.UUID, work func(context.Context, Repository) error) error {
	ctx, cancel := context.WithTimeout(ctx, txTimeout)
	defer cancel()
	return s.tx.WithTx(ctx, func(ctx context.Context, q database.Querier) error {
		if q != nil {
			if _, err := q.ExecContext(ctx, `SET TRANSACTION ISOLATION LEVEL READ COMMITTED`); err != nil {
				return err
			}
		}
		repo := s.repo.WithTx(q)
		if err := repo.LockOwner(ctx, owner); err != nil {
			return err
		}
		if err := apikey.Check(ctx, q, owner, apikey.ID(ctx)); err != nil {
			return err
		}
		return work(ctx, repo)
	})
}
