package administration

import (
	"context"
	"encoding/base64"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/httpx"
	"github.com/yaretsuo/gocloudengine/internal/users"
)

type auditCursor struct {
	occurredAt time.Time
	id         uuid.UUID
}

func (c auditCursor) encode() string {
	return base64.RawURLEncoding.EncodeToString([]byte(c.occurredAt.UTC().Format(time.RFC3339Nano) + "/" + c.id.String()))
}

func decodeAuditCursor(raw string) (*auditCursor, error) {
	invalid := apperr.Validation("invalid audit cursor")
	if len(raw) > 100 {
		return nil, invalid
	}
	data, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return nil, invalid
	}
	stamp, id, ok := strings.Cut(string(data), "/")
	if !ok {
		return nil, invalid
	}
	t, err := time.Parse(time.RFC3339Nano, stamp)
	if err != nil || t.Nanosecond()%1000 != 0 {
		return nil, invalid
	}
	operation, err := parseOperationID(id)
	if err != nil {
		return nil, invalid
	}
	return &auditCursor{occurredAt: t, id: operation}, nil
}

type auditFilters struct {
	after                *auditCursor
	account, operationID *uuid.UUID
	action               Action
	from, to             *time.Time
	limit                int
}

func auditRequest(r *http.Request) (auditFilters, error) {
	query, err := parsePageQuery(r)
	if err != nil {
		return auditFilters{}, err
	}
	limit, err := pageLimit(query)
	if err != nil {
		return auditFilters{}, err
	}
	f := auditFilters{limit: limit, action: Action(query.Get("action"))}
	if query.Has("action") {
		switch f.action {
		case ActionCreateUser, ActionUpdateUser, ActionDeleteUser, ActionResetPassword, ActionChangePassword, ActionRevokeSessions,
			ActionRevokeSession, ActionBootstrapAdmin, ActionPromoteAdmin, ActionRecoverAdminTOTP,
			"create_api_key", "revoke_api_key", "invalidate_api_key", "invalidate_restored_key":
		default:
			return f, apperr.Validation("invalid audit action")
		}
	}
	for _, field := range []struct {
		name        string
		destination **uuid.UUID
	}{{"account_id", &f.account}, {"operation_id", &f.operationID}} {
		name := field.name
		if query.Has(name) {
			id, err := parseOperationID(query.Get(name))
			if err != nil {
				return f, apperr.Validation("invalid " + name)
			}
			*field.destination = &id
		}
	}
	for _, field := range []struct {
		name        string
		destination **time.Time
	}{{"from", &f.from}, {"to", &f.to}} {
		name := field.name
		if query.Has(name) {
			stamp, err := time.Parse(time.RFC3339Nano, query.Get(name))
			if err != nil {
				return f, apperr.Validation(name + " must be an RFC3339 timestamp")
			}
			*field.destination = &stamp
		}
	}
	if f.from != nil && f.to != nil && !f.from.Before(*f.to) {
		return f, apperr.Validation("from must be earlier than to")
	}
	if query.Has("cursor") {
		f.after, err = decodeAuditCursor(query.Get("cursor"))
	}
	return f, err
}

// PostgreSQL timestamps are discrete microseconds. Both the inclusive start
// and exclusive end use ceiling so higher-precision filters keep their meaning.
func auditBoundary(t time.Time) time.Time {
	u := t.Truncate(time.Microsecond)
	if t.After(u) {
		u = u.Add(time.Microsecond)
	}
	return u
}

type auditChanges struct {
	OldEmail   *string     `json:"old_email,omitempty"`
	NewEmail   *string     `json:"new_email,omitempty"`
	OldRole    *users.Role `json:"old_role,omitempty"`
	NewRole    *users.Role `json:"new_role,omitempty"`
	OldBlocked *bool       `json:"old_blocked,omitempty"`
	NewBlocked *bool       `json:"new_blocked,omitempty"`
	OldQuota   *quotaJSON  `json:"old_quota_bytes,omitempty"`
	NewQuota   *quotaJSON  `json:"new_quota_bytes,omitempty"`
}

type auditView struct {
	APIKeyID          *uuid.UUID    `json:"api_key_id,omitempty"`
	APIKeyPermissions *int          `json:"api_key_permissions,omitempty"`
	OperationID       uuid.UUID     `json:"operation_id"`
	OccurredAt        time.Time     `json:"occurred_at"`
	Source            Source        `json:"source"`
	Action            Action        `json:"action"`
	ActorID           *uuid.UUID    `json:"actor_id"`
	TargetID          uuid.UUID     `json:"target_id"`
	FamilyID          *uuid.UUID    `json:"family_id,omitempty"`
	Changes           *auditChanges `json:"changes,omitempty"`
}

type auditPage struct {
	Items      []auditView `json:"items"`
	NextCursor *string     `json:"next_cursor"`
}

func (s *Service) auditHTTP(w http.ResponseWriter, r *http.Request) {
	f, err := auditRequest(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	result, err := s.listAudit(ctx, f)
	if err != nil {
		httpx.WriteError(w, r, databaseError(ctx, err, "could not read administrative audit"))
		return
	}
	httpx.JSON(w, http.StatusOK, result)
}

func (s *Service) listAudit(ctx context.Context, f auditFilters) (auditPage, error) {
	// Keep the predicates indexable even when PostgreSQL reuses a generic
	// plan. Every caller-supplied value goes through a bind parameter.
	const selectAudit = `SELECT id,occurred_at,source,action,actor_id,target_id,family_id,api_key_id,api_key_permissions,
		old_email,new_email,old_role,new_role,old_blocked,new_blocked,old_quota_bytes,new_quota_bytes
		FROM admin_audit WHERE true`
	clauses := make([]string, 0, 8)
	clauses = append(clauses, selectAudit)
	args := make([]any, 1, 8)
	args[0] = f.limit + 1
	bind := func(value any) string {
		args = append(args, value)
		return "$" + strconv.Itoa(len(args))
	}
	if f.operationID != nil {
		clauses = append(clauses, "AND id="+bind(*f.operationID))
	}
	if f.action != "" {
		clauses = append(clauses, "AND action="+bind(f.action))
	}
	if f.account != nil {
		id := bind(*f.account)
		clauses = append(clauses, "AND (actor_id="+id+" OR target_id="+id+")")
	}
	if f.from != nil {
		clauses = append(clauses, "AND occurred_at >= "+bind(auditBoundary(*f.from)))
	}
	if f.to != nil {
		clauses = append(clauses, "AND occurred_at < "+bind(auditBoundary(*f.to)))
	}
	if f.after != nil {
		clauses = append(clauses, "AND (occurred_at,id) < ("+bind(f.after.occurredAt)+","+bind(f.after.id)+")")
	}
	clauses = append(clauses, "ORDER BY occurred_at DESC,id DESC LIMIT $1")
	rows, err := s.db.QueryContext(ctx, strings.Join(clauses, " "), args...)
	if err != nil {
		return auditPage{}, err
	}
	defer func() { _ = rows.Close() }()
	p := auditPage{Items: make([]auditView, 0, f.limit)}
	for rows.Next() {
		if len(p.Items) == f.limit {
			last := p.Items[f.limit-1]
			cursor := (auditCursor{occurredAt: last.OccurredAt, id: last.OperationID}).encode()
			p.NextCursor = &cursor
			break
		}
		var e auditView
		var c auditChanges
		if err := rows.Scan(&e.OperationID, &e.OccurredAt, &e.Source, &e.Action, &e.ActorID, &e.TargetID, &e.FamilyID, &e.APIKeyID, &e.APIKeyPermissions,
			&c.OldEmail, &c.NewEmail, &c.OldRole, &c.NewRole, &c.OldBlocked, &c.NewBlocked, &c.OldQuota, &c.NewQuota); err != nil {
			return auditPage{}, err
		}
		e.OccurredAt = e.OccurredAt.UTC()
		switch e.Action {
		case ActionCreateUser, ActionBootstrapAdmin:
			e.Changes = &auditChanges{NewEmail: c.NewEmail, NewRole: c.NewRole, NewQuota: c.NewQuota}
		case ActionUpdateUser, ActionDeleteUser:
			e.Changes = &c
		case ActionPromoteAdmin:
			e.Changes = &auditChanges{OldRole: c.OldRole, NewRole: c.NewRole}
		}
		p.Items = append(p.Items, e)
	}
	return p, rows.Err()
}

// PruneAudit delegates deletion and the cutoff to the narrow RC3.1 function.
func (c *Confirmations) PruneAudit(ctx context.Context, retention time.Duration, batchSize int) (int64, error) {
	var removed int64
	err := c.admin.db.QueryRowContext(ctx, `SELECT prune_admin_audit($1,$2)`,
		retention.Microseconds(), min(max(batchSize, 0), 1000)).Scan(&removed)
	return removed, err
}
