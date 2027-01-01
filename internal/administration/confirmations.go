package administration

import (
	"context"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/auth"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/httpx"
	"github.com/yaretsuo/gocloudengine/internal/users"
)

const confirmationTokenBytes = 32

// Confirmations issues and applies operation-bound confirmations using the
// existing administrative transaction and authentication service.
type Confirmations struct {
	admin *Service
	auth  *auth.Service
	key   []byte
}

// NewConfirmations derives a separate key for operation HMACs.
func NewConfirmations(admin *Service, authentication *auth.Service, jwtSecret string) (*Confirmations, error) {
	key, err := hkdf.Key(sha256.New, []byte(jwtSecret), nil, "gocloudengine/admin/confirmation/request-hmac/v1", sha256.Size)
	if err != nil {
		return nil, errors.New("could not derive administration confirmation key")
	}
	return &Confirmations{admin: admin, auth: authentication, key: key}, nil
}

// Confirmation is returned once after the issuance transaction commits.
type Confirmation struct {
	Token     string    `json:"confirmation"`
	ExpiresAt time.Time `json:"expires_at"`
}

// Reauthenticate verifies credentials and consumes the matched step in the same
// transaction that inserts the confirmation. Argon2 runs before any locks.
func (c *Confirmations) Reauthenticate(ctx context.Context, session httpx.SessionIdentity, password, code string, operation Operation) (Confirmation, error) {
	mac, err := c.requestMAC(operation)
	if err != nil {
		return Confirmation{}, err
	}
	account, err := users.NewPostgresStore(c.admin.db).ByID(ctx, session.UserID)
	if err != nil {
		return Confirmation{}, databaseError(ctx, sessionAccountError(err), "could not load administrator")
	}
	if account.BlockedAt != nil || account.PasswordChangeRequired || account.SecurityVersion != session.SecurityVersion ||
		(account.OTPSecret != "") != session.MFA {
		return Confirmation{}, invalidAdminSession()
	}
	if err := requireAdminFactor(string(account.Role), session.MFA, operation); err != nil {
		return Confirmation{}, err
	}
	if err := c.auth.VerifyAccountPassword(ctx, account, password); err != nil {
		return Confirmation{}, databaseError(ctx, err, "could not verify administrator password")
	}

	var token [confirmationTokenBytes]byte
	if _, err := rand.Read(token[:]); err != nil {
		return Confirmation{}, errors.New("could not generate administration confirmation")
	}
	raw := base64.RawURLEncoding.EncodeToString(token[:])
	hash := sha256.Sum256([]byte(raw))
	var expires time.Time
	err = c.admin.Write(ctx, func(ctx context.Context, q database.Querier) (*AuditEvent, error) {
		store := users.NewPostgresStore(q)
		fresh, err := store.LockByID(ctx, session.UserID)
		if err != nil {
			return nil, sessionAccountError(err)
		}
		if err := checkAdminSession(ctx, q, session, operation); err != nil {
			return nil, err
		}
		if fresh.PasswordHash != account.PasswordHash || fresh.OTPSecret != account.OTPSecret {
			return nil, invalidAdminSession()
		}
		if fresh.OTPSecret != "" {
			step, err := auth.NewTOTP(fresh.OTPSecret).MatchedStep(code)
			if err != nil {
				return nil, apperr.New(http.StatusUnauthorized, "invalid_otp", "invalid otp code")
			}
			if fresh.OTPLastStep != nil && step <= *fresh.OTPLastStep {
				return nil, apperr.New(http.StatusConflict, "totp_already_used", "otp code has already been used")
			}
			if err := store.ConsumeOTP(ctx, fresh.ID, step); err != nil {
				return nil, err
			}
		}
		return nil, q.QueryRowContext(ctx, `INSERT INTO admin_confirmations
			(token_hash, admin_id, family_id, security_version, expires_at, request_hmac)
			VALUES ($1,$2,$3,$4,clock_timestamp() + interval '120 seconds',$5)
			RETURNING expires_at`, hash[:], session.UserID, session.FamilyID, session.SecurityVersion, mac).Scan(&expires)
	})
	if err != nil {
		return Confirmation{}, err
	}
	return Confirmation{Token: raw, ExpiresAt: expires}, nil
}

// Apply verifies the confirmation and runs change inside the administrative
// transaction. The callback uses the validated operation and prepares only
// typed audit changes. Any expensive preparation must precede Apply.
func (c *Confirmations) Apply(ctx context.Context, session httpx.SessionIdentity, token string, operation Operation,
	change func(context.Context, database.Querier, Operation) (AuditEvent, error),
) error {
	if !validConfirmationLength(token) {
		return invalidConfirmation()
	}
	mac, err := c.requestMAC(operation)
	if err != nil {
		return err
	}
	hash := sha256.Sum256([]byte(token))
	repeatedDeletion := false
	err = c.admin.Write(ctx, func(ctx context.Context, q database.Querier) (*AuditEvent, error) {
		foundTarget, err := lockOperationAccounts(ctx, q, session, operation.TargetID())
		if err != nil {
			return nil, err
		}
		if err := checkAdminSession(ctx, q, session, operation); err != nil {
			return nil, err
		}
		if err := consumeConfirmation(ctx, q, session, hash[:], mac); err != nil {
			return nil, err
		}
		if operation.Action() == ActionCreateUser && foundTarget {
			return nil, apperr.Conflict("target account already exists")
		}
		if operation.Action() != ActionCreateUser && !foundTarget {
			return nil, apperr.NotFound("target account not found")
		}
		if operation.Action() != ActionCreateUser {
			var deleting bool
			if err := q.QueryRowContext(ctx, `SELECT deletion_started_at IS NOT NULL FROM users WHERE id=$1`, operation.TargetID()).Scan(&deleting); err != nil {
				return nil, err
			}
			if operation.Action() == ActionDeleteUser && operation.TargetID() == session.UserID {
				return nil, apperr.Conflict("cannot delete your own account")
			}
			if deleting {
				if operation.Action() == ActionDeleteUser {
					repeatedDeletion = true
					return nil, nil
				}
				return nil, apperr.Conflict("account deletion is irreversible")
			}
		}
		event, err := change(ctx, q, operation)
		if err != nil {
			return nil, err
		}
		switch operation.Action() {
		case ActionResetPassword, ActionRevokeSession, ActionRevokeSessions:
			// These events carry only operation and identity metadata.
			event = AuditEvent{}
		}
		if operation.Action() == ActionUpdateUser || operation.Action() == ActionDeleteUser {
			count, err := activeAdminCount(ctx, q)
			if err != nil {
				return nil, err
			}
			if count == 0 {
				return nil, apperr.New(http.StatusConflict, "last_active_admin", "at least one active administrator is required")
			}
		}
		event.Source, event.Action, event.ActorID, event.TargetID = SourceWeb, operation.Action(), &session.UserID, operation.TargetID()
		event.FamilyID = nil
		if familyID := operation.FamilyID(); familyID != uuid.Nil {
			event.FamilyID = &familyID
		}
		return &event, nil
	})
	// A repeat has no new audit event, but its confirmation consumption still
	// commits. Only resolve after this request passed all checks and reached
	// the no-op branch. A replay rejected before that branch stays rejected.
	if err != nil && repeatedDeletion {
		resolve, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if c.admin.confirmRepeatedDeletion(resolve, operation.TargetID(), hash[:]) {
			return nil
		}
	}
	return err
}

func (c *Confirmations) requestMAC(operation Operation) ([]byte, error) {
	raw, err := operation.canonical()
	if err != nil {
		return nil, err
	}
	defer clear(raw)
	mac := hmac.New(sha256.New, c.key)
	_, _ = mac.Write(raw)
	return mac.Sum(nil), nil
}

func lockOperationAccounts(ctx context.Context, q database.Querier, session httpx.SessionIdentity, targetID uuid.UUID) (bool, error) {
	// IN naturally locks a self-edit once. PostgreSQL sorts UUIDs before locking.
	rows, err := q.QueryContext(ctx, `SELECT id FROM users WHERE id IN ($1,$2) ORDER BY id FOR UPDATE`, session.UserID, targetID)
	if err != nil {
		return false, err
	}
	defer func() { _ = rows.Close() }()
	var foundTarget bool
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return false, err
		}
		foundTarget = foundTarget || id == targetID
	}
	return foundTarget, rows.Err()
}

func checkAdminSession(ctx context.Context, q database.Querier, session httpx.SessionIdentity, operation Operation) error {
	role, err := auth.CheckSession(ctx, q, session)
	if errors.Is(err, auth.ErrInvalidToken) {
		return invalidAdminSession()
	}
	if err != nil {
		return err
	}
	return requireAdminFactor(role, session.MFA, operation)
}

func requireAdminFactor(role string, mfa bool, operation Operation) error {
	if role != string(users.RoleAdmin) {
		return apperr.New(http.StatusForbidden, "forbidden", "administrator role required")
	}
	// Only creation of an ordinary user permits a password-only session.
	// An omitted role defaults to user in createConfirmedAccount.
	roleField := operation.Values().Role
	ordinaryCreate := operation.Action() == ActionCreateUser && (!roleField.Present || roleField.Value == users.RoleUser)
	if !mfa && !ordinaryCreate {
		return apperr.New(http.StatusForbidden, "totp_required", "administrator two-factor authentication is required")
	}
	return nil
}

func sessionAccountError(err error) error {
	if apperr.IsNotFound(err) {
		return invalidAdminSession()
	}
	return err
}

func invalidAdminSession() error { return apperr.Unauthorized("invalid or expired access token") }

func invalidConfirmation() error {
	return apperr.New(http.StatusConflict, "invalid_confirmation", "operation confirmation is invalid or expired")
}

func validConfirmationLength(token string) bool {
	return len(token) == base64.RawURLEncoding.EncodedLen(confirmationTokenBytes)
}

func consumeConfirmation(ctx context.Context, q database.Querier, session httpx.SessionIdentity, hash, mac []byte) error {
	// DELETE acquires the row lock with the existing runtime grants. Its result
	// is checked against the database clock after the lock wait. Failed checks
	// abort the enclosing transaction and restore any provisionally deleted row.
	var storedMAC []byte
	var live bool
	err := q.QueryRowContext(ctx, `WITH consumed AS (
		DELETE FROM admin_confirmations
		WHERE token_hash=$1 AND admin_id=$2 AND family_id=$3 AND security_version=$4
		RETURNING request_hmac, expires_at
	) SELECT request_hmac, expires_at > clock_timestamp() FROM consumed`,
		hash, session.UserID, session.FamilyID, session.SecurityVersion).Scan(&storedMAC, &live)
	if errors.Is(err, sql.ErrNoRows) {
		return invalidConfirmation()
	}
	if err != nil {
		return err
	}
	if !hmac.Equal(storedMAC, mac) || !live {
		return invalidConfirmation()
	}
	return nil
}

// PruneExpired removes at most one bounded batch for a future janitor pass.
func (c *Confirmations) PruneExpired(ctx context.Context, batchSize int) (int64, error) {
	result, err := c.admin.db.ExecContext(ctx, `WITH expired AS (
		SELECT token_hash FROM admin_confirmations
		WHERE expires_at <= statement_timestamp()
		ORDER BY expires_at LIMIT $1
	) DELETE FROM admin_confirmations AS confirmations USING expired
	WHERE confirmations.token_hash=expired.token_hash`, min(max(batchSize, 0), 1000))
	if err != nil {
		return 0, databaseError(ctx, err, "could not remove expired confirmations")
	}
	return result.RowsAffected()
}
