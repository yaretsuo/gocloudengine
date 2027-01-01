// Package apikey authenticates personal credentials independently of sessions.
package apikey

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/database"
)

// Mask represents the independent permissions of a personal API key.
type Mask int16

// The bit values are persisted in credentials and audit records.
const (
	Upload Mask = 1 << iota
	Read
	Write
	Delete
)

// Prefix identifies the current wire format of a personal API key.
const Prefix = "gce_pat_v1_"

var names = [...]string{"upload", "read", "write", "delete"}

// ParsePermissions accepts a nonempty list of distinct permission names.
func ParsePermissions(values []string) (Mask, error) {
	var mask Mask
	for _, value := range values {
		var flag Mask
		for i, name := range names {
			if name == value {
				flag = 1 << i
			}
		}
		if flag == 0 || mask&flag != 0 {
			return 0, apperr.Validation("invalid or duplicate permission")
		}
		mask |= flag
	}
	if mask == 0 {
		return 0, apperr.Validation("select at least one permission")
	}
	return mask, nil
}

// Names returns the granted permissions in their canonical order.
func (m Mask) Names() []string {
	var result []string
	for i, name := range names {
		if m&(1<<i) != 0 {
			result = append(result, name)
		}
	}
	return result
}

// Allows requires every requested bit and rejects an empty requirement.
func (m Mask) Allows(required Mask) bool { return required != 0 && m&required == required }

// Generate returns a public ID, a one-time credential and its storage digest.
func Generate() (uuid.UUID, string, []byte) {
	id := uuid.New()
	var secret [32]byte
	rand.Read(secret[:])
	raw := Prefix + hex.EncodeToString(id[:]) + "." + base64.RawURLEncoding.EncodeToString(secret[:])
	return id, raw, digest(raw)
}
func digest(raw string) []byte {
	hash := sha256.Sum256([]byte("gocloudengine:personal-api-key:v1\x00" + raw))
	return hash[:]
}
func parse(raw string) (uuid.UUID, bool) {
	s, ok := strings.CutPrefix(raw, Prefix)
	if !ok || len(s) != 76 || s[32] != '.' || s[:32] != strings.ToLower(s[:32]) {
		return uuid.Nil, false
	}
	id, err := uuid.Parse(s[:32])
	if err != nil || id == uuid.Nil {
		return uuid.Nil, false
	}
	decoded, err := base64.RawURLEncoding.Strict().DecodeString(s[33:])
	return id, err == nil && len(decoded) == 32
}

// Identity describes an authenticated key without retaining its secret.
type Identity struct {
	ID, Owner   uuid.UUID
	Permissions Mask
	ExpiresAt   time.Time
}
type contextKey struct{}

// With binds a verified key to the request context.
func With(ctx context.Context, p Identity) context.Context {
	return context.WithValue(ctx, contextKey{}, p)
}

// From returns the authenticated personal key, if present.
func From(ctx context.Context) (Identity, bool) {
	p, ok := ctx.Value(contextKey{}).(Identity)
	return p, ok
}

// ID returns the key ID for journal attribution or nil for session requests.
func ID(ctx context.Context) *uuid.UUID {
	if p, ok := From(ctx); ok {
		return &p.ID
	}
	return nil
}

// Denied reports an operation outside the key's allowed permissions.
func Denied() error { return apperr.New(403, "insufficient_permissions", "API key permission denied") }
func unavailable() error {
	return apperr.New(503, "key_unavailable", "API key verification unavailable")
}
func invalid() error { return apperr.Unauthorized("invalid or expired API key") }

const active = ` FROM personal_api_keys k JOIN users u ON u.id=k.owner_id
 WHERE k.id=$1 AND NOT pg_is_in_recovery() AND k.revoked_at IS NULL AND k.expires_at>clock_timestamp()
 AND u.blocked_at IS NULL AND u.deletion_started_at IS NULL AND NOT u.password_change_required
 AND k.security_version=u.security_version`

// Verify authenticates a credential against the current primary and records use.
func Verify(ctx context.Context, db *sql.DB, raw string) (Identity, error) {
	id, ok := parse(raw)
	if !ok {
		return Identity{}, invalid()
	}
	if db == nil {
		return Identity{}, unavailable()
	}
	p := Identity{ID: id}
	var stored []byte
	var touch bool
	err := db.QueryRowContext(ctx, `SELECT k.owner_id,k.permissions,k.secret_hash,k.expires_at,
 k.last_used_at IS NULL OR k.last_used_at<clock_timestamp()-interval '5 minutes'`+active, id).Scan(&p.Owner, &p.Permissions, &stored, &p.ExpiresAt, &touch)
	if errors.Is(err, sql.ErrNoRows) {
		return Identity{}, invalid()
	}
	if err != nil {
		return Identity{}, unavailable()
	}
	if subtle.ConstantTimeCompare(stored, digest(raw)) != 1 {
		return Identity{}, invalid()
	}
	if touch {
		_, err = db.ExecContext(ctx, `UPDATE personal_api_keys SET last_used_at=clock_timestamp()
 WHERE id=$1 AND revoked_at IS NULL AND (last_used_at IS NULL OR last_used_at<clock_timestamp()-interval '5 minutes')`, id)
		if err != nil {
			return Identity{}, unavailable()
		}
	}
	return p, nil
}

// Check runs after locking users, in the same READ COMMITTED transaction as
// the mutation. A background publisher passes the durable admission ID.
func Check(ctx context.Context, q database.Querier, owner uuid.UUID, id *uuid.UUID) error {
	if id == nil {
		return nil
	}
	var ok bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1`+active+` AND k.owner_id=$2)`, *id, owner).Scan(&ok); err != nil {
		return unavailable()
	}
	if !ok {
		return invalid()
	}
	return nil
}
