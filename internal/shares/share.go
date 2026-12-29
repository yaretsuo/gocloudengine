package shares

import (
	"time"

	"github.com/google/uuid"
)

// Share is a public link to one file. The raw token is never persisted: the
// database stores only its SHA-256 hash, so a metadata dump cannot be used to
// open links.
type Share struct {
	Generation int64
	ID         uuid.UUID
	FileID     uuid.UUID
	TokenHash  []byte
	ExpiresAt  time.Time
	CreatedAt  time.Time
}

// Target is the result of resolving a public token. OwnerID comes from the file
// row, which keeps all share lookups owner-scoped even though the public caller
// is anonymous.
type Target struct {
	Share   Share
	OwnerID uuid.UUID
}
