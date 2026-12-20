package administration

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/resource"
	"github.com/yaretsuo/gocloudengine/internal/users"
)

const maxPageSize = 100

type accountView struct {
	ID                     uuid.UUID  `json:"id"`
	Email                  *string    `json:"email"`
	DeletionStartedAt      *time.Time `json:"deletion_started_at,omitempty"`
	DeletedAt              *time.Time `json:"deleted_at,omitempty"`
	DeletionErrorCode      string     `json:"deletion_error_code,omitempty"`
	Role                   users.Role `json:"role"`
	BlockedAt              *time.Time `json:"blocked_at"`
	QuotaBytes             quotaJSON  `json:"quota_bytes"`
	CreatedAt              time.Time  `json:"created_at"`
	PasswordChangeRequired bool       `json:"password_change_required"`
	TOTPEnabled            bool       `json:"totp_enabled"`
}

type quotaJSON int64

func (q quotaJSON) MarshalJSON() ([]byte, error) {
	if int64(q) == resource.UnlimitedQuota {
		return []byte("null"), nil
	}
	return []byte(strconv.Quote(strconv.FormatInt(int64(q), 10))), nil
}

const accountColumns = "id,email,role,blocked_at,quota_bytes,created_at,password_change_required,COALESCE(otp_secret,'')<>'',deletion_started_at,deleted_at,COALESCE(deletion_error_code,'')"

func scanAccount(row interface{ Scan(...any) error }) (accountView, error) {
	var u accountView
	err := row.Scan(&u.ID, &u.Email, &u.Role, &u.BlockedAt, &u.QuotaBytes, &u.CreatedAt, &u.PasswordChangeRequired, &u.TOTPEnabled, &u.DeletionStartedAt, &u.DeletedAt, &u.DeletionErrorCode)
	return u, err
}

func readAccount(ctx context.Context, q database.Querier, id uuid.UUID) (accountView, error) {
	u, err := scanAccount(q.QueryRowContext(ctx, `SELECT `+accountColumns+` FROM users WHERE id=$1`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return accountView{}, apperr.NotFound("target account not found")
	}
	return u, err
}

type pageRequest struct {
	after uuid.UUID
	limit int
}

type page[T any] struct {
	Items      []T        `json:"items"`
	NextCursor *uuid.UUID `json:"next_cursor"`
}

func collectPage[T any](rows *sql.Rows, limit int, scan func(*sql.Rows) (T, uuid.UUID, error)) (page[T], error) {
	defer func() { _ = rows.Close() }()
	p := page[T]{Items: make([]T, 0, limit)}
	var last uuid.UUID
	for rows.Next() {
		if len(p.Items) == limit {
			p.NextCursor = &last
			break
		}
		item, id, err := scan(rows)
		if err != nil {
			return page[T]{}, err
		}
		p.Items = append(p.Items, item)
		last = id
	}
	return p, rows.Err()
}

type accountFilters struct {
	search  string
	role    users.Role
	blocked *bool
}

// A literal case-insensitive substring keeps wildcard characters in emails literal.
const accountPageSQL = `FROM users
		WHERE deleted_at IS NULL AND id>$1 AND ($2='' OR strpos(email,lower($2))>0)
		  AND ($3='' OR role=$3) AND ($4::boolean IS NULL OR (blocked_at IS NOT NULL)=$4)
		ORDER BY id LIMIT $5`

func (s *Service) listAccounts(ctx context.Context, p pageRequest, filters accountFilters) (page[accountView], error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+accountColumns+` `+accountPageSQL,
		p.after, filters.search, filters.role, filters.blocked, p.limit+1)
	if err != nil {
		return page[accountView]{}, err
	}
	return collectPage(rows, p.limit, func(row *sql.Rows) (accountView, uuid.UUID, error) {
		u, err := scanAccount(row)
		return u, u.ID, err
	})
}

type sessionView struct {
	FamilyID         uuid.UUID `json:"family_id"`
	LastIssuedAt     time.Time `json:"last_issued_at"`
	RefreshExpiresAt time.Time `json:"refresh_expires_at"`
	FamilyExpiresAt  time.Time `json:"family_expires_at"`
}

// Shared by the RC3.5 directory and the security summary. These predicates
// match the account and refresh-family eligibility checks of B4.
const activeSessionSQL = `t.revoked_at IS NULL
	AND t.expires_at>statement_timestamp() AND t.family_expires_at>statement_timestamp()
	AND u.blocked_at IS NULL AND NOT u.password_change_required
	AND t.security_version=u.security_version AND t.mfa=(COALESCE(u.otp_secret,'')<>'')`

func (s *Service) listSessions(ctx context.Context, id uuid.UUID, p pageRequest) (page[sessionView], error) {
	var exists bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT FROM users WHERE id=$1)`, id).Scan(&exists); err != nil {
		return page[sessionView]{}, err
	}
	if !exists {
		return page[sessionView]{}, apperr.NotFound("target account not found")
	}

	// Select one current refresh row per family with the same liveness predicates as B4.
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT ON (t.family_id)
		t.family_id,t.created_at,t.expires_at,t.family_expires_at
		FROM refresh_tokens t JOIN users u ON u.id=t.user_id
		WHERE t.user_id=$1 AND t.family_id>$2 AND `+activeSessionSQL+`
		ORDER BY t.family_id,t.created_at DESC,t.id DESC LIMIT $3`, id, p.after, p.limit+1)
	if err != nil {
		return page[sessionView]{}, err
	}
	return collectPage(rows, p.limit, func(row *sql.Rows) (sessionView, uuid.UUID, error) {
		var session sessionView
		err := row.Scan(&session.FamilyID, &session.LastIssuedAt, &session.RefreshExpiresAt, &session.FamilyExpiresAt)
		return session, session.FamilyID, err
	})
}
