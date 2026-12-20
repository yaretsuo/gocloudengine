package administration

import (
	"bytes"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"strconv"

	"github.com/google/uuid"

	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/resource"
	"github.com/yaretsuo/gocloudengine/internal/users"
)

// Operation is a validated request shared by confirmation issuance and use.
type Operation struct {
	action   Action
	targetID uuid.UUID
	familyID uuid.UUID
	values   OperationValues
}

// Action returns the write to apply.
func (o Operation) Action() Action { return o.action }

// TargetID returns the account ID, including the reserved ID for a create.
func (o Operation) TargetID() uuid.UUID { return o.targetID }

// FamilyID returns the target family for a single-family revocation.
func (o Operation) FamilyID() uuid.UUID { return o.familyID }

// Values returns a copy of the validated parameters. It can contain a password.
func (o Operation) Values() OperationValues { return o.values }

// OperationValues contains the allowlisted parameters for administrative writes.
type OperationValues struct {
	Email             operationField[string]     `json:"email"`
	Role              operationField[users.Role] `json:"role"`
	Blocked           operationField[bool]       `json:"blocked"`
	QuotaBytes        operationQuota             `json:"quota_bytes"`
	TemporaryPassword operationField[string]     `json:"temporary_password"`
}

type operationField[T any] struct {
	Present bool
	Value   T
}

func (f *operationField[T]) UnmarshalJSON(raw []byte) error {
	if bytes.Equal(raw, []byte("null")) {
		return errors.New("null field")
	}
	if err := json.Unmarshal(raw, &f.Value); err != nil {
		return err
	}
	f.Present = true
	return nil
}

// An omitted quota has Present=false. A null quota has the persisted
// unlimited value (-1), distinct from a string encoding a zero-byte quota.
type operationQuota struct {
	Present bool
	Value   int64
}

func (q *operationQuota) UnmarshalJSON(raw []byte) error {
	if bytes.Equal(raw, []byte("null")) {
		*q = operationQuota{Present: true, Value: resource.UnlimitedQuota}
		return nil
	}
	var input string
	if err := json.Unmarshal(raw, &input); err != nil {
		return err
	}
	n, err := strconv.ParseInt(input, 10, 64)
	if err != nil || n < 0 || strconv.FormatInt(n, 10) != input {
		return errors.New("invalid decimal quota")
	}
	*q = operationQuota{Present: true, Value: n}
	return nil
}

// ParseOperation validates the identifiers and exact JSON object of values.
// Both the reauth envelope and write handlers use this entry point. Revocation
// supplies an empty object, and only single-family revocation takes a family ID.
func ParseOperation(action Action, targetID, familyID uuid.UUID, rawValues []byte) (Operation, error) {
	var v OperationValues
	if targetID == uuid.Nil || (familyID != uuid.Nil) != (action == ActionRevokeSession) ||
		jsontext.Value(rawValues).Kind() != '{' ||
		json.Unmarshal(rawValues, &v, json.RejectUnknownMembers(true)) != nil {
		return Operation{}, apperr.Validation("invalid administrative operation")
	}
	hasAccountFields := v.Email.Present || v.Role.Present || v.QuotaBytes.Present || v.Blocked.Present
	var allowed bool
	switch action {
	case ActionCreateUser:
		allowed = v.Email.Present && v.TemporaryPassword.Present && !v.Blocked.Present
	case ActionUpdateUser:
		allowed = hasAccountFields && !v.TemporaryPassword.Present
	case ActionResetPassword:
		allowed = !hasAccountFields && v.TemporaryPassword.Present
	case ActionRevokeSessions, ActionRevokeSession, ActionDeleteUser:
		allowed = !hasAccountFields && !v.TemporaryPassword.Present
	}
	if !allowed {
		return Operation{}, apperr.Validation("invalid fields for administrative action")
	}
	if v.Email.Present {
		if _, err := users.NormalizeEmail(v.Email.Value); err != nil {
			return Operation{}, err
		}
	}
	if v.Role.Present && v.Role.Value != users.RoleUser && v.Role.Value != users.RoleAdmin {
		return Operation{}, apperr.Validation("invalid role")
	}
	if v.TemporaryPassword.Present {
		if err := users.ValidatePassword(v.TemporaryPassword.Value); err != nil {
			return Operation{}, err
		}
	}
	return Operation{action: action, targetID: targetID, familyID: familyID, values: v}, nil
}

func (o Operation) canonical() ([]byte, error) {
	if o.action == "" {
		return nil, apperr.Validation("administrative operation is required")
	}
	return json.Marshal(struct {
		Action   Action
		TargetID uuid.UUID
		FamilyID uuid.UUID
		Values   OperationValues
	}{o.action, o.targetID, o.familyID, o.values})
}

func parseOperationEnvelope(raw jsontext.Value) (Operation, error) {
	var envelope struct {
		Action   Action                 `json:"action"`
		TargetID string                 `json:"target_id"`
		FamilyID operationField[string] `json:"family_id"`
		Values   jsontext.Value         `json:"values"`
	}
	if err := json.Unmarshal(raw, &envelope, json.RejectUnknownMembers(true)); err != nil {
		return Operation{}, apperr.Validation("invalid administrative operation")
	}
	target, err := parseOperationID(envelope.TargetID)
	if err != nil {
		return Operation{}, err
	}
	var family uuid.UUID
	if envelope.FamilyID.Present {
		family, err = parseOperationID(envelope.FamilyID.Value)
		if err != nil {
			return Operation{}, err
		}
	}
	return ParseOperation(envelope.Action, target, family, envelope.Values)
}

func parseOperationID(input string) (uuid.UUID, error) {
	id, err := uuid.Parse(input)
	if err != nil || len(input) != 36 || id == uuid.Nil {
		return uuid.Nil, apperr.Validation("invalid administrative operation identifier")
	}
	return id, nil
}
