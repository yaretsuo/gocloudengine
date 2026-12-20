// Package audit records account and session operations in the caller's transaction.
package audit

import (
	"context"

	"github.com/google/uuid"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/users"
)

// Source identifies the entry point of an account operation.
type Source string

// Sources supported by the audit schema.
const (
	SourceCLI   Source = "cli"
	SourceSetup Source = "setup"
	SourceWeb   Source = "web"
)

// Action identifies the kind of account operation.
type Action string

// Account operation and audit actions.
const (
	ActionCreateUser       Action = "create_user"
	ActionDeleteUser       Action = "delete_user"
	ActionUpdateUser       Action = "update_user"
	ActionResetPassword    Action = "reset_password"
	ActionChangePassword   Action = "change_password"
	ActionRevokeSessions   Action = "revoke_sessions"
	ActionRevokeSession    Action = "revoke_session"
	ActionBootstrapAdmin   Action = "bootstrap_admin"
	ActionPromoteAdmin     Action = "promote_admin"
	ActionRecoverAdminTOTP Action = "recover_admin_totp"
)

// Event contains only the typed account and session fields allowed by admin_audit.
type Event struct {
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

// Record appends an event using the caller's transaction.
func Record(ctx context.Context, q database.Querier, id uuid.UUID, e Event) error {
	_, err := q.ExecContext(ctx, `INSERT INTO admin_audit (
		id,source,actor_id,target_id,action,old_email,new_email,old_role,new_role,
		old_blocked,new_blocked,old_quota_bytes,new_quota_bytes,family_id
	) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14)`,
		id, e.Source, e.ActorID, e.TargetID, e.Action, e.OldEmail, e.NewEmail, e.OldRole, e.NewRole,
		e.OldBlocked, e.NewBlocked, e.OldQuota, e.NewQuota, e.FamilyID)
	return err
}
