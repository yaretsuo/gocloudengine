package auth

import (
	"context"
	"errors"
	"net/http"

	"github.com/google/uuid"

	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/audit"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/httpx"
	"github.com/yaretsuo/gocloudengine/internal/users"
)

type changePasswordRequest struct {
	CurrentPassword string `json:"current_password"`
	NewPassword     string `json:"new_password"`
	TOTPCode        string `json:"totp_code"`
}

// ChangePassword replaces the caller’s password and ends their sessions.
func (h *Handler) ChangePassword(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	session, ok := httpx.SessionFrom(r.Context())
	if !ok {
		httpx.WriteError(w, r, invalidSession())
		return
	}
	var req changePasswordRequest
	if err := httpx.DecodeJSON(w, r, &req, 16<<10); err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), handlerTimeout)
	defer cancel()
	if err := h.svc.changePassword(ctx, session, req); err != nil {
		var appErr *apperr.Error
		switch {
		case errors.As(err, &appErr):
			err = apperr.New(appErr.Status, appErr.Code, appErr.Message)
		case ctx.Err() != nil:
			err = ctx.Err()
		default:
			// Database diagnostics can include bound values or failing rows.
			err = errors.New("password change transaction failed")
		}
		httpx.WriteError(w, r, err)
		return
	}
	httpx.NoContent(w)
}

func (s *Service) changePassword(ctx context.Context, session httpx.SessionIdentity, req changePasswordRequest) error {
	if req.CurrentPassword == "" {
		return apperr.Validation("current password is required")
	}
	if err := users.ValidatePassword(req.NewPassword); err != nil {
		return err
	}
	if req.NewPassword == req.CurrentPassword {
		return apperr.Validation("new password must differ from the current password")
	}
	account, err := s.users.ByID(ctx, session.UserID)
	if apperr.IsNotFound(err) {
		return invalidSession()
	}
	if err != nil {
		return err
	}
	if account.BlockedAt != nil || account.PasswordChangeRequired || account.SecurityVersion != session.SecurityVersion {
		return invalidSession()
	}
	if err := s.VerifyAccountPassword(ctx, account, req.CurrentPassword); err != nil {
		var appErr *apperr.Error
		if errors.As(err, &appErr) && appErr.Status == http.StatusUnauthorized {
			return apperr.New(http.StatusUnauthorized, "invalid_current_password", "incorrect current password")
		}
		return err
	}
	hash, err := s.HashPassword(ctx, req.NewPassword)
	if err != nil {
		return err
	}

	readyToCommit := false
	err = s.withTx(ctx, func(ctx context.Context, q database.Querier) error {
		store := s.users.WithAuthTx(q)
		fresh, err := lockPasswordAccount(ctx, store, account)
		if err != nil {
			var appErr *apperr.Error
			if errors.As(err, &appErr) && appErr.Status == http.StatusUnauthorized {
				return invalidSession()
			}
			return err
		}
		if err := s.checkWriteSession(ctx, q, session); err != nil {
			return err
		}
		if fresh.OTPSecret != "" {
			if err := s.consumeOTP(ctx, store, fresh, req.TOTPCode); err != nil {
				return err
			}
		}
		// The password update fires the B4 trigger, which bumps the security
		// version, clears pending enrollment and revokes every refresh family.
		if err := users.NewPostgresStore(q).ChangePassword(ctx, fresh.ID, hash); err != nil {
			return err
		}
		if err := audit.Record(ctx, q, uuid.New(), audit.Event{
			Source: audit.SourceWeb, Action: audit.ActionChangePassword,
			ActorID: &fresh.ID, TargetID: fresh.ID,
		}); err != nil {
			return err
		}
		readyToCommit = true
		return nil
	})
	if err != nil && readyToCommit {
		return apperr.New(http.StatusServiceUnavailable, "password_change_outcome_unknown", "could not confirm whether the password changed")
	}
	return err
}

func invalidSession() error {
	return apperr.Unauthorized("invalid or expired access token")
}

func (s *Service) checkWriteSession(ctx context.Context, q database.Querier, session httpx.SessionIdentity) error {
	if !session.ValidUntil.After(s.issuer.now()) {
		return invalidSession()
	}
	_, err := CheckSession(ctx, q, session)
	if errors.Is(err, ErrInvalidToken) {
		return invalidSession()
	}
	return err
}
