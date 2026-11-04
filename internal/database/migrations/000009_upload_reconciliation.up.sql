-- Total attempts/rechecks remain cumulative; only consecutive errors reset.
ALTER TABLE upload_operations ADD COLUMN cleanup_failures bigint NOT NULL DEFAULT 0
    CHECK (cleanup_failures >= 0 AND cleanup_failures <= cleanup_attempts);

-- Failed expiry/confirmation of a pending intent needs its own retry schedule:
-- cleanup_next_at must stay NULL until the operation is durably aborted.
ALTER TABLE upload_operations
    ADD COLUMN reconcile_next_at timestamptz,
    ADD COLUMN reconcile_failures bigint NOT NULL DEFAULT 0 CHECK (reconcile_failures >= 0);
CREATE INDEX upload_operations_recovery_idx
    ON upload_operations (GREATEST(expires_at, reconcile_next_at), id) WHERE state='pending';
