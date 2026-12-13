package upload

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/files"
	"github.com/yaretsuo/gocloudengine/internal/httpx"
	"github.com/yaretsuo/gocloudengine/internal/resource"
	"github.com/yaretsuo/gocloudengine/internal/storage"
)

type PipelineStorage interface {
	storage.UploadStorage
	BlobReader
}

type Metrics struct {
	Active                                                                   int64
	Started, PendingConfirmed, Committed, Aborted, Unknown, Rejected, Errors uint64
	DBLatency, FSLatency, FinalizeLatency                                    time.Duration
}
type uploadCounters struct {
	active                                                                            atomic.Int64
	started, pending, committed, aborted, unknown, rejected, errors, db, fs, finalize atomic.Uint64
}
type Pipeline struct {
	receiver  *Receiver
	finalizer *Finalizer
	policy    Policy
	stopped   atomic.Bool
	metrics   *uploadCounters
	resources *resource.UploadBudget
}

func (p *Pipeline) WithResources(b *resource.UploadBudget) *Pipeline {
	receiver := *p.receiver
	receiver.blobs = guardedStorage{UploadStorage: receiver.blobs, budget: b}
	clone := &Pipeline{receiver: &receiver, finalizer: p.finalizer, policy: p.policy, metrics: p.metrics, resources: b}
	clone.stopped.Store(p.stopped.Load())
	return clone
}

type guardedStorage struct {
	storage.UploadStorage
	budget *resource.UploadBudget
}

func (s guardedStorage) PutUpload(ctx context.Context, id storage.UploadIdentity, r io.Reader) (int64, error) {
	if err := s.budget.CheckWrite(); err != nil {
		return 0, err
	}
	return s.UploadStorage.PutUpload(ctx, id, &guardedReader{Reader: r, budget: s.budget})
}

type guardedReader struct {
	io.Reader
	budget *resource.UploadBudget
}

func (r *guardedReader) Read(p []byte) (int, error) {
	if err := r.budget.CheckWrite(); err != nil {
		return 0, err
	}
	return r.Reader.Read(p)
}

func NewPipeline(journal Journal, executor UploadExecutor, blobs PipelineStorage, policy Policy) (*Pipeline, error) {
	if journal == nil || executor == nil || blobs == nil {
		return nil, fmt.Errorf("upload pipeline dependencies are required")
	}
	m := &uploadCounters{}
	observed := observedUploadStorage{PipelineStorage: blobs, m: m}
	receiver, err := NewReceiver(observedJournal{Journal: journal, m: m}, observed, policy)
	if err != nil {
		return nil, err
	}
	finalizer, err := NewFinalizer(observedExecutor{UploadExecutor: executor, m: m}, observed, CompletionPolicy{MaxUploadBytes: policy.MaxUploadBytes, FinalizeTimeout: policy.FinalizeMargin, ResolutionTimeout: policy.ResolutionTimeout})
	if err != nil {
		return nil, err
	}
	return &Pipeline{receiver: receiver, finalizer: finalizer, policy: policy, metrics: m}, nil
}

func (p *Pipeline) StopAdmission()        { p.stopped.Store(true) }
func (p *Pipeline) MaxUploadBytes() int64 { return p.policy.MaxUploadBytes }
func (p *Pipeline) Metrics() Metrics {
	m := p.metrics
	return Metrics{Active: m.active.Load(), Started: m.started.Load(), PendingConfirmed: m.pending.Load(), Committed: m.committed.Load(), Aborted: m.aborted.Load(), Unknown: m.unknown.Load(), Rejected: m.rejected.Load(), Errors: m.errors.Load(), DBLatency: time.Duration(m.db.Load()), FSLatency: time.Duration(m.fs.Load()), FinalizeLatency: time.Duration(m.finalize.Load())}
}
func (p *Pipeline) begin() error {
	if p.stopped.Load() {
		return files.UploadUnavailable()
	}
	p.metrics.started.Add(1)
	p.metrics.active.Add(1)
	return nil
}

func (p *Pipeline) finish(ctx context.Context, op files.UploadOperation, out Completion, err error, notAdmitted bool) {
	p.metrics.active.Add(-1)
	if err != nil {
		p.metrics.errors.Add(1)
	}
	state := string(out.State)
	switch out.State {
	case files.UploadCommitted:
		p.metrics.committed.Add(1)
	case files.UploadAborted:
		p.metrics.aborted.Add(1)
	default:
		if op.ID != uuid.Nil && !notAdmitted {
			p.metrics.unknown.Add(1)
			state = "unknown"
		} else {
			p.metrics.rejected.Add(1)
			state = "not_admitted"
		}
	}
	// Operation correlation is server-generated; never log body/key/name/URL.
	httpx.LoggerFrom(ctx).Log(ctx, slog.LevelInfo, "upload outcome", "operation_id", op.ID, "file_id", op.FileID, "outcome", state, "request_id", httpx.RequestIDFrom(ctx))
}

func (p *Pipeline) UploadHTTP(w http.ResponseWriter, r *http.Request, owner uuid.UUID, folder *uuid.UUID) (file files.File, err error) {
	if err = r.Context().Err(); err != nil {
		return file, err
	}
	if p.resources != nil {
		release, e := p.resources.Acquire(r.Context(), owner.String())
		if e != nil {
			// Rejection precedes receiver/body deadlines. net/http must not
			// drain an unbounded slow HTTP/1 body after the error handler.
			if r.ProtoMajor == 1 {
				r.Close = true
				w.Header().Set("Connection", "close")
				_ = http.NewResponseController(w).SetReadDeadline(time.Now())
			}
			return file, e
		}
		defer release()
	}
	if err = p.begin(); err != nil {
		return file, err
	}
	var staged StagedUpload
	var out Completion
	attempted := false
	notAdmitted := false
	defer func() { p.finish(r.Context(), staged.Operation, out, err, notAdmitted) }()
	staged, err = p.receiver.receiveHTTP(w, r, owner, folder, func(ctx context.Context, in StagedUpload) error {
		attempted = true
		started := time.Now()
		var e error
		out, e = p.finalizer.Finalize(ctx, owner, in.Operation.ID, in.Content)
		p.metrics.finalize.Add(uint64(time.Since(started)))
		return e
	})
	if err != nil && !attempted && staged.Operation.ID != uuid.Nil {
		var cancelErr error
		out, cancelErr = p.finalizer.Cancel(r.Context(), owner, staged.Operation.ID)
		notAdmitted = apperr.IsNotFound(cancelErr) && staged.Operation.State == ""
		// No direct Delete here, even after confirmed aborted. The reconciler
		// independently confirms no references before its eventual I/O.
		if cancelErr != nil && !apperr.IsNotFound(cancelErr) {
			err = errors.Join(err, cancelErr)
		}
	}
	if err != nil {
		return file, uploadError(err)
	}
	if out.State != files.UploadCommitted || out.File == nil {
		return file, apperr.Internal(errors.New("upload result was not confirmed"))
	}
	if err = r.Context().Err(); err != nil {
		return file, err
	}
	return *out.File, nil
}

func uploadError(err error) error {
	var max *http.MaxBytesError
	if errors.As(err, &max) {
		return apperr.PayloadTooLarge("request body is too large")
	}
	var app *apperr.Error
	if errors.As(err, &app) && app.Code == "payload_too_large" {
		return apperr.PayloadTooLarge("file exceeds the maximum upload size")
	}
	if errors.Is(err, ErrIdleTimeout) || errors.Is(err, context.DeadlineExceeded) {
		return apperr.New(http.StatusRequestTimeout, "request_timeout", "upload deadline exceeded")
	}
	return err
}

// Upload supports trusted in-process readers, using the same immutable journal
// and finalizer. HTTP must use UploadHTTP so blocked network Read is interruptible.
func (p *Pipeline) Upload(parent context.Context, in files.UploadInput) (file files.File, err error) {
	start := time.Now()
	if in.OpenCopySource != nil && p.resources == nil {
		return file, files.UploadUnavailable()
	}
	if err = parent.Err(); err != nil {
		return file, err
	}
	if p.resources != nil {
		release, e := p.resources.Acquire(parent, in.OwnerID.String())
		if e != nil {
			return file, e
		}
		defer release()
	}
	if err = p.begin(); err != nil {
		return file, err
	}
	var op files.UploadOperation
	var out Completion
	attempted := false
	notAdmitted := false
	defer func() { p.finish(parent, op, out, err, notAdmitted) }()
	operation := p.receiver.budgets.Operation
	var expected *files.UploadedContent
	if in.OpenCopySource != nil {
		// Acquisition and COMMIT are bounded even before we know the size.
		// Charge their elapsed time against the same absolute copy deadline.
		acquire, stop := context.WithDeadline(parent, start.Add(operation))
		source, reader, openErr := in.OpenCopySource(acquire)
		stop()
		if reader != nil {
			// Close synchronously after resolution and before releasing the slot.
			defer func() { _ = reader.Close() }()
		}
		if openErr != nil {
			return file, openErr
		}
		if source.OwnerID != in.OwnerID || source.Size < 0 || source.Size > p.policy.MaxUploadBytes || len(source.SHA256) != sha256.Size {
			return file, apperr.Validation("invalid copy metadata")
		}
		in.Name, in.Reader = source.Name, reader
		expected = &files.UploadedContent{Size: source.Size, SHA256: source.SHA256}
		operation = p.copyBudget(source.Size)
	}
	name, e := files.SanitizeName(in.Name)
	if e != nil {
		return file, e
	}
	if in.Reader == nil {
		return file, apperr.Validation("file part is required")
	}
	reserve := p.policy.MaxUploadBytes
	deadline := time.Now().Add(operation)
	if expected != nil {
		reserve = expected.Size
		deadline = start.Add(operation)
	}
	ctx, cancel := context.WithDeadline(parent, deadline)
	defer cancel()
	// A slow snapshot can outlive the request. No T1 was attempted yet,
	// so there is no journal outcome to resolve in this case.
	if err = ctx.Err(); err != nil {
		return file, err
	}
	op = files.UploadOperation{ID: uuid.New(), OwnerID: in.OwnerID, FileID: uuid.New(), StorageKey: storage.NewKey(), Name: name, FolderID: in.FolderID}
	defer func() {
		if err != nil && !attempted {
			var e error
			out, e = p.finalizer.Cancel(parent, in.OwnerID, op.ID)
			notAdmitted = apperr.IsNotFound(e) && op.State == ""
			if e != nil && !apperr.IsNotFound(e) {
				err = errors.Join(err, e)
			}
		}
		// A confirmed abort is a definite failure, even for an I/O error.
		// Preserve specific validation, quota and admission errors.
		var app *apperr.Error
		if expected != nil && err != nil && out.State == files.UploadAborted && !errors.As(err, &app) {
			err = apperr.New(http.StatusInternalServerError, "copy_failed", "copy failed before metadata publication")
		}
	}()
	admission, stop := context.WithTimeout(ctx, p.policy.AdmissionTimeout)
	e = p.receiver.journal.CreatePendingUpload(admission, in.OwnerID, op.ID, files.UploadIntent{
		FileID: op.FileID, StorageKey: op.StorageKey, Name: name, FolderID: in.FolderID,
		TTL: operation, ReserveBytes: reserve, ExactReservation: expected != nil,
	})
	if e != nil {
		stop()
		admission, stop = context.WithTimeout(context.WithoutCancel(ctx), p.policy.ResolutionTimeout)
	}
	started := time.Now()
	confirmed, confirmErr := p.receiver.journal.ConfirmPendingUpload(admission, in.OwnerID, op.ID)
	stop()
	if confirmErr != nil {
		return file, errors.Join(e, confirmErr)
	}
	if confirmed.Operation.ID != op.ID || confirmed.Operation.OwnerID != op.OwnerID || confirmed.Operation.FileID != op.FileID || confirmed.Operation.StorageKey != op.StorageKey || confirmed.Operation.Name != op.Name || !sameFolder(confirmed.Operation.FolderID, op.FolderID) || confirmed.Operation.State != files.UploadPending || confirmed.Operation.Expired {
		return file, files.ErrUploadTerminal
	}
	op = confirmed.Operation
	remaining := confirmed.Remaining - time.Since(started)
	if expected != nil {
		remaining = min(remaining, time.Until(deadline))
	}
	left := remaining - p.policy.FinalizeMargin - p.policy.SafetyMargin
	if left <= 0 {
		return file, files.ErrUploadExpired
	}
	putCtx, stopPut := context.WithTimeout(ctx, left)
	defer stopPut()
	limit := min(p.policy.MaxUploadBytes, confirmed.AvailableBytes)
	if expected != nil && (limit != reserve || op.ReservedBytes == nil || *op.ReservedBytes != reserve) {
		return file, apperr.QuotaExceeded("copy reservation unavailable")
	}
	if limit < 0 {
		return file, files.ErrUploadTerminal
	}
	sniff := &sniffReader{r: &boundedReader{ctx: putCtx, r: in.Reader, left: limit}}
	hash := sha256.New()
	body := io.TeeReader(sniff, hash)
	identity := storage.UploadIdentity{OperationID: op.ID, Key: op.StorageKey}
	var size int64
	if expected != nil {
		size, e = p.putCopy(putCtx, identity, body)
	} else {
		size, e = p.receiver.blobs.PutUpload(putCtx, identity, body)
	}
	if e != nil {
		var app *apperr.Error
		if expected == nil && limit < p.policy.MaxUploadBytes && errors.As(e, &app) && app.Code == "payload_too_large" {
			e = apperr.QuotaExceeded("storage quota exceeded")
		}
		return file, e
	}
	if e = putCtx.Err(); e != nil {
		return file, e
	}
	if expected != nil && (size != reserve || !bytes.Equal(expected.SHA256, hash.Sum(nil))) {
		return file, apperr.Conflict("source content failed integrity verification")
	}
	attempted = true
	started = time.Now()
	out, err = p.finalizer.Finalize(ctx, in.OwnerID, op.ID, files.UploadedContent{Size: size, MIME: files.DetectMIME(sniff.head, name), SHA256: hash.Sum(nil)})
	p.metrics.finalize.Add(uint64(time.Since(started)))
	if expected != nil && err != nil && out.State == "" {
		return file, apperr.New(http.StatusServiceUnavailable, "copy_outcome_unknown", "copy outcome unknown; check destination before copying again")
	}
	if err != nil {
		return file, err
	}
	if out.File == nil {
		return file, apperr.NotFound("upload file removed")
	}
	if err = parent.Err(); err != nil {
		return file, err
	}
	return *out.File, nil
}

type observedJournal struct {
	Journal
	m *uploadCounters
}

func (j observedJournal) CreatePendingUpload(ctx context.Context, o, id uuid.UUID, in files.UploadIntent) error {
	start := time.Now()
	defer func() { j.m.db.Add(uint64(time.Since(start))) }()
	return j.Journal.CreatePendingUpload(ctx, o, id, in)
}
func (j observedJournal) ConfirmPendingUpload(ctx context.Context, o, id uuid.UUID) (files.PendingConfirmation, error) {
	start := time.Now()
	defer func() { j.m.db.Add(uint64(time.Since(start))) }()
	c, e := j.Journal.ConfirmPendingUpload(ctx, o, id)
	if e == nil {
		j.m.pending.Add(1)
	}
	return c, e
}

type observedExecutor struct {
	UploadExecutor
	m *uploadCounters
}

func (e observedExecutor) WithTx(ctx context.Context, o, id uuid.UUID, fn func(*files.UploadOperationTx) error) error {
	start := time.Now()
	defer func() { e.m.db.Add(uint64(time.Since(start))) }()
	return e.UploadExecutor.WithTx(ctx, o, id, fn)
}
func (e observedExecutor) WithResolutionTx(ctx context.Context, o, id uuid.UUID, fn func(*files.UploadOperationTx) error) error {
	start := time.Now()
	defer func() { e.m.db.Add(uint64(time.Since(start))) }()
	return e.UploadExecutor.WithResolutionTx(ctx, o, id, fn)
}

type observedUploadStorage struct {
	PipelineStorage
	m *uploadCounters
}

func (s observedUploadStorage) PutUpload(ctx context.Context, id storage.UploadIdentity, r io.Reader) (int64, error) {
	start := time.Now()
	defer func() { s.m.fs.Add(uint64(time.Since(start))) }()
	if locker, ok := s.PipelineStorage.(interface {
		LockUpload(uuid.UUID, bool) (func(), error)
	}); ok {
		release, err := locker.LockUpload(id.OperationID, false)
		if err != nil {
			return 0, err
		}
		defer release()
	}
	if deadline, ok := ctx.Deadline(); ok && !time.Now().Before(deadline) {
		return 0, context.DeadlineExceeded
	}
	return s.PipelineStorage.PutUpload(ctx, id, r)
}
func (s observedUploadStorage) Open(ctx context.Context, key string) (io.ReadSeekCloser, int64, error) {
	start := time.Now()
	defer func() { s.m.fs.Add(uint64(time.Since(start))) }()
	r, n, e := s.PipelineStorage.Open(ctx, key)
	if e != nil {
		return nil, n, e
	}
	return observedReader{ReadSeekCloser: r, m: s.m}, n, nil
}

type observedReader struct {
	io.ReadSeekCloser
	m *uploadCounters
}

func (r observedReader) Read(p []byte) (int, error) {
	start := time.Now()
	defer func() { r.m.fs.Add(uint64(time.Since(start))) }()
	return r.ReadSeekCloser.Read(p)
}
