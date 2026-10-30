package users

import (
	"sync"
	"time"

	"github.com/google/uuid"
)

// User is the persisted account. PasswordHash and OTPSecret must never be
// serialized to API responses.
type User struct {
	ID           uuid.UUID
	Email        string
	PasswordHash string
	QuotaBytes   int64
	CreatedAt    time.Time
	// OTPSecret is the base32 TOTP secret of an enabled second factor. An
	// empty value means two-factor authentication is disabled for the account.
	OTPSecret string
}

// Profile is a read model for GET /me.
type Profile struct {
	User
	UsedBytes int64
}

var dummyHash = sync.OnceValue(func() string {
	h, err := HashPassword("dummy-password-for-constant-time-login")
	if err != nil {
		panic("users: hash dummy password: " + err.Error())
	}
	return h
})

// DummyPasswordHash lets the auth service burn the same CPU on unknown emails
// as on existing ones.
func DummyPasswordHash() string { return dummyHash() }
