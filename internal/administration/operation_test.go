package administration

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json/jsontext"
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestOperationCanonicalization(t *testing.T) {
	target := uuid.New()
	family := uuid.New()
	c, err := NewConfirmations(nil, nil, "fixture-root-key")
	require.NoError(t, err)

	parse := func(action Action, target, family uuid.UUID, values string) Operation {
		op, err := ParseOperation(action, target, family, []byte(values))
		require.NoError(t, err)
		return op
	}
	mac := func(op Operation) []byte {
		digest, err := c.requestMAC(op)
		require.NoError(t, err)
		return digest
	}

	original := parse(ActionUpdateUser, target, uuid.Nil,
		`{"email":"new@example.com","role":"admin","quota_bytes":"0","blocked":false}`)
	envelope := fmt.Sprintf(`{"values":{"blocked":false,"quota_bytes":"0","role":"admin","email":"new@ex\u0061mple.com"},
		"target_id":%q,"action":"update_user"}`, strings.ToUpper(target.String()))
	equivalent, err := parseOperationEnvelope(jsontext.Value(envelope))
	require.NoError(t, err)
	require.Equal(t, mac(original), mac(equivalent))

	substitutions := []Operation{
		parse(ActionUpdateUser, uuid.New(), uuid.Nil, `{"email":"new@example.com","role":"admin","quota_bytes":"0","blocked":false}`),
		parse(ActionUpdateUser, target, uuid.Nil, `{"email":"changed@example.com","role":"admin","quota_bytes":"0","blocked":false}`),
		parse(ActionUpdateUser, target, uuid.Nil, `{"email":"NEW@example.com","role":"admin","quota_bytes":"0","blocked":false}`),
		parse(ActionUpdateUser, target, uuid.Nil, `{"email":"new@example.com","role":"user","quota_bytes":"0","blocked":false}`),
		parse(ActionUpdateUser, target, uuid.Nil, `{"email":"new@example.com","role":"admin","quota_bytes":"0","blocked":true}`),
		parse(ActionUpdateUser, target, uuid.Nil, `{"email":"new@example.com","role":"admin","quota_bytes":"1","blocked":false}`),
		parse(ActionUpdateUser, target, uuid.Nil, `{"email":"new@example.com","role":"admin","quota_bytes":"0"}`),
	}
	for i, op := range substitutions {
		require.NotEqual(t, mac(original), mac(op), "substitution %d", i)
	}

	omitted := parse(ActionUpdateUser, target, uuid.Nil, `{"blocked":false}`)
	unlimited := parse(ActionUpdateUser, target, uuid.Nil, `{"blocked":false,"quota_bytes":null}`)
	zero := parse(ActionUpdateUser, target, uuid.Nil, `{"blocked":false,"quota_bytes":"0"}`)
	require.False(t, omitted.Values().QuotaBytes.Present)
	require.EqualValues(t, -1, unlimited.Values().QuotaBytes.Value)
	require.Zero(t, zero.Values().QuotaBytes.Value)
	require.NotEqual(t, mac(omitted), mac(unlimited))
	require.NotEqual(t, mac(omitted), mac(zero))
	require.NotEqual(t, mac(unlimited), mac(zero))
	maximum := parse(ActionUpdateUser, target, uuid.Nil, `{"quota_bytes":"9223372036854775807"}`)
	require.EqualValues(t, int64(9223372036854775807), maximum.Values().QuotaBytes.Value)

	revoke := parse(ActionRevokeSession, target, family, `{}`)
	require.NotEqual(t, mac(revoke), mac(parse(ActionRevokeSession, target, uuid.New(), `{}`)))
	require.NotEqual(t, mac(revoke), mac(parse(ActionRevokeSessions, target, uuid.Nil, `{}`)))

	for _, action := range []Action{ActionCreateUser, ActionResetPassword} {
		a := parse(action, target, uuid.Nil, `{"temporary_password":"temporary password"`+createEmail(action)+`}`)
		b := parse(action, target, uuid.Nil, `{"temporary_password":"Temporary password"`+createEmail(action)+`}`)
		require.NotEqual(t, mac(a), mac(b))
	}

	raw, err := original.canonical()
	require.NoError(t, err)
	jwtMAC := hmac.New(sha256.New, []byte("fixture-root-key"))
	_, err = jwtMAC.Write(raw)
	require.NoError(t, err)
	require.False(t, hmac.Equal(mac(original), jwtMAC.Sum(nil)))
}

func createEmail(action Action) string {
	if action == ActionCreateUser {
		return `,"email":"new@example.com"`
	}
	return ""
}

func TestOperationRejectsAmbiguousValues(t *testing.T) {
	target := uuid.New()
	invalid := []string{
		`{}`,
		`null`,
		`[]`,
		`{"quota_bytes":"0"} {}`,
		`{"quota_bytes":"0","extra":false}`,
		`{"Quota_Bytes":"0"}`,
		`{"quota_bytes":"0","quota_bytes":"1"}`,
		`{"quota_bytes":"0","quota_\u0062ytes":"1"}`,
		`{"quota_bytes":0}`,
		`{"quota_bytes":"00"}`,
		`{"quota_bytes":"+0"}`,
		`{"quota_bytes":"-1"}`,
		`{"quota_bytes":"9223372036854775808"}`,
		`{"blocked":null}`,
		`{"blocked":"false"}`,
		`{"role":null}`,
		`{"role":"owner"}`,
		`{"email":null}`,
		`{"email":"x\uD800@example.com"}`,
		"{\"email\":\"x\xff@example.com\"}",
		`{"temporary_password":"not for update"}`,
	}
	for _, values := range invalid {
		_, err := ParseOperation(ActionUpdateUser, target, uuid.Nil, []byte(values))
		require.Error(t, err, "%q", values)
	}
	for _, envelope := range []string{
		`{"action":"update_user","action":"update_user","target_id":%q,"values":{"blocked":false}}`,
		`{"action":"update_user","target_id":%q,"family_id":null,"values":{"blocked":false}}`,
		`{"action":"update_user","target_id":%q,"values":{"blocked":false},"quota_bytes":"0"}`,
		`{"action":"revoke_session","target_id":%q,"values":{}}`,
		`{"action":"revoke_sessions","target_id":%q,"values":{"blocked":true}}`,
		`{"action":"reset_password","target_id":%q,"values":{"temporary_password":null}}`,
		`{"action":"create_user","target_id":%q,"values":{"temporary_password":"temporary password"}}`,
		`{"action":"promote_admin","target_id":%q,"values":{}}`,
	} {
		_, err := parseOperationEnvelope(jsontext.Value(fmt.Sprintf(envelope, target.String())))
		require.Error(t, err, "%s", envelope)
	}
}
