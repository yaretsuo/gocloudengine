package upload

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/files"
	"github.com/yaretsuo/gocloudengine/internal/httpx"
	"github.com/yaretsuo/gocloudengine/internal/resource"
	"github.com/yaretsuo/gocloudengine/internal/storage"
	"golang.org/x/time/rate"
)

// SessionStorage covers staging under the operation lock through durable publication.
type SessionStorage interface {
	LockUpload(uuid.UUID, bool) (func(), error)
	OpenUploadStage(context.Context, storage.UploadIdentity, bool) (*os.File, bool, int64, error)
	PublishUploadStage(context.Context, storage.UploadIdentity, *os.File, bool) error
	WriteUploadPart(context.Context, storage.UploadIdentity, int64, int64, int64, io.Reader) ([32]byte, error)
	MatchUploadPart(context.Context, storage.UploadIdentity, int64, int64, bool, io.Reader) (bool, error)
}

// Sessions coordinates resumable HTTP requests and bounded verification jobs.
type Sessions struct {
	wakeJanitor func()
	journal     *files.UploadOperations
	blobs       SessionStorage
	budget      *resource.UploadBudget
	policy      Policy
	settings    SessionPolicy
	maxBytes    int64
	creation    *httpx.RateLimiter
	globalRate  *rate.Limiter
	log         *slog.Logger

	ctx    context.Context
	stop   context.CancelFunc
	mu     sync.Mutex
	active map[uuid.UUID]context.CancelFunc
	wg     sync.WaitGroup
}

// NewSessions binds A02 storage and journal admission to the session policy.
func NewSessions(journal *files.UploadOperations, blobs SessionStorage, budget *resource.UploadBudget,
	p Policy, settings SessionPolicy, maxBytes int64, log *slog.Logger) (*Sessions, error) {
	if err := settings.Validate(); err != nil {
		return nil, err
	}
	if _, err := p.PartRequestBudget(); err != nil {
		return nil, err
	}
	ctx, stop := context.WithCancel(context.Background())
	return &Sessions{journal: journal, blobs: blobs, budget: budget, policy: p, settings: settings, maxBytes: maxBytes,
		creation: httpx.NewRateLimiter(rate.Every(2*time.Second), 12), globalRate: rate.NewLimiter(20, 40), log: log,
		ctx: ctx, stop: stop, active: make(map[uuid.UUID]context.CancelFunc)}, nil
}

// SetVersionCleanupWake wires the existing bounded janitor before serving.
func (s *Sessions) SetVersionCleanupWake(wake func()) { s.wakeJanitor = wake }

// StopAdmission stops accepting work and interrupts local verification jobs.
func (s *Sessions) StopAdmission() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stop()
}

// Close joins verification and resolution before storage and database shutdown.
func (s *Sessions) Close() {
	s.StopAdmission()
	s.wg.Wait()
}

func (s *Sessions) isVerifying(id uuid.UUID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.active[id] != nil
}

func (s *Sessions) start(ctx context.Context, owner, requestID uuid.UUID, name string, folder *uuid.UUID, size int64, target *uuid.UUID, generation *int64, checkName bool) (files.UploadSession, error) {
	if s.ctx.Err() != nil {
		return files.UploadSession{}, files.UploadUnavailable()
	}
	name, err := files.SanitizeName(name)
	if err != nil {
		return files.UploadSession{}, err
	}
	if requestID == uuid.Nil || size < 0 || (folder != nil && *folder == uuid.Nil) {
		return files.UploadSession{}, apperr.Validation("valid request ID, folder and nonnegative file size are required")
	}
	if !s.globalRate.Allow() || !s.creation.Allow(owner.String()) {
		return files.UploadSession{}, apperr.New(http.StatusTooManyRequests, "rate_limited", "too many upload session requests")
	}
	destination := folder
	if target != nil {
		folder = nil // The logical file owns the destination for a replacement.
	}
	id := uuid.New()
	in := files.UploadIntent{FileID: uuid.New(), StorageKey: storage.NewKey(), Name: name, FolderID: folder,
		TTL: s.settings.Lifetime, ReserveBytes: size,
		Session: &files.UploadSessionIntent{
			CheckName: checkName, ConflictFolder: destination, ReplaceFileID: target, ExpectedGeneration: generation,
			RequestID: requestID, Size: size, ChunkBytes: s.settings.ChunkBytes, IdleTimeout: s.settings.IdleTimeout,
		},
	}
	admission, stop := context.WithTimeout(ctx, s.policy.AdmissionTimeout)
	session, err := s.journal.StartSession(admission, owner, id, in, s.maxBytes)
	stop()
	if err == nil {
		return session, nil
	}
	var app *apperr.Error
	var conflict *files.UploadNameConflict
	if errors.As(err, &app) || errors.As(err, &conflict) {
		return files.UploadSession{}, err
	}
	resolution, stop := s.resolution(ctx)
	defer stop()
	session, resultErr := s.journal.ResolveSessionStart(resolution, owner, id, in)
	if resultErr == nil {
		return session, nil
	}
	return files.UploadSession{}, err
}

func (s *Sessions) resolution(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), s.policy.ResolutionTimeout)
}

func (s *Sessions) cancel(ctx context.Context, owner, id uuid.UUID) (files.UploadSession, error) {
	resolution, stop := s.resolution(ctx)
	defer stop()
	session, err := s.journal.CancelSession(resolution, owner, id)
	if err != nil {
		// If DELETE lost its COMMIT response, determine the historical outcome
		// with a new primary read. A still-open session can be cancelled again.
		followup, cancel := s.resolution(ctx)
		defer cancel()
		known, readErr := s.journal.ConfirmSession(followup, owner, id)
		if readErr != nil || known.State == files.UploadPending {
			return session, err
		}
		session = known
	}
	if session.State == files.UploadAborted {
		s.mu.Lock()
		if cancel := s.active[id]; cancel != nil {
			cancel()
		}
		s.mu.Unlock()
	}
	return session, nil
}

func (s *Sessions) requestFinalize(ctx context.Context, owner, id uuid.UUID) (files.UploadSession, error) {
	admission, stop := context.WithTimeout(ctx, s.policy.AdmissionTimeout)
	defer stop()
	session, err := s.journal.ConfirmSession(admission, owner, id)
	if err != nil || session.State != files.UploadPending {
		return session, err
	}
	if err := openSession(session); err != nil {
		return session, err
	}
	if session.ConfirmedBytes != session.Size {
		return session, apperr.New(http.StatusConflict, "upload_incomplete", "the upload is missing bytes")
	}
	if s.isVerifying(id) {
		return session, nil
	}
	release, err := s.budget.Acquire(admission, owner.String())
	if err != nil {
		return session, err
	}
	unlock, err := s.blobs.LockUpload(id, false)
	if err != nil {
		release()
		return session, err
	}
	// The phase can have changed while we acquired the filesystem lock.
	started := time.Now()
	session, err = s.journal.ConfirmSession(admission, owner, id)
	if err == nil && session.State == files.UploadPending {
		err = openSession(session)
	}
	if err == nil && session.State == files.UploadPending && session.FinalizeError != "" {
		err = s.journal.SetFinalizeError(admission, owner, id, "")
		session.FinalizeError = ""
	}
	if err != nil || session.State != files.UploadPending {
		unlock()
		release()
		return session, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx.Err() != nil {
		unlock()
		release()
		return session, files.UploadUnavailable()
	}
	verify, cancel := context.WithTimeout(s.ctx, min(s.settings.VerifyTimeout, session.Remaining-time.Since(started)))
	s.active[id] = cancel
	s.wg.Go(func() {
		defer cancel()
		defer release()
		defer unlock()
		defer func() {
			s.mu.Lock()
			delete(s.active, id)
			s.mu.Unlock()
		}()
		s.finalize(verify, owner, session)
	})
	return session, nil
}

func (s *Sessions) finalize(ctx context.Context, owner uuid.UUID, session files.UploadSession) {
	err := s.verifyAndCommit(ctx, owner, session)
	if err == nil {
		if session.ReplaceFileID != nil && s.wakeJanitor != nil {
			s.wakeJanitor()
		}
		return
	}
	resolution, stop := s.resolution(ctx)
	defer stop()
	known, readErr := s.journal.ConfirmSession(resolution, owner, session.ID)
	if readErr != nil || known.State != files.UploadPending || s.ctx.Err() != nil {
		return
	}
	code := "verify_failed"
	var app *apperr.Error
	switch {
	case errors.Is(err, storage.ErrStageIntegrity), errors.Is(err, fs.ErrNotExist):
		code = "upload_integrity"
	case errors.Is(err, context.DeadlineExceeded), errors.Is(ctx.Err(), context.DeadlineExceeded):
		code = "verify_timeout"
	case errors.As(err, &app):
		code = app.Code
	}
	if code == "version_conflict" {
		// Only an authoritative pending result permits a terminal abort.
		_ = s.journal.AbortConflict(resolution, owner, session.ID)
		return
	}
	if bookErr := s.journal.SetFinalizeError(resolution, owner, session.ID, code); bookErr != nil {
		s.log.Warn("upload verification status unavailable", "operation_id", session.ID)
	}
	s.log.Warn("upload verification failed", "operation_id", session.ID, "code", code)
}

func (s *Sessions) verifyAndCommit(ctx context.Context, owner uuid.UUID, session files.UploadSession) error {
	id := session.Identity()
	f, published, size, err := s.blobs.OpenUploadStage(ctx, id, true)
	if errors.Is(err, fs.ErrNotExist) && session.Size == 0 {
		if err := s.budget.CheckWrite(); err != nil {
			return err
		}
		if _, err := s.blobs.WriteUploadPart(ctx, id, 0, 0, 0, http.NoBody); err != nil {
			return err
		}
		f, published, size, err = s.blobs.OpenUploadStage(ctx, id, false)
	}
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	if size != session.Size {
		return storage.ErrStageIntegrity
	}
	prefix, full, sniff, err := storage.HashUploadPrefix(ctx, f, size, session.ChunkBytes)
	if err != nil {
		return err
	}
	if !bytes.Equal(prefix[:], session.PrefixSHA256) {
		return storage.ErrStageIntegrity
	}
	if err := s.blobs.PublishUploadStage(ctx, id, f, published); err != nil {
		return err
	}
	content := files.UploadedContent{Size: size, MIME: files.DetectMIME(sniff, session.Name), SHA256: full[:]}
	commit, stop := context.WithTimeout(ctx, s.policy.AdmissionTimeout)
	defer stop()
	return s.journal.WithTx(commit, owner, session.ID, func(tx *files.UploadOperationTx) error {
		_, err := tx.Finalize(content)
		return err
	})
}

func openSession(session files.UploadSession) error {
	if session.State != files.UploadPending {
		return apperr.New(http.StatusConflict, "upload_closed", "the upload session is closed")
	}
	if session.Remaining <= 0 {
		return files.ErrUploadExpired
	}
	return nil
}

func sessionError(err error) error {
	switch {
	case errors.Is(err, files.ErrUploadExpired):
		return apperr.New(http.StatusGone, "upload_expired", "the upload session expired")
	case errors.Is(err, storage.ErrUploadBusy):
		return apperr.New(http.StatusConflict, "upload_busy", "another request is using the upload session")
	case errors.Is(err, storage.ErrPartSize):
		return apperr.New(http.StatusBadRequest, "part_length", "part body length does not match the requested range")
	case errors.Is(err, storage.ErrStageIntegrity), errors.Is(err, fs.ErrNotExist):
		return apperr.New(http.StatusConflict, "upload_integrity", "upload staging failed its integrity check")
	case errors.Is(err, syscall.ENOSPC), errors.Is(err, syscall.EDQUOT):
		return resource.Denied("disk")
	case errors.Is(err, syscall.EFBIG):
		return apperr.PayloadTooLarge("the filesystem cannot store this file size")
	default:
		return uploadError(err)
	}
}
