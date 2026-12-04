DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM upload_operations WHERE session_request_id IS NOT NULL OR disk_reserved_bytes IS NOT NULL)
        OR EXISTS (SELECT 1 FROM users WHERE quota_bytes < 0) THEN
        RAISE EXCEPTION 'restore a paired schema 14 backup to roll back active upload sessions or unlimited quotas';
    END IF;
END;
$$;

DROP TRIGGER upload_sessions_update_guard ON upload_operations;
DROP FUNCTION guard_upload_session_update();
DROP INDEX upload_sessions_request_idx, upload_disk_reserved_idx, upload_sessions_active_idx, upload_sessions_recovery_idx;
ALTER TABLE upload_operations DROP COLUMN disk_reserved_bytes, DROP COLUMN session_request_id,
    DROP COLUMN declared_size, DROP COLUMN chunk_bytes, DROP COLUMN confirmed_bytes,
    DROP COLUMN prefix_sha256, DROP COLUMN idle_timeout_us, DROP COLUMN idle_until, DROP COLUMN finalize_error;

ALTER TABLE users DROP CONSTRAINT users_quota_bytes_check,
    ALTER COLUMN quota_bytes SET DEFAULT 5368709120,
    ADD CONSTRAINT users_quota_bytes_check CHECK (quota_bytes >= 0);
