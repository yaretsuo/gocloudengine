package administration

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"

	"github.com/google/uuid"

	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/audit"
	"github.com/yaretsuo/gocloudengine/internal/database"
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

type (
	// Source identifies where the audited operation was initiated.
	Source = audit.Source
	// Action identifies the audited operation.
	Action = audit.Action
	// AuditEvent records the account or session affected by an operation.
	AuditEvent = audit.Event
)

// Sources supported by administrative audit events.
const (
	SourceCLI   = audit.SourceCLI
	SourceSetup = audit.SourceSetup
	SourceWeb   = audit.SourceWeb
)

// Actions recorded in the administrative audit log.
const (
	ActionCreateUser       = audit.ActionCreateUser
	ActionDeleteUser       = audit.ActionDeleteUser
	ActionUpdateUser       = audit.ActionUpdateUser
	ActionResetPassword    = audit.ActionResetPassword
	ActionChangePassword   = audit.ActionChangePassword
	ActionRevokeSessions   = audit.ActionRevokeSessions
	ActionRevokeSession    = audit.ActionRevokeSession
	ActionBootstrapAdmin   = audit.ActionBootstrapAdmin
	ActionPromoteAdmin     = audit.ActionPromoteAdmin
	ActionRecoverAdminTOTP = audit.ActionRecoverAdminTOTP
)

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
		if err := audit.Record(ctx, q, id, *event); err != nil {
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
