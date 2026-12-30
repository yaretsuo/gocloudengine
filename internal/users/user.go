package users

import (
	"sync"
	"time"

	"github.com/google/uuid"
)

// Role is the persisted account role.
type Role string

// Roles supported by the accounts schema.
const (
	RoleUser  Role = "user"
	RoleAdmin Role = "admin"
)

// User is the persisted account. PasswordHash and OTPSecret must never be
// serialized to API responses.
type User struct {
	ID           uuid.UUID
	Email        string
	PasswordHash string
	QuotaBytes   int64
	CreatedAt    time.Time
	// OTPSecret is the active base32 TOTP secret. An empty value means
	// two-factor authentication is disabled for the account.
	OTPSecret string
	// OTPSecretPending is a candidate secret written by the enrollment flow. It
	// becomes active only after the user proves possession of it via ConfirmTOTP.
	OTPSecretPending       string
	SecurityVersion        int64
	OTPLastStep            *int64
	OTPPendingUntil        *time.Time
	BlockedAt              *time.Time
	PasswordChangeRequired bool
	Role                   Role
}

// Profile is a read model for GET /me.
type Profile struct {
	User
	StartPage                string
	UsedBytes, ReservedBytes int64
	TOTPEnabled              bool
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
