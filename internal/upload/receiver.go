package upload

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/files"
	"github.com/yaretsuo/gocloudengine/internal/storage"
)

type Journal interface {
	CreatePendingUpload(context.Context, uuid.UUID, uuid.UUID, files.UploadIntent) error
	ConfirmPendingUpload(context.Context, uuid.UUID, uuid.UUID) (files.PendingConfirmation, error)
}

// LockedUploadStorage requires an operation lock from every upload backend.
// Wrappers must forward it to the same storage namespace as PutUpload.
type LockedUploadStorage interface {
	storage.UploadStorage
	LockUpload(uuid.UUID, bool) (func(), error)
}

type Receiver struct {
	journal Journal
	blobs   LockedUploadStorage
	policy  Policy
	budgets Budgets
}

// NewReceiver validates upload budgets and binds the receiver to its journal and locked storage.
func NewReceiver(journal Journal, blobs LockedUploadStorage, policy Policy) (*Receiver, error) {
	b, err := policy.Budgets()
	if err != nil {
		return nil, err
	}
	if journal == nil || blobs == nil {
		return nil, fmt.Errorf("upload journal and storage are required")
	}
	return &Receiver{journal: journal, blobs: blobs, policy: policy, budgets: b}, nil
}

// StagedUpload is NOT a completed file: no files row or committed state exists.
// Errors may leave pending intent or a published object. There is no T2/T3 or
// destructive compensation here; keep stage-1 maintenance guards enabled.
type StagedUpload struct {
	Operation files.UploadOperation
	Content   files.UploadedContent
}

// StageHTTP is an isolated building block, not a registered endpoint. Every call
// owns fresh, private IDs: no resume-by-ID, takeover or second writer API exists.
// Admission and the locked recheck finish before PutUpload. The HTTP/1 connection is
// deliberately closed so unfinished multipart input cannot outlive its budget.
func (r *Receiver) StageHTTP(w http.ResponseWriter, request *http.Request, owner uuid.UUID, folder *uuid.UUID) (result StagedUpload, err error) {
	return r.receiveHTTP(w, request, owner, folder, nil)
}

// receiveHTTP keeps body deadlines/lifetime alive through finalization. The
// callback runs only after successful Put and bounded consumption of raw EOF.
func (r *Receiver) receiveHTTP(w http.ResponseWriter, request *http.Request, owner uuid.UUID, folder *uuid.UUID, complete func(context.Context, StagedUpload) error) (result StagedUpload, err error) {
	started := time.Now()
	hard := started.Add(r.budgets.Request)
	ctx, stopDeadline := context.WithDeadline(request.Context(), hard)
	defer stopDeadline()
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	if request.ProtoMajor == 1 {
		request.Close = true
		w.Header().Set("Connection", "close")
	}
	body, err := newDeadlineBody(ctx, cancel, w, request, hard, r.policy.IdleTimeout)
	if err != nil {
		return result, fmt.Errorf("upload requires HTTP read deadline support: %w", err)
	}
	defer body.Close()
	defer func() {
		if err != nil {
			if cause := body.cause(); cause != nil {
				err = cause
			}
		}
	}()
	parsingEnd := started.Add(r.budgets.Parsing)
	if err := body.phaseDeadline(parsingEnd); err != nil {
		return result, err
	}
	request.Body = http.MaxBytesReader(w, body, r.policy.MaxUploadBytes+multipartSlack)
	multipart, err := request.MultipartReader()
	if err != nil {
		return result, apperr.Validation("multipart/form-data body is required")
	}
	var input io.Reader
	var name string
	for {
		part, e := multipart.NextPart()
		if e != nil {
			if errors.Is(e, io.EOF) {
				return result, apperr.Validation(`multipart part "file" is required`)
			}
			var maxErr *http.MaxBytesError
			if errors.As(e, &maxErr) || body.cause() != nil {
				return result, e
			}
			return result, apperr.Validation("invalid multipart body")
		}
		if part.FormName() == "file" {
			if part.FileName() == "" {
				return result, apperr.Validation(`multipart part "file" must have a filename`)
			}
			name, err = files.SanitizeName(part.FileName())
			if err != nil {
				return result, err
			}
			input = part
			break
		}
		if err := part.Close(); err != nil {
			return result, classifyMultipartRead(err)
		}
	}
	if ctx.Err() != nil {
		return result, context.Cause(ctx)
	}
	if !time.Now().Before(parsingEnd) {
		return result, context.DeadlineExceeded
	}
	if err := body.admissionDeadline(); err != nil {
		return result, err
	}
	// Never accept operation identity from a client or regenerate it on retry.
	id, fileID, key := uuid.New(), uuid.New(), storage.NewKey()
	result.Operation = files.UploadOperation{ID: id, OwnerID: owner, FileID: fileID, StorageKey: key, Name: name, FolderID: folder}
	intent := files.UploadIntent{FileID: fileID, StorageKey: key, Name: name, FolderID: folder, TTL: r.budgets.Operation, ReserveBytes: r.policy.MaxUploadBytes}
	admissionCtx, stopAdmission := context.WithTimeout(ctx, r.policy.AdmissionTimeout)
	defer stopAdmission()
	createErr := r.journal.CreatePendingUpload(admissionCtx, owner, id, intent)
	confirmationCtx := admissionCtx
	if createErr != nil {
		// One bounded fresh read, same ID, no repeat INSERT. A timeout waiting
		// on the old transaction is still unknown and must not permit writes.
		resolutionEnd := minTime(hard, time.Now().Add(r.policy.ResolutionTimeout))
		var stopResolution context.CancelFunc
		confirmationCtx, stopResolution = context.WithDeadline(context.WithoutCancel(ctx), resolutionEnd)
		defer stopResolution()
	}
	confirmStarted := time.Now()
	confirmed, confirmErr := r.journal.ConfirmPendingUpload(confirmationCtx, owner, id)
	if confirmErr != nil {
		return result, fmt.Errorf("confirm pending upload %s: %w", id, errors.Join(createErr, confirmErr))
	}
	if ctx.Err() != nil {
		return result, context.Cause(ctx)
	}
	op := confirmed.Operation
	if op.ID != id || op.OwnerID != owner || op.FileID != fileID || op.StorageKey != key || op.Name != name || !sameFolder(op.FolderID, folder) || op.State != files.UploadPending || op.Expired || confirmed.AvailableBytes < 0 {
		return result, fmt.Errorf("invalid pending confirmation for upload %s", id)
	}
	result.Operation = op
	if confirmed.Remaining <= 0 {
		return result, files.ErrUploadExpired
	}
	// Subtract the entire confirmation round trip, conservatively accounting
	// for DB sampling/COMMIT/network latency without comparing Go and DB clocks.
	remaining := confirmed.Remaining - time.Since(confirmStarted)
	reserve := r.policy.PublishMargin + r.policy.FinalizeMargin + r.policy.SafetyMargin
	if remaining <= reserve {
		return result, files.ErrUploadExpired
	}
	now := time.Now()
	dataEnd := minTime(hard, now.Add(remaining-reserve))
	publishEnd := minTime(hard, now.Add(remaining-r.policy.FinalizeMargin-r.policy.SafetyMargin))
	if err := body.phaseDeadline(dataEnd); err != nil {
		return result, err
	}
	readCtx, stopRead := context.WithDeadline(ctx, dataEnd)
	defer stopRead()
	putCtx, stopPut := context.WithDeadline(ctx, publishEnd)
	defer stopPut()
	limit := min(r.policy.MaxUploadBytes, confirmed.AvailableBytes)
	// Reach raw HTTP EOF while still in the data/read phase, BEFORE storage
	// spends its separate fsync/publish margin. Multipart Part EOF can leave
	// trailing fields buffered/unread. Draining after a slow successful publish
	// would incorrectly use an already-expired data deadline.
	input = &bodyEOFReader{reader: input, finish: func() error { _, e := io.Copy(io.Discard, request.Body); return e }}
	bounded := &boundedReader{ctx: readCtx, r: input, left: limit}
	// Sniff during storage streaming, not by blocking on Peek before PutUpload.
	// No extra body read/long pause intervenes after pending confirmation.
	sniffed := &sniffReader{r: bounded}
	if readCtx.Err() != nil {
		return result, readCtx.Err()
	}
	hash := sha256.New()
	written, err := r.putUpload(putCtx, owner, storage.UploadIdentity{OperationID: id, Key: key}, io.TeeReader(sniffed, hash))
	if err != nil {
		var app *apperr.Error
		if limit < r.policy.MaxUploadBytes && errors.As(err, &app) && app.Code == "payload_too_large" {
			return result, apperr.QuotaExceeded("storage quota exceeded")
		}
		return result, err
	}
	if putCtx.Err() != nil {
		return result, putCtx.Err()
	}
	contentType := files.DetectMIME(sniffed.head, name)
	result.Content = files.UploadedContent{Size: written, MIME: contentType, SHA256: hash.Sum(nil)}
	// A conforming Put has consumed bodyEOFReader through EOF. Keep the outer
	// bound checked even for a backend returning early; no metadata before EOF.
	if _, err = io.Copy(io.Discard, request.Body); err != nil {
		return result, classifyMultipartRead(err)
	}
	if err = body.admissionDeadline(); err != nil {
		return result, err
	}
	if complete != nil {
		return result, complete(ctx, result)
	}
	return result, nil
}

// Acquire the filesystem lock before checking pending state under the database
// owner lock. Cleanup uses the same filesystem lock after its SQL transaction
// commits, so a delayed writer cannot publish after confirmed cleanup.
func (r *Receiver) putUpload(ctx context.Context, owner uuid.UUID, id storage.UploadIdentity, body io.Reader) (int64, error) {
	unlock, err := r.blobs.LockUpload(id.OperationID, false)
	if err != nil {
		return 0, err
	}
	if unlock == nil {
		return 0, fmt.Errorf("upload storage did not provide an operation lock")
	}
	defer unlock()
	check, cancel := context.WithTimeout(ctx, r.policy.AdmissionTimeout)
	confirmed, err := r.journal.ConfirmPendingUpload(check, owner, id.OperationID)
	cancel()
	if err != nil {
		return 0, err
	}
	if confirmed.Operation.OwnerID != owner || confirmed.Operation.ID != id.OperationID || confirmed.Operation.StorageKey != id.Key || confirmed.Operation.State != files.UploadPending {
		return 0, files.ErrUploadTerminal
	}
	return r.blobs.PutUpload(ctx, id, body)
}

type bodyEOFReader struct {
	reader io.Reader
	finish func() error
	done   bool
}

func (r *bodyEOFReader) Read(p []byte) (int, error) {
	n, err := r.reader.Read(p)
	if errors.Is(err, io.EOF) && !r.done {
		r.done = true
		if e := r.finish(); e != nil {
			return n, classifyMultipartRead(e)
		}
	}
	return n, classifyMultipartRead(err)
}

// Only errors observed while reading the HTTP multipart input are client
// errors. Journal, storage and finalize errors may have the same cause.
func classifyMultipartRead(err error) error {
	if errors.Is(err, io.ErrUnexpectedEOF) {
		return apperr.Validation("invalid multipart body")
	}
	return err
}

type sniffReader struct {
	r    io.Reader
	head []byte
}

func (r *sniffReader) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	r.head = append(r.head, p[:min(n, 512-len(r.head))]...)
	return n, err
}

func sameFolder(a, b *uuid.UUID) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

// Return an error to storage on excess bytes so PutUpload cannot publish an
// oversize object. Unlike LimitReader, reaching the bound does not fake EOF.
type boundedReader struct {
	ctx  context.Context
	r    io.Reader
	left int64
}

func (r *boundedReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	if r.left == 0 {
		var extra [1]byte
		n, err := r.r.Read(extra[:])
		if n > 0 {
			return 0, apperr.PayloadTooLarge("upload exceeds available size budget")
		}
		return 0, err
	}
	if int64(len(p)) > r.left {
		p = p[:r.left]
	}
	n, err := r.r.Read(p)
	r.left -= int64(n)
	return n, err
}
