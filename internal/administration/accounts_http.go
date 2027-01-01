package administration

import (
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	strictjson "encoding/json/v2"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/httpx"
	"github.com/yaretsuo/gocloudengine/internal/users"
)

const confirmationHeader = "X-Admin-Confirmation"

// AccountRoutes attaches the account API to the authenticated admin router.
func (c *Confirmations) AccountRoutes(r chi.Router, defaultQuota int64) {
	r.Group(func(r chi.Router) {
		r.Use(noStore)
		r.Get("/users", c.listAccountsHTTP)
		r.Post("/users", c.accountWrite(ActionCreateUser, defaultQuota))
		r.Get("/users/{id}", c.readAccountHTTP)
		r.Patch("/users/{id}", c.accountWrite(ActionUpdateUser, defaultQuota))
		r.Delete("/users/{id}", c.accountWrite(ActionDeleteUser, defaultQuota))
		r.Post("/users/{id}/reset-password", c.accountWrite(ActionResetPassword, defaultQuota))
		r.Get("/users/{id}/sessions", c.listSessionsHTTP)
		r.Delete("/users/{id}/sessions", c.accountWrite(ActionRevokeSessions, defaultQuota))
		r.Delete("/users/{id}/sessions/{family_id}", c.accountWrite(ActionRevokeSession, defaultQuota))
	})
}

func (c *Confirmations) listAccountsHTTP(w http.ResponseWriter, r *http.Request) {
	p, filters, err := readAccountPage(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	result, err := c.admin.listAccounts(ctx, p, filters)
	if err != nil {
		httpx.WriteError(w, r, databaseError(ctx, err, "could not list accounts"))
		return
	}
	httpx.JSON(w, http.StatusOK, result)
}

func readAccountPage(r *http.Request) (pageRequest, accountFilters, error) {
	query, p, err := readPageRequest(r)
	if err != nil {
		return p, accountFilters{}, err
	}
	search := strings.TrimSpace(query.Get("q"))
	role := users.Role(query.Get("role"))
	if len(search) > 254 || !utf8.ValidString(search) || strings.ContainsRune(search, 0) ||
		(role != "" && role != users.RoleUser && role != users.RoleAdmin) {
		return p, accountFilters{}, apperr.Validation("invalid user search or role filter")
	}
	var blocked *bool
	if raw := query.Get("blocked"); raw != "" {
		if raw != "true" && raw != "false" {
			return p, accountFilters{}, apperr.Validation("blocked must be true or false")
		}
		value := raw == "true"
		blocked = &value
	}
	return p, accountFilters{search: search, role: role, blocked: blocked}, nil
}

func (c *Confirmations) readAccountHTTP(w http.ResponseWriter, r *http.Request) {
	id, err := parseOperationID(chi.URLParam(r, "id"))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	account, err := readAccount(ctx, c.admin.db, id)
	if err != nil {
		httpx.WriteError(w, r, databaseError(ctx, err, "could not read account"))
		return
	}
	httpx.JSON(w, http.StatusOK, account)
}

func (c *Confirmations) listSessionsHTTP(w http.ResponseWriter, r *http.Request) {
	id, err := parseOperationID(chi.URLParam(r, "id"))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	_, p, err := readPageRequest(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	result, err := c.admin.listSessions(ctx, id, p)
	if err != nil {
		httpx.WriteError(w, r, databaseError(ctx, err, "could not list session families"))
		return
	}
	httpx.JSON(w, http.StatusOK, result)
}

func readPageRequest(r *http.Request) (url.Values, pageRequest, error) {
	query, err := parsePageQuery(r)
	if err != nil {
		return nil, pageRequest{}, err
	}
	p := pageRequest{limit: 50}
	p.limit, err = pageLimit(query)
	if err != nil {
		return nil, pageRequest{}, err
	}
	if query.Has("cursor") {
		p.after, err = parseOperationID(query.Get("cursor"))
		if err != nil {
			return nil, pageRequest{}, apperr.Validation("invalid cursor")
		}
	}
	return query, p, nil
}

func parsePageQuery(r *http.Request) (url.Values, error) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, apperr.Validation("invalid query parameters")
	}
	return query, nil
}

func pageLimit(query url.Values) (int, error) {
	if !query.Has("limit") {
		return 50, nil
	}
	limit, err := strconv.Atoi(query.Get("limit"))
	if err != nil || limit < 1 || limit > maxPageSize {
		return 0, apperr.Validation("limit must be between 1 and 100")
	}
	return limit, nil
}

func noStore(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

func (c *Confirmations) accountWrite(action Action, defaultQuota int64) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		session, ok := httpx.SessionFrom(r.Context())
		if !ok {
			httpx.WriteError(w, r, invalidAdminSession())
			return
		}
		confirmation := r.Header.Values(confirmationHeader)
		if len(confirmation) != 1 || !validConfirmationLength(confirmation[0]) {
			httpx.WriteError(w, r, invalidConfirmation())
			return
		}
		op, err := readWriteOperation(w, r, action)
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}

		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		account, err := c.changeAccount(ctx, session, confirmation[0], op, defaultQuota)
		if err != nil {
			writeAccountError(w, r, err)
			return
		}
		switch action {
		case ActionCreateUser:
			w.Header().Set("Location", "/api/v1/admin/users/"+account.ID.String())
			httpx.JSON(w, http.StatusCreated, account)
		case ActionUpdateUser:
			httpx.JSON(w, http.StatusOK, account)
		default:
			httpx.NoContent(w)
		}
	}
}

func readWriteOperation(w http.ResponseWriter, r *http.Request, action Action) (Operation, error) {
	if action == ActionCreateUser {
		return readCreateOperation(w, r)
	}
	target, err := parseOperationID(chi.URLParam(r, "id"))
	if err != nil {
		return Operation{}, err
	}
	var family uuid.UUID
	if action == ActionRevokeSession {
		family, err = parseOperationID(chi.URLParam(r, "family_id"))
		if err != nil {
			return Operation{}, err
		}
	}
	raw := json.RawMessage("{}")
	if action == ActionUpdateUser || action == ActionResetPassword || r.ContentLength != 0 {
		if err := httpx.DecodeJSON(w, r, &raw, 16<<10); err != nil {
			return Operation{}, databaseError(r.Context(), err, "could not read administrative request")
		}
	}
	defer clear(raw)
	return ParseOperation(action, target, family, raw)
}

func readCreateOperation(w http.ResponseWriter, r *http.Request) (Operation, error) {
	var raw json.RawMessage
	if err := httpx.DecodeJSON(w, r, &raw, 16<<10); err != nil {
		return Operation{}, databaseError(r.Context(), err, "could not read administrative request")
	}
	defer clear(raw)
	var fields map[string]jsontext.Value
	if err := strictjson.Unmarshal(raw, &fields); err != nil {
		return Operation{}, apperr.Validation("invalid administrative operation")
	}
	defer func() {
		for _, field := range fields {
			clear(field)
		}
	}()
	var targetText string
	if err := strictjson.Unmarshal(fields["target_id"], &targetText); err != nil {
		return Operation{}, apperr.Validation("invalid administrative operation identifier")
	}
	target, err := parseOperationID(targetText)
	if err != nil {
		return Operation{}, err
	}
	delete(fields, "target_id")
	values, err := strictjson.Marshal(fields)
	if err != nil {
		return Operation{}, apperr.Validation("invalid administrative operation")
	}
	defer clear(values)
	return ParseOperation(ActionCreateUser, target, uuid.Nil, values)
}

func writeAccountError(w http.ResponseWriter, r *http.Request, err error) {
	var unknown *CommitOutcomeUnknown
	if errors.As(err, &unknown) {
		httpx.JSON(w, http.StatusInternalServerError, map[string]any{
			"error": map[string]string{
				"code":    "commit_outcome_unknown",
				"message": unknown.Error(),
			},
			"operation_id": unknown.OperationID,
		})
		return
	}
	httpx.WriteError(w, r, err)
}
