package files

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/yaretsuo/gocloudengine/internal/storage"
)

// UploadCandidate is a hint, never authorization to delete. No candidate query
// takes row locks; every mutation uses users -> upload_operations instead.
type UploadCandidate struct {
	OwnerID, ID uuid.UUID
	Due         time.Time
}

type CleanupTicket struct {
	Identity                     storage.UploadIdentity
	OwnerID                      uuid.UUID
	Attempts, Rechecks, Failures int64
	AccountDeletion              bool
}

type UploadJournalStats struct {
	Rows, Bytes, Pending, Committed, Aborted, PendingDue, CleanupDue, Overdue int64
	ReservedBytes                                                             int64
	DiskReservedBytes                                                         int64
	PendingLag, CleanupLag                                                    time.Duration
}

func (r *UploadOperations) DueUploads(ctx context.Context, state UploadState, after UploadCandidate, cutoff time.Time, limit int) ([]UploadCandidate, error) {
	if limit <= 0 {
		return nil, fmt.Errorf("positive upload batch required")
	}
	var column string
	var predicate string
	switch state {
	case UploadPending:
		column = "GREATEST(LEAST(expires_at,idle_until),reconcile_next_at)"
		predicate = "state='pending'"
	case UploadAborted:
		column = "cleanup_next_at"
		predicate = "state='aborted'"
	default:
		return nil, ErrUploadTerminal
	}
	// Constants keep the partial indexes usable even with generic PG plans.
	query := `SELECT owner_id,id,` + column + ` FROM upload_operations WHERE ` + predicate + ` AND ` + column + ` <= $1`
	args := []any{cutoff}
	if !after.Due.IsZero() {
		query += ` AND (` + column + `,id)>($2,$3)`
		args = append(args, after.Due, after.ID)
	}
	args = append(args, limit)
	query += fmt.Sprintf(` ORDER BY %s,id LIMIT $%d`, column, len(args))
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []UploadCandidate
	for rows.Next() {
		var c UploadCandidate
		if err := rows.Scan(&c.OwnerID, &c.ID, &c.Due); err != nil {
			return nil, err
		}
		result = append(result, c)
	}
	return result, rows.Err()
}

func (t *UploadOperationTx) unreferenced(op UploadOperation) error {
	var referenced bool
	err := t.tx.QueryRowContext(t.ctx, `SELECT EXISTS(SELECT 1 FROM file_versions WHERE upload_operation_id=$1 OR storage_key=$2 OR id=$3)`, op.ID, op.StorageKey, op.FileID).Scan(&referenced)
	if err != nil {
		return err
	}
	if referenced {
		return ErrUploadReferenced
	}
	return nil
}

// ExpireUpload exposes no identity on an unknown COMMIT. Explicit Abort in other
// paths need not wait for expiry; recovery MUST check fresh time under locks.
func (r *UploadOperations) ExpireUpload(ctx context.Context, owner, id uuid.UUID) (state UploadState, err error) {
	err = r.WithResolutionTx(ctx, owner, id, func(tx *UploadOperationTx) error {
		op, e := tx.Lock()
		if e != nil {
			return e
		}
		if op.State == UploadPending {
			if !op.Expired && !tx.deleting {
				return ErrUploadNotExpired
			}
			if e := tx.unreferenced(op); e != nil {
				return e
			}
			code := "expired"
			if tx.deleting {
				code = "account_deleted"
			}
			op, e = tx.Abort(code, !tx.deleting)
			if e != nil {
				return e
			}
		}
		state = op.State
		return nil
	})
	if err != nil {
		return "", err
	}
	return state, nil
}

// A failed expiry attempt may still be pending. Persist its backoff without
// changing immutable expires_at or exposing identity. If the unknown COMMIT
// actually aborted/committed, leave the terminal result for a fresh pass.
func (r *UploadOperations) DeferExpiredUpload(ctx context.Context, owner, id uuid.UUID) error {
	return r.WithResolutionTx(ctx, owner, id, func(tx *UploadOperationTx) error {
		op, err := tx.Lock()
		if err != nil {
			return err
		}
		if op.State != UploadPending {
			return nil
		}
		var failures int64
		if err := tx.tx.QueryRowContext(ctx, `SELECT reconcile_failures FROM upload_operations WHERE id=$1`, id).Scan(&failures); err != nil {
			return err
		}
		_, err = tx.tx.ExecContext(ctx, `UPDATE upload_operations SET reconcile_failures=reconcile_failures+1,
			reconcile_next_at=clock_timestamp()+$2::bigint*interval '1 microsecond' WHERE id=$1 AND state='pending'`, id, UploadErrorDelay(failures).Microseconds())
		return err
	})
}

// PrepareUploadCleanup independently confirms persisted aborted/no references.
// Its ticket is valid only when this method returns nil (including COMMIT).
func (r *UploadOperations) PrepareUploadCleanup(ctx context.Context, owner, id uuid.UUID) (ticket CleanupTicket, err error) {
	err = r.WithResolutionTx(ctx, owner, id, func(tx *UploadOperationTx) error {
		op, e := tx.Lock()
		if e != nil {
			return e
		}
		if op.State != UploadAborted {
			return ErrUploadCleanupDenied
		}
		if e := tx.unreferenced(op); e != nil {
			return e
		}
		ticket.Identity = storage.UploadIdentity{OperationID: id, Key: op.StorageKey}
		ticket.OwnerID = owner
		ticket.AccountDeletion = tx.deleting
		return tx.tx.QueryRowContext(ctx, `SELECT cleanup_attempts,cleanup_rechecks,cleanup_failures FROM upload_operations WHERE id=$1`, id).Scan(&ticket.Attempts, &ticket.Rechecks, &ticket.Failures)
	})
	if err != nil {
		return CleanupTicket{}, err
	}
	return ticket, nil
}

// PrepareCommittedAccountCleanup is separate from the aborted-blob protocol.
// A committed outcome remains immutable, and its final key must already have
// been purged. Only its managed staging namespace may be cleaned.
func (r *UploadOperations) PrepareCommittedAccountCleanup(ctx context.Context, owner, id uuid.UUID) (storage.UploadIdentity, error) {
	var identity storage.UploadIdentity
	err := r.WithResolutionTx(ctx, owner, id, func(tx *UploadOperationTx) error {
		op, err := tx.Lock()
		if err != nil {
			return err
		}
		if !tx.deleting || op.State != UploadCommitted {
			return ErrUploadCleanupDenied
		}
		if err := tx.unreferenced(op); err != nil {
			return err
		}
		identity = storage.UploadIdentity{OperationID: id, Key: op.StorageKey}
		return nil
	})
	if err != nil {
		return storage.UploadIdentity{}, err
	}
	return identity, nil
}

// RecordCommittedAccountCleanup records only successful staging verification.
// Do not change the terminal outcome or the aborted cleanup schedule.
func (r *UploadOperations) RecordCommittedAccountCleanup(ctx context.Context, owner uuid.UUID, identity storage.UploadIdentity) error {
	return r.WithResolutionTx(ctx, owner, identity.OperationID, func(tx *UploadOperationTx) error {
		op, err := tx.Lock()
		if err != nil {
			return err
		}
		if !tx.deleting || op.State != UploadCommitted || op.StorageKey != identity.Key {
			return ErrUploadCleanupDenied
		}
		if err := tx.unreferenced(op); err != nil {
			return err
		}
		_, err = tx.tx.ExecContext(ctx, `UPDATE upload_operations SET account_cleanup_confirmed=true WHERE id=$1`, op.ID)
		return err
	})
}

func UploadSuccessDelay(rechecks int64) time.Duration {
	switch {
	case rechecks <= 0:
		return time.Minute
	case rechecks == 1:
		return 5 * time.Minute
	case rechecks == 2:
		return 30 * time.Minute
	case rechecks == 3:
		return 6 * time.Hour
	default:
		return 24 * time.Hour
	}
}

func UploadErrorDelay(failures int64) time.Duration {
	if failures < 0 {
		failures = 0
	}
	if failures >= 6 {
		return time.Hour
	}
	return min(time.Minute*time.Duration(int64(1)<<failures), time.Hour)
}

func ValidateUploadRechecks(delays []time.Duration) error {
	if len(delays) == 0 || delays[len(delays)-1] != 24*time.Hour {
		return fmt.Errorf("upload rechecks must end at 24h and continue daily")
	}
	var previous time.Duration
	for _, d := range delays {
		if d < time.Microsecond || d < previous || d > 24*time.Hour {
			return fmt.Errorf("upload rechecks must be positive, nondecreasing and <=24h")
		}
		previous = d
	}
	return nil
}

// Configure only at composition time. Missing objects never terminate this
// schedule; the last (daily) interval repeats indefinitely.
func (r *UploadOperations) WithRecheckSchedule(delays []time.Duration) (*UploadOperations, error) {
	if err := ValidateUploadRechecks(delays); err != nil {
		return nil, err
	}
	clone := *r
	clone.rechecks = append([]time.Duration(nil), delays...)
	return &clone, nil
}

func (r *UploadOperations) successDelay(rechecks int64) time.Duration {
	if len(r.rechecks) == 0 {
		return UploadSuccessDelay(rechecks)
	}
	if rechecks >= int64(len(r.rechecks)) {
		return r.rechecks[len(r.rechecks)-1]
	}
	return r.rechecks[max(0, rechecks)]
}

// RecordUploadCleanup is after I/O in a NEW short transaction. A stale ticket
// from a former leader cannot overwrite a newer attempt's bookkeeping.
func (r *UploadOperations) RecordUploadCleanup(ctx context.Context, ticket CleanupTicket, code string) error {
	return r.recordUploadCleanup(ctx, ticket.OwnerID, ticket.Identity.OperationID, &ticket, code)
}

// DeferUploadCleanup backs off a failed confirmation without exposing identity
// or authorizing any I/O (including invariant violations).
func (r *UploadOperations) DeferUploadCleanup(ctx context.Context, owner, id uuid.UUID, code string) error {
	if code == "" {
		return fmt.Errorf("cleanup failure code required")
	}
	return r.recordUploadCleanup(ctx, owner, id, nil, code)
}

func (r *UploadOperations) recordUploadCleanup(ctx context.Context, owner, id uuid.UUID, ticket *CleanupTicket, code string) error {
	return r.WithResolutionTx(ctx, owner, id, func(tx *UploadOperationTx) error {
		op, err := tx.Lock()
		if err != nil {
			return err
		}
		if op.State != UploadAborted {
			return ErrUploadCleanupDenied
		}
		var attempts, rechecks, failures int64
		if err := tx.tx.QueryRowContext(ctx, `SELECT cleanup_attempts,cleanup_rechecks,cleanup_failures FROM upload_operations WHERE id=$1`, id).Scan(&attempts, &rechecks, &failures); err != nil {
			return err
		}
		if ticket != nil && (attempts != ticket.Attempts || op.StorageKey != ticket.Identity.Key) {
			return nil
		}
		delay := r.successDelay(rechecks)
		success := code == ""
		if !success {
			delay = UploadErrorDelay(failures)
		}
		_, err = tx.tx.ExecContext(ctx, `UPDATE upload_operations SET
			disk_reserved_bytes=CASE WHEN $2 THEN NULL ELSE disk_reserved_bytes END,
            account_cleanup_confirmed=account_cleanup_confirmed OR $5,
			cleanup_attempts=cleanup_attempts+1, cleanup_rechecks=cleanup_rechecks+CASE WHEN $2 THEN 1 ELSE 0 END,
			cleanup_failures=CASE WHEN $2 THEN 0 ELSE cleanup_failures+1 END,
			cleanup_last_error_code=NULLIF($3,''), last_checked_at=clock_timestamp(),
			cleanup_next_at=clock_timestamp()+$4::bigint*interval '1 microsecond'
			WHERE id=$1 AND state='aborted'`, id, success, code, delay.Microseconds(), success && ticket != nil && ticket.AccountDeletion && tx.deleting)
		return err
	})
}

// JournalStats is observational. Its failure never authorizes deletion. Exact
// counts scan the journal; callers bound the query and sample once per pass.
func (r *UploadOperations) UploadJournalStats(ctx context.Context, overdue time.Duration) (s UploadJournalStats, err error) {
	var pendingLag, cleanupLag float64
	err = r.db.QueryRowContext(ctx, `WITH t AS (SELECT clock_timestamp() AS n)
		SELECT count(*),pg_total_relation_size('upload_operations'),LEAST(COALESCE(sum(reserved_bytes) FILTER(WHERE state='pending'),0),9223372036854775807)::bigint,
		LEAST(COALESCE(sum(disk_reserved_bytes),0),9223372036854775807)::bigint,
		count(*) FILTER(WHERE state='pending'),count(*) FILTER(WHERE state='committed'),count(*) FILTER(WHERE state='aborted'),
		count(*) FILTER(WHERE state='pending' AND LEAST(expires_at,idle_until)<=t.n),
		count(*) FILTER(WHERE state='aborted' AND cleanup_next_at<=t.n),
		count(*) FILTER(WHERE (state='pending' AND LEAST(expires_at,idle_until)<=t.n-$1::bigint*interval '1 microsecond') OR (state='aborted' AND cleanup_next_at<=t.n-$1::bigint*interval '1 microsecond')),
		COALESCE(max(GREATEST(0,extract(epoch FROM t.n-LEAST(expires_at,idle_until)))) FILTER(WHERE state='pending'),0),
		COALESCE(max(GREATEST(0,extract(epoch FROM t.n-cleanup_next_at))) FILTER(WHERE state='aborted'),0)
		FROM upload_operations CROSS JOIN t`, overdue.Microseconds()).Scan(&s.Rows, &s.Bytes, &s.ReservedBytes, &s.DiskReservedBytes, &s.Pending, &s.Committed, &s.Aborted, &s.PendingDue, &s.CleanupDue, &s.Overdue, &pendingLag, &cleanupLag)
	s.PendingLag = time.Duration(pendingLag * float64(time.Second))
	s.CleanupLag = time.Duration(cleanupLag * float64(time.Second))
	return
}
