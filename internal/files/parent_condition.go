package files

import (
	"context"
	"net/http"

	"github.com/google/uuid"
	"github.com/yaretsuo/gocloudengine/internal/apperr"
)

// If-Source-Parent is optional for existing clients. "root" explicitly
// requires SQL NULL, including for DELETE (no request body required).
func sourceCondition(r *http.Request) (nullableUUID, error) {
	values := r.Header.Values("If-Source-Parent")
	if len(values) == 0 {
		return nullableUUID{}, nil
	}
	if len(values) == 1 {
		if values[0] == "root" {
			return nullableUUID{Set: true}, nil
		}
		if id, err := uuid.Parse(values[0]); err == nil && id != uuid.Nil {
			return nullableUUID{Set: true, Value: &id}, nil
		}
	}
	return nullableUUID{}, apperr.Validation("invalid If-Source-Parent")
}

func (n nullableUUID) checkParent(parent *uuid.UUID) error {
	if n.Set && nullUUID(n.Value) != nullUUID(parent) {
		return apperr.New(http.StatusConflict, "source_changed", "source folder changed; refresh and select again")
	}
	return nil
}

func (n nullableUUID) checkFolder(ctx context.Context, repo Repository, owner, id uuid.UUID) error {
	if !n.Set {
		return nil
	}
	f, err := repo.FolderByID(ctx, owner, id)
	if err != nil {
		return err
	}
	return n.checkParent(f.ParentID)
}
