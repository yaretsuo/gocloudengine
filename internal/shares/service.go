package shares

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/files"
)

const (
	// DefaultTTL is used when the client omits expires_in_seconds.
	DefaultTTL = 7 * 24 * time.Hour
	// MaxTTL caps how long a public link may live.
	MaxTTL = 90 * 24 * time.Hour
)

// FileReader is the slice of the files service that shares needs. Files remain
// the only owner of file metadata and blobs.
type FileReader interface {
	Get(ctx context.Context, ownerID, id uuid.UUID) (files.File, error)
	Download(ctx context.Context, ownerID, id uuid.UUID) (files.Download, error)
}

type Service struct {
	repo      Repository
	files     FileReader
	publicURL string
	now       func() time.Time
}

func NewService(repo Repository, files FileReader, publicURL string) *Service {
	return &Service{
		repo:      repo,
		files:     files,
		publicURL: strings.TrimRight(publicURL, "/"),
		now:       time.Now,
	}
}

type CreateInput struct {
	OwnerID          uuid.UUID
	FileID           uuid.UUID
	ExpiresInSeconds *int64
}

// CreatedShare carries the raw token and URL. They are returned to the client
// once and never stored in plaintext.
type CreatedShare struct {
	Share Share
	Token string
	URL   string
}

func (s *Service) Create(ctx context.Context, in CreateInput) (CreatedShare, error) {
	// Owner-scoped read: a foreign or deleted file is indistinguishable from a
	// missing one and never produces a share.
	file, err := s.files.Get(ctx, in.OwnerID, in.FileID)
	if err != nil {
		return CreatedShare{}, err
	}

	ttl, err := shareTTL(in.ExpiresInSeconds)
	if err != nil {
		return CreatedShare{}, err
	}
	raw, hash, err := GenerateToken()
	if err != nil {
		return CreatedShare{}, err
	}

	created, err := s.repo.Create(ctx, Share{
		Generation: file.Generation,
		ID:         uuid.New(),
		FileID:     in.FileID,
		TokenHash:  hash,
		ExpiresAt:  s.now().Add(ttl),
	})
	if err != nil {
		return CreatedShare{}, err
	}
	return CreatedShare{
		Share: created,
		Token: raw,
		URL:   s.publicURL + "/s/" + raw,
	}, nil
}

func shareTTL(seconds *int64) (time.Duration, error) {
	if seconds == nil {
		return DefaultTTL, nil
	}
	if *seconds <= 0 {
		return 0, apperr.Validation("expires_in_seconds must be positive")
	}
	if *seconds > int64(MaxTTL/time.Second) {
		return 0, apperr.Validation(fmt.Sprintf(
			"expires_in_seconds must be at most %d", int64(MaxTTL/time.Second)))
	}
	return time.Duration(*seconds) * time.Second, nil
}

// Open resolves a public token and opens the underlying object. The caller owns
// the returned body and must close it.
func (s *Service) Open(ctx context.Context, raw string) (files.Download, error) {
	if raw == "" {
		return files.Download{}, apperr.NotFound("share not found")
	}
	now := s.now()
	target, err := s.repo.ByTokenHash(ctx, HashToken(raw), now)
	if err != nil {
		return files.Download{}, err
	}
	if !target.Share.ExpiresAt.After(now) {
		// Defense in depth: the repository already filters on expiry.
		return files.Download{}, apperr.NotFound("share not found")
	}

	download, err := s.files.Download(ctx, target.OwnerID, target.Share.FileID)
	if err != nil {
		if apperr.IsNotFound(err) {
			return files.Download{}, apperr.NotFound("share not found")
		}
		return files.Download{}, err
	}
	if download.File.Generation != target.Share.Generation {
		_ = download.Body.Close()
		return files.Download{}, apperr.NotFound("share not found")
	}
	return download, nil
}

func (s *Service) Revoke(ctx context.Context, ownerID, id uuid.UUID) error {
	ok, err := s.repo.DeleteForOwner(ctx, ownerID, id)
	if err != nil {
		return err
	}
	if !ok {
		return apperr.NotFound("share not found")
	}
	return nil
}
