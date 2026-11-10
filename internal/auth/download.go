// Package auth implements account authentication, session rotation and factor security.
package auth

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// DownloadGrant is a server-only snapshot, never a serialized credential.
// It contains no signed JWT or refresh token and must be revalidated at use.
type DownloadGrant struct {
	owner  uuid.UUID
	claims accessClaims
}

// Owner is the user whose session authorized this scoped operation.
func (g DownloadGrant) Owner() uuid.UUID { return g.owner }

// Expires caps ticket admission at the original access token's expiry.
func (g DownloadGrant) Expires() time.Time {
	if g.claims.ExpiresAt == nil {
		return time.Time{}
	}
	return g.claims.ExpiresAt.Time
}

// GrantDownload requires the same live session as normal API authorization.
func (i *TokenIssuer) GrantDownload(ctx context.Context, raw string) (DownloadGrant, error) {
	var empty DownloadGrant
	if i.sessionDB == nil {
		return empty, ErrInvalidToken
	}
	id, err := i.VerifyAccess(ctx, raw)
	if err != nil {
		return empty, err
	}
	_, claims, err := i.parse(raw)
	if err != nil || claims.ExpiresAt == nil || !i.now().Before(claims.ExpiresAt.Time) {
		return empty, ErrInvalidToken
	}
	return DownloadGrant{owner: id, claims: claims}, nil
}

// ValidateDownload rejects logout, revoked families and changed factors. An
// already admitted stream has normal API semantics; bytes cannot be revoked.
func (i *TokenIssuer) ValidateDownload(ctx context.Context, grant DownloadGrant) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if i.sessionDB == nil || grant.owner == uuid.Nil || grant.claims.ExpiresAt == nil || !i.now().Before(grant.Expires()) {
		return ErrInvalidToken
	}
	return i.validateSession(ctx, grant.owner, grant.claims)
}
