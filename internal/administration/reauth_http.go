package administration

import (
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	strictjson "encoding/json/v2"
	"net/http"
	"time"

	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/httpx"
)

// ReauthHTTP issues an operation confirmation for the verified admin session.
func (c *Confirmations) ReauthHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	session, ok := httpx.SessionFrom(r.Context())
	if !ok {
		httpx.WriteError(w, r, invalidAdminSession())
		return
	}
	var raw json.RawMessage
	if err := httpx.DecodeJSON(w, r, &raw, 16<<10); err != nil {
		httpx.WriteError(w, r, databaseError(r.Context(), err, "could not read reauthentication request"))
		return
	}
	defer clear(raw)
	var req struct {
		Password  string         `json:"password"`
		TOTPCode  string         `json:"totp_code"`
		Operation jsontext.Value `json:"operation"`
	}
	if err := strictjson.Unmarshal(raw, &req, strictjson.RejectUnknownMembers(true)); err != nil ||
		req.Password == "" || req.TOTPCode == "" {
		httpx.WriteError(w, r, apperr.Validation("invalid reauthentication request"))
		return
	}
	operation, err := parseOperationEnvelope(req.Operation)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	confirmation, err := c.Reauthenticate(ctx, session, req.Password, req.TOTPCode, operation)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.JSON(w, http.StatusOK, confirmation)
}
