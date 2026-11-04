DROP INDEX upload_operations_recovery_idx;
ALTER TABLE upload_operations DROP COLUMN reconcile_next_at, DROP COLUMN reconcile_failures;
ALTER TABLE upload_operations DROP COLUMN cleanup_failures;
