package upload

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/yaretsuo/gocloudengine/internal/apikey"
	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/files"
	"github.com/yaretsuo/gocloudengine/internal/httpx"
	"github.com/yaretsuo/gocloudengine/internal/storage"
)

// GuardBodyAdmission bounds unread HTTP/1 bodies even if readiness or auth
// rejects a resumable request before its handler starts.
func (s *Sessions) GuardBodyAdmission(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor == 1 && r.ContentLength != 0 &&
			(r.URL.Path == "/api/v1/upload-sessions" || strings.HasPrefix(r.URL.Path, "/api/v1/upload-sessions/")) {
			if err := http.NewResponseController(w).SetReadDeadline(time.Now().Add(s.policy.AdmissionTimeout)); err != nil {
				rejectPartBody(w, r)
				writeSessionError(w, r, err)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

type sessionResponse struct {
	ReplaceFileID      *uuid.UUID `json:"replace_file_id,omitempty"`
	ExpectedGeneration *int64     `json:"expected_generation,omitempty"`
	ID                 uuid.UUID  `json:"id"`
	Name               string     `json:"name"`
	FolderID           *uuid.UUID `json:"folder_id"`
	Size               int64      `json:"size"`
	ChunkBytes         int64      `json:"chunk_bytes"`
	PartTimeoutMS      int64      `json:"part_timeout_ms"`
	ConfirmedBytes     int64      `json:"confirmed_bytes"`
	PrefixSHA256       string     `json:"prefix_sha256"`
	State              string     `json:"state"`
	ExpiresAt          time.Time  `json:"expires_at"`
	HardExpiresAt      time.Time  `json:"hard_expires_at"`
	FailureCode        string     `json:"failure_code,omitempty"`
	FinalizeError      string     `json:"finalize_error,omitempty"`
	FileID             *uuid.UUID `json:"file_id,omitempty"`
	PublishedName      string     `json:"published_name,omitempty"`
}

func (s *Sessions) response(ctx context.Context, state files.UploadSession) sessionResponse {
	_, partTimeout, _ := s.policy.partBudgets(state.ChunkBytes)
	out := sessionResponse{ReplaceFileID: state.ReplaceFileID, ExpectedGeneration: state.ExpectedGeneration, ID: state.ID, Name: state.Name, FolderID: state.FolderID, Size: state.Size, ChunkBytes: state.ChunkBytes,
		PartTimeoutMS:  partTimeout.Milliseconds(),
		ConfirmedBytes: state.ConfirmedBytes, PrefixSHA256: hex.EncodeToString(state.PrefixSHA256), State: string(state.State),
		ExpiresAt: state.IdleUntil, HardExpiresAt: state.ExpiresAt, FailureCode: state.FailureCode, FinalizeError: state.FinalizeError}
	switch state.State {
	case files.UploadPending:
		switch {
		case state.Remaining <= 0:
			out.State = "expired"
		case s.isVerifying(state.ID):
			out.State = "verifying"
		case state.ConfirmedBytes == state.Size:
			out.State = "ready"
		}
	case files.UploadCommitted:
		out.FileID = &state.FileID
		// An upload-only client must not track subsequent renames.
		if p, ok := apikey.From(ctx); !ok || p.Permissions.Allows(apikey.Read) {
			out.PublishedName = state.PublishedName
		}
	}
	return out
}

// Routes mounts the session protocol below an authenticated route.
func (s *Sessions) Routes(r chi.Router) {
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "private, no-store")
			next.ServeHTTP(w, r)
		})
	})
	r.Post("/", s.createHTTP)
	r.Get("/", s.listHTTP)
	r.Get("/requests/{id}", s.sessionHTTP(func(r *http.Request, owner, key uuid.UUID) (files.UploadSession, error) {
		ctx, stop := context.WithTimeout(r.Context(), s.policy.AdmissionTimeout)
		defer stop()
		return s.journal.FindSessionByRequest(ctx, owner, key)
	}, false))
	r.Get("/{id}", s.sessionHTTP(func(r *http.Request, owner, id uuid.UUID) (files.UploadSession, error) {
		ctx, stop := context.WithTimeout(r.Context(), s.policy.AdmissionTimeout)
		defer stop()
		return s.journal.ReadSession(ctx, owner, id)
	}, false))
	r.Delete("/{id}", s.sessionHTTP(func(r *http.Request, owner, id uuid.UUID) (files.UploadSession, error) {
		return s.cancel(r.Context(), owner, id)
	}, false))
	r.Post("/{id}/finalize", s.sessionHTTP(func(r *http.Request, owner, id uuid.UUID) (files.UploadSession, error) {
		return s.requestFinalize(r.Context(), owner, id)
	}, true))
	r.Put("/{id}/parts/{offset}", s.putHTTP)
}

func (s *Sessions) createHTTP(w http.ResponseWriter, r *http.Request) {
	owner, _ := httpx.UserID(r.Context())
	var in struct {
		CheckName          bool       `json:"check_name"`
		ReplaceFileID      *uuid.UUID `json:"replace_file_id,omitempty"`
		ExpectedGeneration *int64     `json:"expected_generation,omitempty"`
		RequestID          uuid.UUID  `json:"request_id"`
		Name               string     `json:"name"`
		FolderID           *uuid.UUID `json:"folder_id"`
		Size               *int64     `json:"size"`
	}
	if err := httpx.DecodeJSON(w, r, &in, 4096); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if p, ok := apikey.From(r.Context()); ok && ((in.CheckName && !p.Permissions.Allows(apikey.Read)) || (in.ReplaceFileID != nil && !p.Permissions.Allows(apikey.Read|apikey.Write))) {
		httpx.WriteError(w, r, apikey.Denied())
		return
	}
	if in.Size == nil {
		httpx.WriteError(w, r, apperr.Validation("file size is required"))
		return
	}
	if (in.ReplaceFileID == nil) != (in.ExpectedGeneration == nil) || in.ReplaceFileID != nil && (*in.ReplaceFileID == uuid.Nil || *in.ExpectedGeneration < 1 || (in.FolderID != nil && !in.CheckName)) {
		httpx.WriteError(w, r, apperr.Validation("invalid replacement target, generation or destination"))
		return
	}
	state, err := s.start(r.Context(), owner, in.RequestID, in.Name, in.FolderID, *in.Size, in.ReplaceFileID, in.ExpectedGeneration, in.CheckName)
	var conflict *files.UploadNameConflict
	if errors.As(err, &conflict) {
		w.Header().Set("X-Upload-Error-Code", "name_conflict")
		httpx.JSON(w, http.StatusConflict, map[string]any{
			"error":    map[string]string{"code": "name_conflict", "message": conflict.Error()},
			"conflict": conflict,
		})
		return
	}
	if err != nil {
		writeSessionError(w, r, err)
		return
	}
	w.Header().Set("Location", "/api/v1/upload-sessions/"+state.ID.String())
	httpx.JSON(w, http.StatusCreated, s.response(r.Context(), state))
}

func (s *Sessions) listHTTP(w http.ResponseWriter, r *http.Request) {
	owner, _ := httpx.UserID(r.Context())
	ctx, stop := context.WithTimeout(r.Context(), s.policy.AdmissionTimeout)
	defer stop()
	states, err := s.journal.ListSessions(ctx, owner, 100)
	if err != nil {
		writeSessionError(w, r, err)
		return
	}
	out := make([]sessionResponse, 0, len(states))
	for _, state := range states {
		out = append(out, s.response(r.Context(), state))
	}
	httpx.JSON(w, http.StatusOK, out)
}

func (s *Sessions) sessionHTTP(fn func(*http.Request, uuid.UUID, uuid.UUID) (files.UploadSession, error), finalize bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		owner, _ := httpx.UserID(r.Context())
		id, err := sessionID(r)
		if err != nil {
			writeSessionError(w, r, err)
			return
		}
		if r.ContentLength != 0 {
			rejectPartBody(w, r)
			writeSessionError(w, r, apperr.Validation("this operation requires an empty request body"))
			return
		}
		state, err := fn(r, owner, id)
		if err != nil {
			writeSessionError(w, r, err)
			return
		}
		status := http.StatusOK
		if finalize && state.State == files.UploadPending {
			status = http.StatusAccepted
		}
		httpx.JSON(w, status, s.response(r.Context(), state))
	}
}

func sessionID(r *http.Request) (uuid.UUID, error) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil || id == uuid.Nil {
		return uuid.Nil, apperr.NotFound("upload session not found")
	}
	return id, nil
}

func writeSessionError(w http.ResponseWriter, r *http.Request, err error) {
	err = sessionError(err)
	var app *apperr.Error
	if errors.As(err, &app) {
		w.Header().Set("X-Upload-Error-Code", app.Code)
		if app.Status == http.StatusTooManyRequests {
			w.Header().Set("Retry-After", "2")
		}
	}
	httpx.WriteError(w, r, err)
}

func rejectPartBody(w http.ResponseWriter, r *http.Request) {
	if r.ProtoMajor == 1 {
		r.Close = true
		w.Header().Set("Connection", "close")
		_ = http.NewResponseController(w).SetReadDeadline(time.Now())
	}
}

func (s *Sessions) putHTTP(w http.ResponseWriter, r *http.Request) {
	owner, _ := httpx.UserID(r.Context())
	state, err := s.receivePart(w, r, owner)
	if err != nil {
		rejectPartBody(w, r)
		writeSessionError(w, r, err)
		return
	}
	httpx.JSON(w, http.StatusOK, s.response(r.Context(), state))
}

func (s *Sessions) receivePart(w http.ResponseWriter, r *http.Request, owner uuid.UUID) (files.UploadSession, error) {
	var state files.UploadSession
	started := time.Now()
	if s.ctx.Err() != nil {
		return state, files.UploadUnavailable()
	}
	id, err := sessionID(r)
	if err != nil {
		return state, err
	}
	raw := chi.URLParam(r, "offset")
	offset, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || offset < 0 || raw != strconv.FormatInt(offset, 10) {
		return state, apperr.Validation("invalid upload offset")
	}
	admission, stop := context.WithTimeout(r.Context(), s.policy.AdmissionTimeout)
	defer stop()
	// Scope lock acquisition to operations owned by the authenticated caller.
	state, err = s.journal.ReadSession(admission, owner, id)
	if err != nil {
		return state, err
	}
	if err := openSession(state); err != nil {
		return state, err
	}
	release, err := s.budget.Acquire(admission, owner.String())
	if err != nil {
		return state, err
	}
	defer release()
	unlock, err := s.blobs.LockUpload(id, false)
	if err != nil {
		return state, err
	}
	defer unlock()
	sampled := time.Now()
	state, err = s.journal.ConfirmSession(admission, owner, id)
	if err != nil {
		return state, err
	}
	if err := openSession(state); err != nil {
		return state, err
	}
	if offset >= state.Size || offset%state.ChunkBytes != 0 {
		return state, apperr.Validation("offset must be on a part boundary inside the file")
	}
	if offset > state.ConfirmedBytes {
		return state, apperr.New(http.StatusConflict, "upload_offset", "part starts after the confirmed offset")
	}
	length := min(state.ChunkBytes, state.Size-offset)
	if r.ContentLength >= 0 && r.ContentLength != length {
		return state, storage.ErrPartSize
	}

	dataBudget, requestBudget, err := s.policy.partBudgets(state.ChunkBytes)
	if err != nil {
		return state, err
	}
	sessionEnd := sampled.Add(state.Remaining)
	hard := minTime(started.Add(requestBudget), sessionEnd)
	dataEnd := minTime(time.Now().Add(dataBudget), hard)
	ctx, stopRequest := context.WithDeadline(r.Context(), hard)
	defer stopRequest()
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	body, err := newDeadlineBody(ctx, cancel, w, r, hard, s.policy.IdleTimeout)
	if err != nil {
		return state, err
	}
	defer func() { _ = body.Close() }()
	if err := body.phaseDeadline(dataEnd); err != nil {
		return state, err
	}
	if offset < state.ConfirmedBytes {
		match, err := s.blobs.MatchUploadPart(ctx, state.Identity(), offset, length, state.ConfirmedBytes == state.Size, body)
		if err != nil {
			return state, err
		}
		if !match {
			return state, apperr.New(http.StatusConflict, "part_conflict", "part differs from the previously confirmed bytes")
		}
		// A cancellation can have completed while the duplicate body was read.
		confirm, stop := context.WithTimeout(ctx, s.policy.AdmissionTimeout)
		defer stop()
		return s.journal.ConfirmSession(confirm, owner, id)
	}
	if err := s.budget.CheckWrite(); err != nil {
		return state, err
	}
	part, err := s.blobs.WriteUploadPart(ctx, state.Identity(), offset, length, state.Size, &guardedReader{Reader: body, budget: s.budget})
	if err != nil {
		return state, err
	}
	prefix := storage.ExtendUploadPrefix(state.PrefixSHA256, part)
	ack, stopAck := context.WithTimeout(ctx, s.policy.AdmissionTimeout)
	confirmed, err := s.journal.AcknowledgePart(ack, owner, id, offset, offset+length, prefix[:])
	stopAck()
	if err == nil {
		return confirmed, nil
	}
	read, stopRead := s.resolution(ctx)
	defer stopRead()
	known, readErr := s.journal.ConfirmSession(read, owner, id)
	if readErr == nil && known.ConfirmedBytes == offset+length && bytes.Equal(known.PrefixSHA256, prefix[:]) {
		return known, nil
	}
	return state, err
}
