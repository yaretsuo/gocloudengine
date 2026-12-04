// Package administration coordinates administrative account changes and their audit records.
package administration

import (
	"context"

	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/resource"
	"github.com/yaretsuo/gocloudengine/internal/users"
)

const installationPending = `NOT EXISTS (SELECT FROM gce_deploy.completed) AND NOT EXISTS (SELECT FROM public.users)`

// InstallationPending checks the durable OCI completion marker and accounts.
func InstallationPending(ctx context.Context, db database.Querier) (bool, error) {
	var pending bool
	err := db.QueryRowContext(ctx, `SELECT `+installationPending).Scan(&pending)
	return pending, err
}

// Bootstrap creates the first administrator and records installation completion
// through the existing OCI insert trigger, in the same transaction as the audit.
func (s *Service) Bootstrap(ctx context.Context, email, password string, quota int64, passwords *resource.Pool) error {
	email, err := users.NormalizeEmail(email)
	if err != nil {
		return err
	}
	if err := users.ValidatePassword(password); err != nil {
		return err
	}
	var hash string
	if err := passwords.Do(ctx, func() error {
		var err error
		hash, err = users.HashPassword(password)
		return err
	}); err != nil {
		return err
	}
	return s.Write(ctx, func(ctx context.Context, q database.Querier) (*AuditEvent, error) {
		// Also exclude writers to users outside the administration lock.
		if _, err := q.ExecContext(ctx, `LOCK TABLE public.users IN SHARE ROW EXCLUSIVE MODE`); err != nil {
			return nil, err
		}
		pending, err := InstallationPending(ctx, q)
		if err != nil {
			return nil, err
		}
		if !pending {
			return nil, apperr.NotFound("installation is complete")
		}
		_, event, err := createAccount(ctx, q, email, hash, quota, users.RoleAdmin, false)
		return event, err
	})
}

// CreateUser creates an ordinary account with a temporary password.
func (s *Service) CreateUser(ctx context.Context, email, password string, quota, defaultQuota int64) (users.User, error) {
	email, err := users.NormalizeEmail(email)
	if err != nil {
		return users.User{}, err
	}
	quota, err = users.ResolveCreateQuota(quota, defaultQuota)
	if err != nil {
		return users.User{}, err
	}
	hash, err := hashTemporaryPassword(password)
	if err != nil {
		return users.User{}, err
	}
	var account users.User
	err = s.Write(ctx, func(ctx context.Context, q database.Querier) (*AuditEvent, error) {
		created, event, err := createAccount(ctx, q, email, hash, quota, users.RoleUser, true)
		account = created
		return event, err
	})
	if err != nil {
		return users.User{}, err
	}
	return account, nil
}

func createAccount(ctx context.Context, q database.Querier, email, hash string, quota int64, role users.Role, temporary bool) (users.User, *AuditEvent, error) {
	account, err := users.NewPostgresStore(q).CreateAccount(ctx, email, hash, quota, role, temporary)
	if err != nil {
		return users.User{}, nil, err
	}
	source, action := SourceCLI, ActionCreateUser
	if role == users.RoleAdmin {
		source, action = SourceSetup, ActionBootstrapAdmin
	}
	return account, &AuditEvent{
		Source: source, Action: action, TargetID: account.ID,
		NewEmail: &account.Email, NewRole: &account.Role, NewQuota: &account.QuotaBytes,
	}, nil
}

// ResetPassword installs a temporary password while retaining active TOTP and replay state.
func (s *Service) ResetPassword(ctx context.Context, email, password string) error {
	email, err := users.NormalizeEmail(email)
	if err != nil {
		return err
	}
	hash, err := hashTemporaryPassword(password)
	if err != nil {
		return err
	}
	return s.Write(ctx, func(ctx context.Context, q database.Querier) (*AuditEvent, error) {
		store := users.NewPostgresStore(q)
		account, err := store.LockByEmail(ctx, email)
		if err != nil {
			return nil, err
		}
		if err := store.ResetPasswordByID(ctx, account.ID, hash); err != nil {
			return nil, err
		}
		return &AuditEvent{Source: SourceCLI, Action: ActionResetPassword, TargetID: account.ID}, nil
	})
}

func hashTemporaryPassword(password string) (string, error) {
	if err := users.ValidatePassword(password); err != nil {
		return "", err
	}
	return users.HashPassword(password)
}

// SetQuota applies the A02 quota check and audits the old and new values.
func (s *Service) SetQuota(ctx context.Context, email string, quota int64) error {
	email, err := users.NormalizeEmail(email)
	if err != nil {
		return err
	}
	return s.Write(ctx, func(ctx context.Context, q database.Querier) (*AuditEvent, error) {
		store := users.NewPostgresStore(q)
		account, err := store.LockByEmail(ctx, email)
		if err != nil {
			return nil, err
		}
		if err := store.SetQuotaByID(ctx, account.ID, quota); err != nil {
			return nil, err
		}
		return &AuditEvent{
			Source: SourceCLI, Action: ActionUpdateUser, TargetID: account.ID,
			OldQuota: &account.QuotaBytes, NewQuota: &quota,
		}, nil
	})
}

// PromoteAdmin assigns the first active administrator. The already active
// target is an idempotent success, with no second change or audit event.
func (s *Service) PromoteAdmin(ctx context.Context, email string) error {
	email, err := users.NormalizeEmail(email)
	if err != nil {
		return err
	}
	return s.Write(ctx, func(ctx context.Context, q database.Querier) (*AuditEvent, error) {
		account, err := users.NewPostgresStore(q).LockByEmail(ctx, email)
		if err != nil {
			return nil, err
		}
		if account.BlockedAt != nil {
			return nil, apperr.Conflict("account is blocked")
		}
		if account.Role == users.RoleAdmin {
			return nil, nil
		}
		count, err := activeAdminCount(ctx, q)
		if err != nil {
			return nil, err
		}
		if count != 0 {
			return nil, apperr.Conflict("an active administrator already exists")
		}
		newRole := users.RoleAdmin
		// The role update invokes B4 after taking the user lock.
		if _, err := q.ExecContext(ctx, `UPDATE users SET role=$2 WHERE id=$1`, account.ID, newRole); err != nil {
			return nil, err
		}
		return &AuditEvent{
			Source: SourceCLI, Action: ActionPromoteAdmin, TargetID: account.ID,
			OldRole: &account.Role, NewRole: &newRole,
		}, nil
	})
}

func activeAdminCount(ctx context.Context, q database.Querier) (int, error) {
	var count int
	err := q.QueryRowContext(ctx, `SELECT count(*) FROM (
		SELECT id FROM users WHERE role='admin' AND blocked_at IS NULL LIMIT 2
	) AS active`).Scan(&count)
	return count, err
}

// OperatorStatus reports whether local bootstrap or promotion is needed.
func (s *Service) OperatorStatus(ctx context.Context, oci bool) (string, error) {
	const query = `SELECT EXISTS (SELECT FROM users WHERE role='admin' AND blocked_at IS NULL), `
	pendingExpr := "false"
	if oci {
		pendingExpr = installationPending
	}
	var hasAdmin, pending bool
	err := s.db.QueryRowContext(ctx, query+pendingExpr).Scan(&hasAdmin, &pending)
	if err != nil {
		return "", databaseError(ctx, err, "could not check administrator status")
	}
	if hasAdmin {
		return "An active administrator is configured.", nil
	}
	if pending {
		return "Installation is pending. Use /setup to create the first administrator.", nil
	}
	return "No active administrator. Use app user promote-admin --email EMAIL for an existing unblocked account.", nil
}
