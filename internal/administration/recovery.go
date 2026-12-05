package administration

import (
	"context"
	"time"

	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/auth"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/users"
)

const recoveryDBTimeout = 30 * time.Second

// RecoveryTerminal is the local operator's terminal. Secret inputs are read
// with echo disabled and the new key is shown on the same terminal.
type RecoveryTerminal interface {
	ReadSecret(context.Context, string) (string, error)
	ShowTOTPSecret(string) error
}

// RecoverAdminTOTP verifies the operator's proof before entering the write
// transaction. It then rechecks the account under the shared lock and row lock.
func (s *Service) RecoverAdminTOTP(ctx context.Context, email string, terminal RecoveryTerminal) error {
	email, err := users.NormalizeEmail(email)
	if err != nil {
		return err
	}
	account, err := s.recoveryAccount(ctx, email)
	if err != nil {
		return err
	}
	password, err := terminal.ReadSecret(ctx, "Current administrator password: ")
	if err != nil {
		return err
	}
	verified, err := users.VerifyPasswordWithReclaim(account.PasswordHash, password)
	if err != nil || !verified {
		return apperr.Unauthorized("invalid administrator password")
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	key, err := auth.GenerateTOTPKey(account.Email)
	if err != nil {
		return err
	}
	secret := key.Secret()
	if err := terminal.ShowTOTPSecret(secret); err != nil {
		return err
	}
	code, err := terminal.ReadSecret(ctx, "Code from the new authenticator: ")
	if err != nil {
		return err
	}
	step, err := auth.NewTOTP(secret).MatchedStep(code)
	if err != nil {
		return auth.ErrInvalidTOTP
	}

	ctx, cancel := context.WithTimeout(ctx, recoveryDBTimeout)
	defer cancel()
	return s.Write(ctx, func(ctx context.Context, q database.Querier) (*AuditEvent, error) {
		store := users.NewPostgresStore(q)
		fresh, err := store.LockByID(ctx, account.ID)
		if err != nil {
			return nil, err
		}
		if err := requireSoleAdmin(ctx, q, fresh); err != nil {
			return nil, err
		}
		if !sameSecurityState(account, fresh) {
			return nil, apperr.Conflict("administrator security state changed during recovery")
		}
		if err := store.ReplaceOTP(ctx, fresh.ID, secret, step); err != nil {
			return nil, err
		}
		return &AuditEvent{Source: SourceCLI, Action: ActionRecoverAdminTOTP, TargetID: fresh.ID}, nil
	})
}

func (s *Service) recoveryAccount(ctx context.Context, email string) (users.User, error) {
	ctx, cancel := context.WithTimeout(ctx, recoveryDBTimeout)
	defer cancel()
	account, err := users.NewPostgresStore(s.db).ByEmail(ctx, email)
	if err == nil {
		err = requireSoleAdmin(ctx, s.db, account)
	}
	if err != nil {
		return users.User{}, databaseError(ctx, err, "could not check administrator eligibility")
	}
	return account, nil
}

func requireSoleAdmin(ctx context.Context, q database.Querier, account users.User) error {
	if account.Role != users.RoleAdmin || account.BlockedAt != nil {
		return apperr.Conflict("recovery requires an active administrator")
	}
	count, err := activeAdminCount(ctx, q)
	if err != nil {
		return err
	}
	if count != 1 {
		return apperr.Conflict("recovery requires the only active administrator")
	}
	return nil
}

func sameSecurityState(previous, current users.User) bool {
	return previous.SecurityVersion == current.SecurityVersion &&
		previous.Email == current.Email &&
		previous.PasswordHash == current.PasswordHash &&
		previous.PasswordChangeRequired == current.PasswordChangeRequired &&
		previous.OTPSecret == current.OTPSecret &&
		previous.OTPSecretPending == current.OTPSecretPending &&
		sameOptional(previous.OTPLastStep, current.OTPLastStep) &&
		sameOptional(previous.OTPPendingUntil, current.OTPPendingUntil)
}

func sameOptional[T comparable](a, b *T) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}
