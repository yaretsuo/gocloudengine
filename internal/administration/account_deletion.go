package administration

import (
	"context"

	"github.com/google/uuid"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/users"
)

// admitAccountDeletion runs after confirmation, administrator and target locks.
// The security-change trigger revokes all refresh families in the same commit.
func admitAccountDeletion(ctx context.Context, q database.Querier, op Operation) (AuditEvent, error) {
	before, err := readAccount(ctx, q, op.TargetID())
	if err != nil {
		return AuditEvent{}, err
	}
	_, err = q.ExecContext(ctx, `UPDATE users SET deletion_started_at=clock_timestamp(), deletion_next_at=clock_timestamp(),
        blocked_at=COALESCE(blocked_at,clock_timestamp()), role='user', password_hash='!deleted',
        password_change_required=false, otp_secret=NULL, otp_secret_pending=NULL, otp_pending_until=NULL,
        otp_last_step=NULL, security_version=security_version+1 WHERE id=$1`, op.TargetID())
	if err != nil {
		return AuditEvent{}, err
	}
	if _, err := q.ExecContext(ctx, `DELETE FROM admin_confirmations WHERE admin_id=$1`, op.TargetID()); err != nil {
		return AuditEvent{}, err
	}
	oldBlocked, blocked, role := before.BlockedAt != nil, true, users.RoleUser
	return AuditEvent{OldEmail: before.Email, OldRole: &before.Role, NewRole: &role, OldBlocked: &oldBlocked, NewBlocked: &blocked}, nil
}

func (s *Service) confirmDeletion(ctx context.Context, owner, operation uuid.UUID) bool {
	var confirmed bool
	err := s.Write(ctx, func(ctx context.Context, q database.Querier) (*AuditEvent, error) {
		err := q.QueryRowContext(ctx, `SELECT NOT pg_is_in_recovery() AND EXISTS (
            SELECT 1 FROM users u JOIN admin_audit a ON a.target_id=u.id
            WHERE u.id=$1 AND u.deletion_started_at IS NOT NULL AND a.id=$2 AND a.action='delete_user')`, owner, operation).Scan(&confirmed)
		return nil, err
	})
	return err == nil && confirmed
}

// A repeat has already reached its desired account state. After the same
// advisory lock, confirm that its validated one-use credential is unavailable
// on primary. A rolled-back consumption with a surviving token is unresolved.
func (s *Service) confirmRepeatedDeletion(ctx context.Context, owner uuid.UUID, hash []byte) bool {
	var confirmed bool
	err := s.Write(ctx, func(ctx context.Context, q database.Querier) (*AuditEvent, error) {
		err := q.QueryRowContext(ctx, `SELECT NOT pg_is_in_recovery()
            AND EXISTS (SELECT 1 FROM users WHERE id=$1 AND deletion_started_at IS NOT NULL)
            AND NOT EXISTS (SELECT 1 FROM admin_confirmations WHERE token_hash=$2)`, owner, hash).Scan(&confirmed)
		return nil, err
	})
	return err == nil && confirmed
}
