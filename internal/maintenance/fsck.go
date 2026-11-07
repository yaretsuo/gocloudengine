package maintenance

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"github.com/google/uuid"
	"github.com/yaretsuo/gocloudengine/internal/storage"
	"io"
	"log/slog"
	"math"
	"time"
)

// FsckStore only exposes bounded scans/fresh lookups. No metadata snapshot can
// authorize deletion; journal identities are references even without files rows.
type FsckStore interface {
	FileScanEnd(context.Context) (*uuid.UUID, error)
	FilesPage(context.Context, *uuid.UUID, uuid.UUID, int) ([]FileRecord, error)
	CurrentFile(context.Context, uuid.UUID) (FileRecord, bool, error)
	Referenced(context.Context, []string) (map[string]bool, error)
}

var ErrDestructiveFsckDisabled = errors.New("online destructive fsck is disabled; run read-only fsck and confirmed-aborted operation cleanup")

const (
	DefaultFsckBatch   = 256
	DefaultFsckSamples = 100
	MaxFsckBatch       = 1000
	MaxFsckSamples     = 1000
)

type FsckOptions struct {
	DeleteOrphans          bool
	Grace                  time.Duration
	BatchSize, SampleLimit int
	// MetadataOnly checks existence and size, explicitly skipping SHA-256.
	MetadataOnly bool
	Progress     func(FsckProgress)
}
type FsckProgress struct {
	Phase                    string
	Files, Objects, Problems int
}
type Orphan struct {
	Key     string
	Size    int64
	ModTime time.Time
}
type MissingFile struct {
	ID         uuid.UUID
	StorageKey string
}
type CorruptFile struct {
	ID                 uuid.UUID
	StorageKey, Reason string
}

// Samples are capped independently; aggregate counters describe the FULL scan.
// Orphans are untracked candidates at fresh observation, never GC authority.
type FsckReport struct {
	Files, Trashed, Objects                             int
	Orphans                                             []Orphan
	Missing                                             []MissingFile
	Corrupt                                             []CorruptFile
	WithinGrace, ManagedObjects, Changed                int
	MissingCount, CorruptCount, OrphanCount, ReadErrors int
	HashedFiles                                         int
	UntrackedBytes                                      int64
	ByteCountOverflow                                   bool
	DeletedOrphans, DeletedBytes                        int64 // compatibility: destructive mode is disabled
}

func (r FsckReport) Problems() int      { return r.MissingCount + r.CorruptCount }
func (r FsckReport) OrphanBytes() int64 { return r.UntrackedBytes }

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
	return &Inspector{store, blobs, time.Now, log}
}

// Run is a cancellable live audit, not a cross-system snapshot. Errors accompany
// a partial bounded report. Confirmation of any issue needs a quiescent rescan.
func (i *Inspector) Run(ctx context.Context, opts FsckOptions) (report FsckReport, result error) {
	if opts.DeleteOrphans {
		return report, ErrDestructiveFsckDisabled
	}
	if opts.Grace < 0 {
		return report, fmt.Errorf("fsck: grace must not be negative")
	}
	batch, samples := opts.BatchSize, opts.SampleLimit
	if batch == 0 {
		batch = DefaultFsckBatch
	}
	if samples == 0 {
		samples = DefaultFsckSamples
	}
	if batch < 1 || batch > MaxFsckBatch || samples < 1 || samples > MaxFsckSamples {
		return report, fmt.Errorf("fsck: batch/samples must be 1..1000")
	}
	if err := ctx.Err(); err != nil {
		return report, err
	}
	cutoff := i.now().Add(-opts.Grace)
	var errorsSample []error
	fail := func(err error) {
		report.ReadErrors++
		if len(errorsSample) < samples {
			errorsSample = append(errorsSample, err)
		}
	}
	finish := func(err error) (FsckReport, error) {
		if err != nil {
			errorsSample = append(errorsSample, err)
		}
		return report, errors.Join(errorsSample...)
	}
	progress := func(phase string) {
		if opts.Progress != nil {
			opts.Progress(FsckProgress{phase, report.Files, report.Objects, report.Problems()})
		}
	}
	// Fixed high watermark bounds the metadata keyspace even under inserts.
	end, err := i.store.FileScanEnd(ctx)
	if err != nil {
		return finish(err)
	}
	var after *uuid.UUID
	buffer := make([]byte, 32<<10)
	for end != nil {
		if err := ctx.Err(); err != nil {
			return finish(err)
		}
		rows, err := i.store.FilesPage(ctx, after, *end, batch)
		if err != nil {
			return finish(err)
		}
		if len(rows) == 0 {
			break
		}
		for _, rec := range rows {
			if err := ctx.Err(); err != nil {
				return finish(err)
			}
			report.Files++
			if rec.DeletedAt != nil {
				report.Trashed++
				continue
			}
			info, readErr := i.storage.Stat(ctx, rec.StorageKey)
			reason := ""
			missing := errors.Is(readErr, storage.ErrNotFound)
			if readErr != nil && !missing {
				fail(fmt.Errorf("stat file %s: %w", rec.ID, readErr))
				continue
			}
			if readErr == nil {
				if info.Size != rec.Size {
					reason = "size mismatch"
				} else if !opts.MetadataOnly {
					match, e := verifyHash(ctx, i.storage, rec, buffer)
					missing = errors.Is(e, storage.ErrNotFound)
					if e != nil && !missing {
						fail(fmt.Errorf("verify file %s: %w", rec.ID, e))
						continue
					}
					if e == nil {
						report.HashedFiles++
						if !match {
							reason = "sha256 mismatch"
						}
					}
				}
			}
			if !missing && reason == "" {
				continue
			}
			// Avoid reporting a row purged/trashed/changed after its page was read.
			fresh, exists, e := i.store.CurrentFile(ctx, rec.ID)
			if e != nil {
				fail(e)
				continue
			}
			if !exists || fresh.DeletedAt != nil || fresh.StorageKey != rec.StorageKey || fresh.Size != rec.Size || !bytes.Equal(fresh.SHA256, rec.SHA256) {
				report.Changed++
				continue
			}
			if missing {
				report.MissingCount++
				if len(report.Missing) < samples {
					report.Missing = append(report.Missing, MissingFile{rec.ID, rec.StorageKey})
				}
			} else {
				report.CorruptCount++
				if len(report.Corrupt) < samples {
					report.Corrupt = append(report.Corrupt, CorruptFile{rec.ID, rec.StorageKey, reason})
				}
			}
		}
		last := rows[len(rows)-1].ID
		if after != nil && bytes.Compare(last[:], after[:]) <= 0 {
			return finish(fmt.Errorf("fsck metadata cursor did not advance"))
		}
		after = &last
		progress("metadata")
		if len(rows) < batch {
			break
		}
	}
	// Batch fresh membership probes instead of retaining a map of the whole DB.
	pending := make([]storage.ObjectInfo, 0, batch)
	flush := func() error {
		if len(pending) == 0 {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		keys := make([]string, len(pending))
		for n, o := range pending {
			keys[n] = o.Key
		}
		refs, e := i.store.Referenced(ctx, keys)
		if e != nil {
			return e
		}
		candidates := make([]storage.ObjectInfo, 0, len(pending))
		keys = keys[:0]
		for _, o := range pending {
			if err := ctx.Err(); err != nil {
				return err
			}
			if refs[o.Key] {
				report.ManagedObjects++
				continue
			}
			info, e := i.storage.Stat(ctx, o.Key)
			if errors.Is(e, storage.ErrNotFound) {
				report.Changed++
				continue
			}
			if e != nil {
				fail(e)
				continue
			}
			if info.ModTime.After(cutoff) {
				report.WithinGrace++
				continue
			}
			candidates = append(candidates, info)
			keys = append(keys, info.Key)
		}
		// A second, fresh primary lookup follows FS observations. An upload T1 is
		// already durable before publication, including unknown T2 COMMIT outcomes.
		if len(keys) > 0 {
			refs, e = i.store.Referenced(ctx, keys)
			if e != nil {
				return e
			}
		}
		for _, o := range candidates {
			if refs[o.Key] {
				report.ManagedObjects++
				continue
			}
			report.OrphanCount++
			if o.Size > 0 && report.UntrackedBytes > math.MaxInt64-o.Size {
				report.UntrackedBytes = math.MaxInt64
				report.ByteCountOverflow = true
			} else {
				report.UntrackedBytes += o.Size
			}
			if len(report.Orphans) < samples {
				report.Orphans = append(report.Orphans, Orphan{o.Key, o.Size, o.ModTime})
			}
		}
		pending = pending[:0]
		progress("objects")
		return nil
	}
	err = i.storage.Walk(ctx, func(key string, size int64) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		report.Objects++
		pending = append(pending, storage.ObjectInfo{Key: key, Size: size})
		if len(pending) == batch {
			return flush()
		}
		return nil
	})
	if err != nil {
		return finish(err)
	}
	if err := flush(); err != nil {
		return finish(err)
	}
	progress("complete")
	return finish(ctx.Err())
}
func verifyHash(ctx context.Context, blobs storage.Storage, rec FileRecord, buffer []byte) (bool, error) {
	rc, size, err := blobs.Open(ctx, rec.StorageKey)
	if err != nil {
		return false, err
	}
	defer rc.Close()
	if size != rec.Size {
		return false, nil
	}
	h := sha256.New()
	if _, err := io.CopyBuffer(h, &contextReader{ctx, rc}, buffer); err != nil {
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
