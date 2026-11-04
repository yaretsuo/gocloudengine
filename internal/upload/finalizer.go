package upload

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/files"
)

type UploadExecutor interface {
	WithTx(context.Context, uuid.UUID, uuid.UUID, func(*files.UploadOperationTx) error) error
	WithResolutionTx(context.Context, uuid.UUID, uuid.UUID, func(*files.UploadOperationTx) error) error
}

// BlobReader deliberately provides no Delete/Cleanup or Put methods.
type BlobReader interface {
	Open(context.Context, string) (io.ReadSeekCloser, int64, error)
}

type CompletionPolicy struct {
	MaxUploadBytes int64
	// FinalizeTimeout includes preflight and blob verification, not just SQL.
	// Coordinate it with the admission policy's immutable operation budget.
	FinalizeTimeout, ResolutionTimeout time.Duration
}

// Completion.State == "" means unknown. File==nil with State==committed means
// the historical upload completed but the file has since been removed.
type Completion struct {
	State files.UploadState
	File  *files.File
}

type Finalizer struct {
	executor UploadExecutor
	blobs    BlobReader
	policy   CompletionPolicy
}

func NewFinalizer(executor UploadExecutor, blobs BlobReader, policy CompletionPolicy) (*Finalizer, error) {
	if executor == nil || blobs == nil || policy.MaxUploadBytes <= 0 || policy.MaxUploadBytes == math.MaxInt64 || policy.FinalizeTimeout <= 0 || policy.ResolutionTimeout <= 0 {
		return nil, fmt.Errorf("invalid upload completion dependencies or policy")
	}
	return &Finalizer{executor: executor, blobs: blobs, policy: policy}, nil
}

// Finalize is opt-in and is NOT called by StageHTTP or production handlers.
// Call only after the operation's sole writer has finished PutUpload.
// Blob verification is outside SQL locks; T2 repeats state/folder/quota/expiry
// validation and atomically writes files + committed. No error deletes bytes.
func (f *Finalizer) Finalize(parent context.Context, owner, id uuid.UUID, content files.UploadedContent) (Completion, error) {
	content.SHA256 = bytes.Clone(content.SHA256)
	ctx, cancel := context.WithTimeout(parent, f.policy.FinalizeTimeout)
	defer cancel()
	var op files.UploadOperation
	var existing files.ResolvedUpload
	err := f.executor.WithTx(ctx, owner, id, func(tx *files.UploadOperationTx) error {
		var err error
		op, err = tx.Lock()
		if err != nil {
			return err
		}
		if op.State != files.UploadPending {
			existing, err = tx.Resolve("finalize_failed")
			return err
		}
		return nil
	})
	if err != nil {
		return f.afterFailure(parent, owner, id, err)
	}
	if op.State != files.UploadPending {
		return completedReplay(existing)
	}
	if op.Expired {
		return f.afterFailure(parent, owner, id, files.ErrUploadExpired)
	}
	if err := f.verify(ctx, op.StorageKey, content); err != nil {
		return f.afterFailure(parent, owner, id, err)
	}
	var file files.File
	err = f.executor.WithTx(ctx, owner, id, func(tx *files.UploadOperationTx) error {
		var err error
		file, err = tx.Finalize(content)
		return err
	})
	if err != nil {
		return f.afterFailure(parent, owner, id, err)
	}
	return Completion{State: files.UploadCommitted, File: &file}, nil
}

func completedReplay(result files.ResolvedUpload) (Completion, error) {
	out := Completion{State: result.Operation.State, File: result.File}
	if out.State == files.UploadAborted {
		return out, files.ErrUploadTerminal
	}
	if out.State == files.UploadCommitted && out.File == nil {
		return out, apperr.NotFound("completed upload file has been removed")
	}
	return out, nil
}

func (f *Finalizer) afterFailure(parent context.Context, owner, id uuid.UUID, cause error) (Completion, error) {
	resolved, err := f.resolve(parent, owner, id, "finalize_failed")
	if err != nil {
		return Completion{}, errors.Join(cause, err)
	}
	if resolved.State == files.UploadCommitted {
		if resolved.File == nil {
			return resolved, apperr.NotFound("completed upload file has been removed")
		}
		return resolved, nil // T2 committed even if its response was lost.
	}
	return resolved, cause
}

// Resolve/Cancel use new bounded contexts, independent of request cancellation.
// The executor leases a new primary connection. A live T2 is allowed to finish;
// a lock timeout or ANY transaction error leaves the outcome unknown.
func (f *Finalizer) Resolve(parent context.Context, owner, id uuid.UUID) (Completion, error) {
	return f.resolve(parent, owner, id, "finalize_failed")
}
func (f *Finalizer) Cancel(parent context.Context, owner, id uuid.UUID) (Completion, error) {
	return f.resolve(parent, owner, id, "cancelled")
}

func (f *Finalizer) resolve(parent context.Context, owner, id uuid.UUID, code string) (Completion, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), f.policy.ResolutionTimeout)
	defer cancel()
	var resolved files.ResolvedUpload
	err := f.executor.WithResolutionTx(ctx, owner, id, func(tx *files.UploadOperationTx) error {
		var err error
		resolved, err = tx.Resolve(code)
		return err
	})
	if err != nil {
		return Completion{}, fmt.Errorf("resolve upload %s: %w", id, err)
	}
	return Completion{State: resolved.Operation.State, File: resolved.File}, nil
}

func (f *Finalizer) verify(ctx context.Context, key string, content files.UploadedContent) (err error) {
	if content.Size < 0 || content.Size > f.policy.MaxUploadBytes || len(content.SHA256) != sha256.Size {
		return apperr.Validation("invalid upload size/hash")
	}
	body, size, err := f.blobs.Open(ctx, key)
	if err != nil {
		return fmt.Errorf("verify upload object: %w", err)
	}
	defer func() { err = errors.Join(err, body.Close()) }()
	if size != content.Size {
		return apperr.Validation("upload object size mismatch")
	}
	hash := sha256.New()
	sniff := &sniffReader{r: &boundedReader{ctx: ctx, r: body, left: content.Size}}
	n, err := io.Copy(hash, sniff)
	if err != nil {
		return err
	}
	if n != content.Size || !bytes.Equal(hash.Sum(nil), content.SHA256) {
		return apperr.Validation("upload object hash mismatch")
	}
	mime := "application/octet-stream"
	if len(sniff.head) > 0 {
		mime = http.DetectContentType(sniff.head)
	}
	if mime != content.MIME {
		return apperr.Validation("upload object MIME mismatch")
	}
	return ctx.Err()
}
