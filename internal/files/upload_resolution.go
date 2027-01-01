package files

import "github.com/yaretsuo/gocloudengine/internal/apperr"

// ResolvedUpload is authoritative only after the enclosing transaction commits.
// A committed operation may have no File after ordinary soft-delete/purge.
type ResolvedUpload struct {
	Operation UploadOperation
	File      *File
}

func (t *UploadOperationTx) committedFile(op UploadOperation) (File, error) {
	id := op.FileID
	if op.ReplaceFileID != nil {
		id = *op.ReplaceFileID
	}
	return scanFile(t.tx.QueryRowContext(t.ctx, `SELECT `+fileColumns+` FROM files
		WHERE id=$1 AND owner_id=$2 AND upload_operation_id=$3 AND deleted_at IS NULL`, id, t.ownerID, t.id))
}

// Resolve serializes with live T2 via users -> upload_operations. It never
// creates files. No storage deletion is authorized by an uncommitted result.
func (t *UploadOperationTx) Resolve(code string) (result ResolvedUpload, err error) {
	defer t.remember(&err)
	op, err := t.Lock()
	if err != nil {
		return result, err
	}
	switch op.State {
	case UploadPending:
		var referenced bool
		err = t.tx.QueryRowContext(t.ctx, `SELECT EXISTS(SELECT 1 FROM file_versions WHERE upload_operation_id=$1 OR storage_key=$2 OR id=$3)`, op.ID, op.StorageKey, op.FileID).Scan(&referenced)
		if err != nil {
			return result, err
		}
		if referenced {
			return result, ErrUploadReferenced
		}
		op, err = t.Abort(code, false)
		if err != nil {
			return result, err
		}
	case UploadCommitted:
		f, err := t.committedFile(op)
		if err != nil && !apperr.IsNotFound(err) {
			return result, err
		}
		if err == nil {
			result.File = &f
		}
	}
	result.Operation = op
	return result, nil
}
