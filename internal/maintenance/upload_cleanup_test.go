package maintenance

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/yaretsuo/gocloudengine/internal/storage"
)

type cleanupConfirmation func(context.Context, uuid.UUID, uuid.UUID) (storage.UploadIdentity, error)

func (f cleanupConfirmation) ConfirmAbortedUpload(ctx context.Context, owner, id uuid.UUID) (storage.UploadIdentity, error) {
	return f(ctx, owner, id)
}

type cleanupSpy struct {
	storage.UploadStorage
	calls int
}

func (s *cleanupSpy) DeleteUpload(context.Context, storage.UploadIdentity) error {
	s.calls++
	return nil
}

func TestUploadCleanupRequiresSuccessfulConfirmation(t *testing.T) {
	for _, failure := range []error{errors.New("database unavailable"), io.ErrUnexpectedEOF} {
		t.Run(failure.Error(), func(t *testing.T) {
			id := uuid.New()
			spy := &cleanupSpy{}
			c := NewUploadCleanup(cleanupConfirmation(func(context.Context, uuid.UUID, uuid.UUID) (storage.UploadIdentity, error) {
				// Simulate a successful read followed by unknown COMMIT/response.
				return storage.UploadIdentity{OperationID: id, Key: storage.NewKey()}, failure
			}), spy)
			require.ErrorIs(t, c.Cleanup(t.Context(), uuid.New(), id), failure)
			require.Zero(t, spy.calls)
		})
	}
}
