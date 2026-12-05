package administration

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"

	"github.com/google/uuid"

	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/users"
)

// Service uses the caller's existing database pool for administrative operations.
type Service struct {
	db *sql.DB
	tx *database.SQLTransactor
}

// New binds administrative reads and writes to the supplied database.
func New(db *sql.DB) *Service {
	return &Service{db: db, tx: database.NewTransactor(db)}
}

// Source identifies the entry point of an administrative operation.
type Source string

// Sources supported by the administration schema.
const (
	SourceCLI   Source = "cli"
	SourceSetup Source = "setup"
	SourceWeb   Source = "web"
)

// Action identifies the kind of administrative operation.
type Action string

// Administrative operation and audit actions.
const (
	ActionCreateUser       Action = "create_user"
	ActionUpdateUser       Action = "update_user"
	ActionResetPassword    Action = "reset_password"
	ActionRevokeSessions   Action = "revoke_sessions"
	ActionRevokeSession    Action = "revoke_session"
	ActionBootstrapAdmin   Action = "bootstrap_admin"
	ActionPromoteAdmin     Action = "promote_admin"
	ActionRecoverAdminTOTP Action = "recover_admin_totp"
)

// AuditEvent contains only the typed account and session fields allowed by admin_audit.
type AuditEvent struct {
	Source                 Source
	Action                 Action
	ActorID                *uuid.UUID
	TargetID               uuid.UUID
	OldEmail, NewEmail     *string
	OldRole, NewRole       *users.Role
	OldBlocked, NewBlocked *bool
	OldQuota, NewQuota     *int64
	FamilyID               *uuid.UUID
}

// CommitOutcomeUnknown gives the operator an audit ID to look up on the primary.
type CommitOutcomeUnknown struct {
	OperationID uuid.UUID
}

func (e *CommitOutcomeUnknown) Error() string {
	return fmt.Sprintf("commit outcome unknown for operation %s. Check admin_audit and account state before retrying.", e.OperationID)
}

// Write acquires the common administration lock before any table or row locks.
// Callbacks lock users in UUID order for multi-account writes, before any B4
// refresh or A02 admission locks. A nil audit is reserved for no-ops and
// confirmation issuance, which do not apply an administrative operation.
func (s *Service) Write(ctx context.Context, change func(context.Context, database.Querier) (*AuditEvent, error)) error {
	var operationID uuid.UUID
	err := s.tx.WithTxOptions(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted}, func(ctx context.Context, q database.Querier) error {
		// Dedicated two-key namespace, separate from migrations, deployment grants and A02.
		if _, err := q.ExecContext(ctx, `SELECT pg_advisory_xact_lock(1717367941, 2)`); err != nil {
			return databaseError(ctx, err, "could not lock administrative writes")
		}
		event, err := change(ctx, q)
		if err != nil || event == nil {
			return err
		}
		id := uuid.New()
		if err := recordAudit(ctx, q, id, *event); err != nil {
			return databaseError(ctx, err, "could not record administrative audit")
		}
		operationID = id
		return nil
	})
	if err != nil {
		if operationID != uuid.Nil {
			return &CommitOutcomeUnknown{OperationID: operationID}
		}
		return databaseError(ctx, err, "administrative write failed")
	}
	return nil
}

func recordAudit(ctx context.Context, q database.Querier, id uuid.UUID, e AuditEvent) error {
	_, err := q.ExecContext(ctx, `INSERT INTO admin_audit (
		id,source,actor_id,target_id,action,old_email,new_email,old_role,new_role,
		old_blocked,new_blocked,old_quota_bytes,new_quota_bytes,family_id
	) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14)`,
		id, e.Source, e.ActorID, e.TargetID, e.Action, e.OldEmail, e.NewEmail, e.OldRole, e.NewRole,
		e.OldBlocked, e.NewBlocked, e.OldQuota, e.NewQuota, e.FamilyID)
	return err
}

func databaseError(ctx context.Context, err error, message string) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return context.DeadlineExceeded
	}
	if errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	var appErr *apperr.Error
	if errors.As(err, &appErr) {
		return apperr.New(appErr.Status, appErr.Code, appErr.Message)
	}
	// PostgreSQL diagnostics can contain row contents or bound credential data.
	return apperr.New(http.StatusInternalServerError, "internal_error", message)
}
