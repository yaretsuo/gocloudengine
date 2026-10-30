package files

import (
	"context"

	"github.com/google/uuid"

	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/database"
)

func (s *Service) CreateFolder(ctx context.Context, ownerID uuid.UUID, name string, parentID *uuid.UUID) (Folder, error) {
	name, err := SanitizeName(name)
	if err != nil {
		return Folder{}, err
	}

	txCtx, cancel := context.WithTimeout(ctx, txTimeout)
	defer cancel()

	var folder Folder
	err = s.tx.WithTx(txCtx, func(ctx context.Context, q database.Querier) error {
		repo := s.repo.WithTx(q)
		if err := repo.LockOwner(ctx, ownerID); err != nil {
			return err
		}
		if parentID != nil {
			owned, err := repo.FolderOwned(ctx, ownerID, *parentID)
			if err != nil {
				return err
			}
			if !owned {
				return apperr.NotFound("parent folder not found")
			}
		}
		created, err := repo.CreateFolder(ctx, Folder{
			OwnerID:  ownerID,
			ParentID: parentID,
			Name:     name,
		})
		if err != nil {
			return err
		}
		folder = created
		return nil
	})
	if err != nil {
		return Folder{}, err
	}
	return folder, nil
}

func (s *Service) ListFolders(ctx context.Context, ownerID uuid.UUID, parentID *uuid.UUID) ([]Folder, error) {
	if parentID != nil {
		owned, err := s.repo.FolderOwned(ctx, ownerID, *parentID)
		if err != nil {
			return nil, err
		}
		if !owned {
			return nil, apperr.NotFound("parent folder not found")
		}
	}
	folders, err := s.repo.ListFolders(ctx, ownerID, parentID)
	if err != nil {
		return nil, err
	}
	if len(folders) > MaxFolderChildren {
		return nil, apperr.Conflict("folder has too many child folders to list; move or delete some")
	}
	return folders, nil
}

func (s *Service) GetFolder(ctx context.Context, ownerID, id uuid.UUID) (Folder, error) {
	return s.repo.FolderByID(ctx, ownerID, id)
}

type FolderUpdate struct {
	Name       *string
	MoveParent bool // when true, ParentID is applied (nil means the root)
	ParentID   *uuid.UUID
}

func (s *Service) UpdateFolder(ctx context.Context, ownerID, id uuid.UUID, upd FolderUpdate) (Folder, error) {
	if upd.Name == nil && !upd.MoveParent {
		return Folder{}, apperr.Validation("nothing to update")
	}

	var name string
	if upd.Name != nil {
		var err error
		name, err = SanitizeName(*upd.Name)
		if err != nil {
			return Folder{}, err
		}
	}

	txCtx, cancel := context.WithTimeout(ctx, txTimeout)
	defer cancel()

	var updated Folder
	err := s.tx.WithTx(txCtx, func(ctx context.Context, q database.Querier) error {
		repo := s.repo.WithTx(q)
		if err := repo.LockOwner(ctx, ownerID); err != nil {
			return err
		}

		if upd.MoveParent && upd.ParentID != nil {
			owned, err := repo.FolderOwned(ctx, ownerID, *upd.ParentID)
			if err != nil {
				return err
			}
			if !owned {
				return apperr.NotFound("parent folder not found")
			}
			descendant, err := repo.IsFolderDescendant(ctx, ownerID, id, *upd.ParentID)
			if err != nil {
				return err
			}
			if descendant {
				return apperr.Conflict("cannot move a folder into itself or its descendant")
			}
		}

		var err error
		if upd.Name != nil {
			updated, err = repo.RenameFolder(ctx, ownerID, id, name)
			if err != nil {
				return err
			}
		}
		if upd.MoveParent {
			updated, err = repo.MoveFolder(ctx, ownerID, id, upd.ParentID)
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return Folder{}, err
	}
	return updated, nil
}

// DeleteFolder soft-deletes a folder, its whole subtree and every active file
// inside it. Objects are removed later by the retention janitor.
func (s *Service) DeleteFolder(ctx context.Context, ownerID, id uuid.UUID) error {
	txCtx, cancel := context.WithTimeout(ctx, txTimeout)
	defer cancel()

	return s.tx.WithTx(txCtx, func(ctx context.Context, q database.Querier) error {
		repo := s.repo.WithTx(q)
		if err := repo.LockOwner(ctx, ownerID); err != nil {
			return err
		}
		folders, _, err := repo.SoftDeleteFolderTree(ctx, ownerID, id, s.now())
		if err != nil {
			return err
		}
		if folders == 0 {
			return apperr.NotFound("folder not found")
		}
		return nil
	})
}
