package auth

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/yaretsuo/gocloudengine/internal/apikey"
	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/httpx"
)

type keyView struct {
	ID          uuid.UUID  `json:"id"`
	RequestID   uuid.UUID  `json:"creation_request_id"`
	Name        string     `json:"name"`
	Permissions []string   `json:"permissions"`
	Created     time.Time  `json:"created_at"`
	Expires     time.Time  `json:"expires_at"`
	LastUsed    *time.Time `json:"last_used_at"`
	Revoked     *time.Time `json:"revoked_at"`
	Status      string     `json:"status"`
}

func keyError(w http.ResponseWriter, r *http.Request, err error) {
	var app *apperr.Error
	if errors.As(err, &app) && app.Status < 500 {
		httpx.WriteError(w, r, apperr.New(app.Status, app.Code, app.Message))
		return
	}
	// SQL diagnostics may contain rows, including credential hashes.
	httpx.WriteError(w, r, apperr.New(503, "key_unavailable", "API key operation unavailable; refresh the list"))
}

// ListKeys lists credential metadata for the current browser session.
func (h *Handler) ListKeys(w http.ResponseWriter, r *http.Request) {
	session, ok := httpx.SessionFrom(r.Context())
	if !ok {
		keyError(w, r, invalidSession())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), handlerTimeout)
	defer cancel()
	items := []keyView{}
	err := h.svc.withTx(ctx, func(ctx context.Context, q database.Querier) (err error) {
		rows, err := q.QueryContext(ctx, `SELECT id,creation_request_id,name,permissions,created_at,expires_at,last_used_at,revoked_at,
 CASE WHEN revoked_at IS NOT NULL THEN 'revoked' WHEN expires_at<=statement_timestamp() THEN 'expired' ELSE 'active' END AS status
 FROM personal_api_keys WHERE owner_id=$1 ORDER BY (revoked_at IS NULL AND expires_at>statement_timestamp()) DESC,created_at DESC LIMIT 100`, session.UserID)
		if err != nil {
			return err
		}
		defer func() { err = errors.Join(err, rows.Close()) }()
		for rows.Next() {
			var item keyView
			var mask apikey.Mask
			if err := rows.Scan(&item.ID, &item.RequestID, &item.Name, &mask, &item.Created, &item.Expires, &item.LastUsed, &item.Revoked, &item.Status); err != nil {
				return err
			}
			item.Permissions = mask.Names()
			items = append(items, item)
		}
		return rows.Err()
	})
	if err != nil {
		keyError(w, r, err)
		return
	}
	httpx.JSON(w, 200, map[string]any{"items": items})
}

type keyRequest struct {
	RequestID   uuid.UUID `json:"request_id"`
	Name        string    `json:"name"`
	Permissions []string  `json:"permissions"`
	Days        int       `json:"expires_in_days"`
	Password    string    `json:"current_password"`
	OTP         string    `json:"totp_code"`
}

// CreateKey returns the secret once, after reauthentication and commit.
func (h *Handler) CreateKey(w http.ResponseWriter, r *http.Request) {
	session, ok := httpx.SessionFrom(r.Context())
	if !ok {
		keyError(w, r, invalidSession())
		return
	}
	var in keyRequest
	if err := httpx.DecodeJSON(w, r, &in, 16<<10); err != nil {
		keyError(w, r, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), handlerTimeout)
	defer cancel()
	view, raw, err := h.svc.createKey(ctx, session, in)
	if err != nil {
		keyError(w, r, err)
		return
	}
	httpx.JSON(w, 201, struct {
		keyView
		Key string `json:"key"`
	}{view, raw})
}

func (s *Service) createKey(ctx context.Context, session httpx.SessionIdentity, in keyRequest) (keyView, string, error) {
	var view keyView
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || strings.IndexFunc(in.Name, unicode.IsControl) >= 0 || utf8.RuneCountInString(in.Name) > 80 || in.RequestID == uuid.Nil || in.Password == "" {
		return view, "", apperr.Validation("name, request ID and current password required")
	}
	switch in.Days {
	case 7, 30, 90, 180, 365:
	default:
		return view, "", apperr.Validation("invalid key lifetime")
	}
	mask, err := apikey.ParsePermissions(in.Permissions)
	if err != nil {
		return view, "", err
	}
	account, err := s.users.ByID(ctx, session.UserID)
	if err != nil {
		return view, "", err
	}
	if err = s.VerifyAccountPassword(ctx, account, in.Password); err != nil {
		return view, "", err
	}
	id, raw, hash := apikey.Generate()
	view = keyView{ID: id, RequestID: in.RequestID, Name: in.Name, Permissions: mask.Names(), Status: "active"}
	err = s.withTx(ctx, func(ctx context.Context, q database.Querier) error {
		store := s.users.WithAuthTx(q)
		fresh, err := lockPasswordAccount(ctx, store, account)
		if err != nil {
			return err
		}
		if err = s.checkWriteSession(ctx, q, session); err != nil {
			return err
		}
		var duplicate, full bool
		if err = q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM personal_api_keys WHERE owner_id=$1 AND creation_request_id=$2),
 (SELECT count(*)>=20 FROM personal_api_keys WHERE owner_id=$1 AND revoked_at IS NULL AND expires_at>statement_timestamp())`, fresh.ID, in.RequestID).Scan(&duplicate, &full); err != nil {
			return err
		}
		if duplicate {
			return apperr.Conflict("creation already completed; refresh the list")
		}
		if full {
			return apperr.Conflict("maximum of 20 active API keys reached")
		}
		if fresh.OTPSecret != "" {
			if err = s.consumeOTP(ctx, store, fresh, in.OTP); err != nil {
				return err
			}
		}
		if _, err = q.ExecContext(ctx, `DELETE FROM personal_api_keys WHERE id IN (SELECT id FROM personal_api_keys WHERE owner_id=$1
 AND LEAST(revoked_at,expires_at)<statement_timestamp()-interval '30 days' ORDER BY created_at LIMIT 100)`, fresh.ID); err != nil {
			return err
		}
		return q.QueryRowContext(ctx, `INSERT INTO personal_api_keys(id,owner_id,creation_request_id,name,secret_hash,permissions,security_version,expires_at)
 VALUES($1,$2,$3,$4,$5,$6,$7,statement_timestamp()+$8::integer*interval '24 hours') RETURNING created_at,expires_at`,
			id, fresh.ID, in.RequestID, in.Name, hash, mask, fresh.SecurityVersion, in.Days).Scan(&view.Created, &view.Expires)
	})
	if err != nil {
		return keyView{}, "", err
	}
	return view, raw, nil
}

// RevokeKey revokes a key belonging to the current session owner.
func (h *Handler) RevokeKey(w http.ResponseWriter, r *http.Request) {
	session, ok := httpx.SessionFrom(r.Context())
	if !ok {
		keyError(w, r, invalidSession())
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		keyError(w, r, apperr.NotFound("API key not found"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), handlerTimeout)
	defer cancel()
	err = h.svc.withTx(ctx, func(ctx context.Context, q database.Querier) error {
		if _, err := h.svc.users.WithAuthTx(q).LockByID(ctx, session.UserID); err != nil {
			return err
		}
		if err := h.svc.checkWriteSession(ctx, q, session); err != nil {
			return err
		}
		var revoked bool
		err := q.QueryRowContext(ctx, `SELECT revoked_at IS NOT NULL FROM personal_api_keys WHERE owner_id=$1 AND id=$2`, session.UserID, id).Scan(&revoked)
		if errors.Is(err, sql.ErrNoRows) {
			return apperr.NotFound("API key not found")
		}
		if err != nil || revoked {
			return err
		}
		_, err = q.ExecContext(ctx, `UPDATE personal_api_keys SET revoked_at=clock_timestamp(),revocation_reason='owner' WHERE id=$1 AND owner_id=$2`, id, session.UserID)
		return err
	})
	if err != nil {
		keyError(w, r, err)
		return
	}
	httpx.NoContent(w)
}
