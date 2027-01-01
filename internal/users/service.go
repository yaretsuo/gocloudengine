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

// Create provisions an ordinary account using the configured default quota.
func (s *Service) Create(ctx context.Context, email, password string, quotaBytes int64) (User, error) {
	email, err := NormalizeEmail(email)
	if err != nil {
		return User{}, err
	}
	if err := ValidatePassword(password); err != nil {
		return User{}, err
	}
	quotaBytes, err = ResolveCreateQuota(quotaBytes, s.defaultQuota)
	if err != nil {
		return User{}, err
	}

	hash, err := HashPassword(password)
	if err != nil {
		return User{}, fmt.Errorf("hash password: %w", err)
	}
	return s.store.Create(ctx, email, hash, quotaBytes)
}

// ResolveCreateQuota applies the legacy CLI default to a zero create quota.
func ResolveCreateQuota(quota, defaultQuota int64) (int64, error) {
	if quota == 0 {
		quota = defaultQuota
	}
	if quota == 0 {
		quota = resource.UnlimitedQuota
	}
	if quota < resource.UnlimitedQuota {
		return 0, apperr.Validation("invalid storage quota")
	}
	return quota, nil
}

func (s *Service) Profile(ctx context.Context, id uuid.UUID) (Profile, error) {
	return s.store.Profile(ctx, id)
}

// SetStartPage accepts workspace views only. URLs are never stored.
func (s *Service) SetStartPage(ctx context.Context, id uuid.UUID, page string) error {
	if page != "home" && page != "files" {
		return apperr.Validation("start_page must be home or files")
	}
	return s.store.SetStartPage(ctx, id, page)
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
