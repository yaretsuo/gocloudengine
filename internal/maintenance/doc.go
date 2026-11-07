// Package maintenance provides bounded retention cleanup, journal reconciliation
// and read-only consistency audits. RunOnce has a finite progress budget; callers
// own cancellation and must join workers before closing PostgreSQL/storage.
// Cancellation is checked between operations, not guaranteed to interrupt a
// blocked local filesystem syscall. Failed victims retain metadata for retry.
//
// Fsck uses bounded batches/capped samples and fresh reference checks. A live scan
// is not a consistent snapshot, cannot repair missing bytes and never authorizes
// destructive orphan deletion. Age/deadline alone cannot prove a writer stopped.
// Only the confirmed-aborted journal protocol authorizes upload cleanup; unknown
// COMMIT, database outage and untracked objects fail closed. See A02/B6 docs.
package maintenance
