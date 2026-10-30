package maintenance

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sort"
	"time"

	"github.com/google/uuid"

	"github.com/yaretsuo/gocloudengine/internal/storage"
)

// FsckStore exposes all file metadata, including soft-deleted rows, so fsck can
// distinguish live data from trash and from objects that have no row at all.
type FsckStore interface {
	AllFiles(ctx context.Context) ([]FileRecord, error)
}

// FsckOptions controls a consistency scan.
type FsckOptions struct {
	// DeleteOrphans removes objects that have no metadata row. Metadata is
	// never deleted by fsck.
	DeleteOrphans bool
	// Grace protects objects that may still be part of an in-flight upload.
	// An object without a row is only treated as an orphan once it is older
	// than Grace.
	Grace time.Duration
}

// Orphan is an object that exists on disk but has no files row.
type Orphan struct {
	Key     string
	Size    int64
	ModTime time.Time
}

// MissingFile is a live metadata row whose object is absent from storage.
type MissingFile struct {
	ID         uuid.UUID
	StorageKey string
}

// CorruptFile is a live row whose object does not match its metadata.
type CorruptFile struct {
	ID         uuid.UUID
	StorageKey string
	Reason     string
}

// FsckReport is the result of one scan.
type FsckReport struct {
	Files       int
	Trashed     int
	Objects     int
	Orphans     []Orphan
	Missing     []MissingFile
	Corrupt     []CorruptFile
	WithinGrace int

	DeletedOrphans int64
	DeletedBytes   int64
}

// Problems counts integrity failures that make stored data unreliable.
func (r FsckReport) Problems() int {
	return len(r.Missing) + len(r.Corrupt)
}

// OrphanBytes is the total size of orphan objects that were found (and, when
// DeleteOrphans was set, either deleted or left behind after a failed delete).
func (r FsckReport) OrphanBytes() int64 {
	var total int64
	for _, o := range r.Orphans {
		total += o.Size
	}
	return total
}

// Inspector compares Postgres metadata with the storage backend.
type Inspector struct {
	store   FsckStore
	storage storage.Storage
	now     func() time.Time
	log     *slog.Logger
}

func NewInspector(store FsckStore, blobs storage.Storage, log *slog.Logger) *Inspector {
	if log == nil {
		log = slog.Default()
	}
	return &Inspector{store: store, storage: blobs, now: time.Now, log: log}
}

// Run performs one scan. It never modifies metadata; when DeleteOrphans is set
// it only removes object files that have no metadata row and are older than the
// grace period. Non-fatal read/delete failures are returned in a joined error
// together with the partial report.
func (i *Inspector) Run(ctx context.Context, opts FsckOptions) (FsckReport, error) {
	if opts.Grace < 0 {
		return FsckReport{}, fmt.Errorf("fsck: grace must not be negative")
	}

	records, err := i.store.AllFiles(ctx)
	if err != nil {
		return FsckReport{}, err
	}

	onDisk := make(map[string]int64)
	if err := i.storage.Walk(ctx, func(key string, size int64) error {
		onDisk[key] = size
		return nil
	}); err != nil {
		return FsckReport{}, err
	}

	report := FsckReport{
		Files:   len(records),
		Objects: len(onDisk),
	}
	known := make(map[string]struct{}, len(records))
	var errs []error

	for _, rec := range records {
		known[rec.StorageKey] = struct{}{}
		if rec.DeletedAt != nil {
			// Trashed objects are expected to disappear with the janitor; a
			// missing object is harmless and its row is not an orphan source.
			report.Trashed++
			continue
		}

		size, ok := onDisk[rec.StorageKey]
		if !ok {
			report.Missing = append(report.Missing, MissingFile{
				ID: rec.ID, StorageKey: rec.StorageKey,
			})
			continue
		}
		if size != rec.Size {
			report.Corrupt = append(report.Corrupt, CorruptFile{
				ID:         rec.ID,
				StorageKey: rec.StorageKey,
				Reason:     fmt.Sprintf("size mismatch: metadata=%d object=%d", rec.Size, size),
			})
			continue
		}

		match, err := verifyHash(ctx, i.storage, rec)
		if err != nil {
			if errors.Is(err, storage.ErrNotFound) {
				report.Missing = append(report.Missing, MissingFile{
					ID: rec.ID, StorageKey: rec.StorageKey,
				})
				continue
			}
			errs = append(errs, fmt.Errorf("verify file %s: %w", rec.ID, err))
			continue
		}
		if !match {
			report.Corrupt = append(report.Corrupt, CorruptFile{
				ID:         rec.ID,
				StorageKey: rec.StorageKey,
				Reason:     "sha256 mismatch",
			})
		}
	}

	orphanKeys := make([]string, 0)
	for key := range onDisk {
		if _, ok := known[key]; !ok {
			orphanKeys = append(orphanKeys, key)
		}
	}
	sort.Strings(orphanKeys)

	cutoff := i.now().Add(-opts.Grace)
	for _, key := range orphanKeys {
		if err := ctx.Err(); err != nil {
			errs = append(errs, err)
			break
		}
		info, err := i.storage.Stat(ctx, key)
		if err != nil {
			if errors.Is(err, storage.ErrNotFound) {
				// The object disappeared between Walk and Stat.
				continue
			}
			errs = append(errs, fmt.Errorf("stat orphan %s: %w", key, err))
			continue
		}
		if info.ModTime.After(cutoff) {
			report.WithinGrace++
			continue
		}

		orphan := Orphan{Key: key, Size: info.Size, ModTime: info.ModTime}
		report.Orphans = append(report.Orphans, orphan)
		if !opts.DeleteOrphans {
			continue
		}
		if err := i.storage.Delete(ctx, key); err != nil {
			errs = append(errs, fmt.Errorf("delete orphan %s: %w", key, err))
			continue
		}
		report.DeletedOrphans++
		report.DeletedBytes += info.Size
	}

	return report, errors.Join(errs...)
}

func verifyHash(ctx context.Context, blobs storage.Storage, rec FileRecord) (bool, error) {
	rc, size, err := blobs.Open(ctx, rec.StorageKey)
	if err != nil {
		return false, err
	}
	defer rc.Close()

	if size != rec.Size {
		return false, nil
	}
	h := sha256.New()
	if _, err := io.Copy(h, &contextReader{ctx: ctx, r: rc}); err != nil {
		return false, err
	}
	return bytes.Equal(h.Sum(nil), rec.SHA256), nil
}

type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (r *contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}
