package users

import (
	"context"
	"fmt"
	"net/mail"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/resource"
)

const (
	minPasswordLen = 8
	maxPasswordLen = 1024
)

type Service struct {
	store        Store
	defaultQuota int64
}

func NewService(store Store, defaultQuota int64) *Service {
	return &Service{store: store, defaultQuota: defaultQuota}
}

// Create is used by the `user create` CLI. There is no HTTP registration path.
func (s *Service) Create(ctx context.Context, email, password string, quotaBytes int64) (User, error) {
	email, err := NormalizeEmail(email)
	if err != nil {
		return User{}, err
	}
	if err := ValidatePassword(password); err != nil {
		return User{}, err
	}
	if quotaBytes == 0 {
		quotaBytes = s.defaultQuota
	}
	if quotaBytes == 0 {
		quotaBytes = resource.UnlimitedQuota
	}
	if quotaBytes < resource.UnlimitedQuota {
		return User{}, apperr.Validation("invalid storage quota")
	}

	hash, err := HashPassword(password)
	if err != nil {
		return User{}, fmt.Errorf("hash password: %w", err)
	}
	return s.store.Create(ctx, email, hash, quotaBytes)
}

func (s *Service) Profile(ctx context.Context, id uuid.UUID) (Profile, error) {
	return s.store.Profile(ctx, id)
}

func NormalizeEmail(raw string) (string, error) {
	email := strings.ToLower(strings.TrimSpace(raw))
	if email == "" || len(email) > 254 || strings.ContainsAny(email, " \t\r\n") {
		return "", apperr.Validation("invalid email")
	}
	addr, err := mail.ParseAddress(email)
	if err != nil || addr.Address != email || addr.Name != "" {
		return "", apperr.Validation("invalid email")
	}
	domain := email[strings.LastIndex(email, "@")+1:]
	if !strings.Contains(domain, ".") {
		return "", apperr.Validation("invalid email")
	}
	return email, nil
}

func ValidatePassword(password string) error {
	if utf8.RuneCountInString(password) < minPasswordLen {
		return apperr.Validation(fmt.Sprintf("password must be at least %d characters", minPasswordLen))
	}
	if len(password) > maxPasswordLen {
		return apperr.Validation("password is too long")
	}
	return nil
}

// ResetPassword hashes a replacement password for the operator CLI.
func (s *Service) ResetPassword(ctx context.Context, email, password string) error {
	email, err := NormalizeEmail(email)
	if err != nil {
		return err
	}
	if err := ValidatePassword(password); err != nil {
		return err
	}
	hash, err := HashPassword(password)
	if err != nil {
		return fmt.Errorf("hash password: %w", err)
	}
	return s.store.ResetPassword(ctx, email, hash)
}
