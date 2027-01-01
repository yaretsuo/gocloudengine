package maintenance

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/yaretsuo/gocloudengine/internal/files"
	"github.com/yaretsuo/gocloudengine/internal/storage"
)

type AbortedUploadConfirmer interface {
	// Success must attest persisted aborted state and absence of all files
	// references, including trash, from a fresh primary transaction. Never
	// return success on an unknown transaction outcome.
	ConfirmAbortedUpload(context.Context, uuid.UUID, uuid.UUID) (storage.UploadIdentity, error)
}

// UploadCleanup is explicitly invoked only; it is not part of Run/RunOnce.
// Safety relies on the journal's immutable identity/terminal states and on
// writers obeying the operation protocol. Arbitrary SQL writers must not add
// references to aborted keys after confirmation. No journal rows are removed.
type UploadCleanup struct {
	operations AbortedUploadConfirmer
	blobs      storage.UploadStorage
}

func NewUploadCleanup(operations AbortedUploadConfirmer, blobs storage.UploadStorage) *UploadCleanup {
	return &UploadCleanup{operations: operations, blobs: blobs}
}

func (c *UploadCleanup) Cleanup(ctx context.Context, ownerID, operationID uuid.UUID) error {
	if ownerID == uuid.Nil || operationID == uuid.Nil {
		return fmt.Errorf("owner and operation IDs are required")
	}
	id, err := c.operations.ConfirmAbortedUpload(ctx, ownerID, operationID)
	if err != nil {
		return err
	} // Even if a faulty implementation also returned identity.
	if id.OperationID != operationID {
		return fmt.Errorf("cleanup identity does not match operation")
	}
	if err := storage.ValidateKey(id.Key); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return c.blobs.DeleteUpload(ctx, id)
}

// A deleting account needs a fresh proof of absence after successful cleanup.
// This also catches unknown staging entries that ordinary cleanup preserves.
func deleteConfirmedUpload(ctx context.Context, blobs UploadCleanupStorage, ticket files.CleanupTicket) error {
	if err := blobs.DeleteUpload(ctx, ticket.Identity); err != nil {
		return err
	}
	if ticket.AccountDeletion {
		verifier, ok := blobs.(interface {
			VerifyAccountUploadCleanup(context.Context, storage.UploadIdentity) error
		})
		if !ok {
			return fmt.Errorf("account cleanup verification unavailable")
		}
		return verifier.VerifyAccountUploadCleanup(ctx, ticket.Identity)
	}
	return nil
}
