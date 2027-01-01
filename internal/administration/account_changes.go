package administration

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/auth"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/httpx"
	"github.com/yaretsuo/gocloudengine/internal/users"
)

func (c *Confirmations) changeAccount(ctx context.Context, session httpx.SessionIdentity, token string, op Operation, defaultQuota int64) (accountView, error) {
	var hash string
	if password := op.Values().TemporaryPassword; password.Present {
		var err error
		hash, err = c.auth.HashPassword(ctx, password.Value)
		if err != nil {
			return accountView{}, databaseError(ctx, err, "could not prepare temporary password")
		}
	}

	var account accountView
	err := c.Apply(ctx, session, token, op, func(ctx context.Context, q database.Querier, op Operation) (AuditEvent, error) {
		var event AuditEvent
		var err error
		switch op.Action() {
		case ActionCreateUser:
			account, event, err = createConfirmedAccount(ctx, q, op, hash, defaultQuota)
		case ActionUpdateUser:
			account, event, err = updateConfirmedAccount(ctx, q, op)
		case ActionDeleteUser:
			event, err = admitAccountDeletion(ctx, q, op)
		case ActionResetPassword:
			err = users.NewPostgresStore(q).ResetPasswordByID(ctx, op.TargetID(), hash)
		case ActionRevokeSessions:
			// A version bump invokes the B4 trigger, including pending TOTP cleanup.
			_, err = q.ExecContext(ctx, `UPDATE users SET security_version=security_version+1 WHERE id=$1`, op.TargetID())
		case ActionRevokeSession:
			var count int64
			count, err = auth.NewPostgresTokenStore(q).RevokeFamilyForUser(ctx, op.TargetID(), op.FamilyID(), time.Now())
			if err == nil && count == 0 {
				err = apperr.NotFound("session family not found")
			}
		}
		return event, err
	})
	if err != nil {
		var unknown *CommitOutcomeUnknown
		if op.Action() == ActionDeleteUser && errors.As(err, &unknown) {
			// Resolve on a new primary transaction after the administrative lock.
			resolve, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			if c.admin.confirmDeletion(resolve, op.TargetID(), unknown.OperationID) {
				return account, nil
			}
		}
		return accountView{}, err
	}
	return account, nil
}

func createConfirmedAccount(ctx context.Context, q database.Querier, op Operation, hash string, defaultQuota int64) (accountView, AuditEvent, error) {
	v := op.Values()
	email, err := users.NormalizeEmail(v.Email.Value)
	if err != nil {
		return accountView{}, AuditEvent{}, err
	}
	role := users.RoleUser
	if v.Role.Present {
		role = v.Role.Value
	}
	quota := v.QuotaBytes.Value
	if !v.QuotaBytes.Present {
		quota, err = users.ResolveCreateQuota(0, defaultQuota)
		if err != nil {
			return accountView{}, AuditEvent{}, err
		}
	}
	u, err := users.NewPostgresStore(q).CreateAccountWithID(ctx, op.TargetID(), email, hash, quota, role, true)
	if err != nil {
		return accountView{}, AuditEvent{}, err
	}
	account := accountView{
		ID: u.ID, Email: &u.Email, Role: u.Role, QuotaBytes: quotaJSON(u.QuotaBytes),
		CreatedAt: u.CreatedAt, PasswordChangeRequired: u.PasswordChangeRequired,
	}
	event := AuditEvent{NewEmail: &u.Email, NewRole: &u.Role, NewQuota: &u.QuotaBytes}
	return account, event, nil
}

func updateConfirmedAccount(ctx context.Context, q database.Querier, op Operation) (accountView, AuditEvent, error) {
	id := op.TargetID()
	before, err := readAccount(ctx, q, id)
	if err != nil {
		return accountView{}, AuditEvent{}, err
	}
	after := before
	v := op.Values()
	if v.Email.Present {
		email, err := users.NormalizeEmail(v.Email.Value)
		if err != nil {
			return accountView{}, AuditEvent{}, err
		}
		after.Email = &email
	}
	if v.Role.Present {
		after.Role = v.Role.Value
	}
	wasBlocked := before.BlockedAt != nil
	blocked := wasBlocked
	if v.Blocked.Present {
		blocked = v.Blocked.Value
	}
	var event AuditEvent
	if *before.Email != *after.Email {
		event.OldEmail, event.NewEmail = before.Email, after.Email
	}
	if before.Role != after.Role {
		event.OldRole, event.NewRole = &before.Role, &after.Role
	}
	if wasBlocked != blocked {
		event.OldBlocked, event.NewBlocked = &wasBlocked, &blocked
	}
	if event.NewEmail != nil || event.NewRole != nil || event.NewBlocked != nil {
		err := q.QueryRowContext(ctx, `UPDATE users SET email=$2, role=$3,
			blocked_at=CASE WHEN $4 THEN COALESCE(blocked_at,clock_timestamp()) END
			WHERE id=$1 RETURNING blocked_at`, id, after.Email, after.Role, blocked).Scan(&after.BlockedAt)
		if err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "users_email_key" {
				return accountView{}, AuditEvent{}, apperr.Conflict("email already registered")
			}
			return accountView{}, AuditEvent{}, err
		}
	}
	if v.QuotaBytes.Present {
		quota := v.QuotaBytes.Value
		if err := users.NewPostgresStore(q).SetQuotaByID(ctx, id, quota); err != nil {
			return accountView{}, AuditEvent{}, err
		}
		if old := int64(before.QuotaBytes); old != quota {
			event.OldQuota, event.NewQuota = &old, &quota
		}
		after.QuotaBytes = quotaJSON(quota)
	}
	return after, event, nil
}
