-- A stored zero remains a limited quota. -1 is the distinct unlimited value.
ALTER TABLE users DROP CONSTRAINT users_quota_bytes_check,
    ALTER COLUMN quota_bytes SET DEFAULT -1,
    ADD CONSTRAINT users_quota_bytes_check CHECK (quota_bytes >= -1);

ALTER TABLE upload_operations
    ADD COLUMN disk_reserved_bytes bigint CHECK (disk_reserved_bytes >= 0),
    ADD COLUMN session_request_id uuid,
    ADD COLUMN declared_size bigint CHECK (declared_size >= 0),
    ADD COLUMN chunk_bytes integer CHECK (chunk_bytes BETWEEN 1048576 AND 67108864),
    ADD COLUMN confirmed_bytes bigint NOT NULL DEFAULT 0 CHECK (confirmed_bytes >= 0),
    ADD COLUMN prefix_sha256 bytea CHECK (octet_length(prefix_sha256) = 32),
    ADD COLUMN idle_timeout_us bigint CHECK (idle_timeout_us BETWEEN 60000000 AND 172800000000),
    ADD COLUMN idle_until timestamptz,
    ADD COLUMN finalize_error text CHECK (length(finalize_error) BETWEEN 1 AND 64),
    ADD CONSTRAINT upload_disk_reservation_state CHECK (state <> 'committed' OR disk_reserved_bytes IS NULL),
    ADD CONSTRAINT upload_session_shape CHECK (
        (session_request_id IS NULL AND declared_size IS NULL AND chunk_bytes IS NULL
            AND confirmed_bytes = 0 AND prefix_sha256 IS NULL AND idle_timeout_us IS NULL
            AND idle_until IS NULL AND finalize_error IS NULL)
        OR (session_request_id IS NOT NULL AND declared_size IS NOT NULL AND chunk_bytes IS NOT NULL
            AND prefix_sha256 IS NOT NULL AND idle_timeout_us IS NOT NULL AND idle_until IS NOT NULL
            AND idle_until <= expires_at AND confirmed_bytes <= declared_size
            AND (confirmed_bytes = declared_size OR confirmed_bytes % chunk_bytes = 0)
            AND (state <> 'pending' OR (disk_reserved_bytes IS NOT NULL AND reserved_bytes IS NOT NULL
                AND disk_reserved_bytes = declared_size AND reserved_bytes = declared_size))
            AND (state <> 'committed' OR (size = declared_size AND confirmed_bytes = declared_size)))
    );

CREATE UNIQUE INDEX upload_sessions_request_idx ON upload_operations(owner_id, session_request_id)
    WHERE session_request_id IS NOT NULL;
CREATE INDEX upload_disk_reserved_idx ON upload_operations(owner_id) INCLUDE(disk_reserved_bytes)
    WHERE disk_reserved_bytes IS NOT NULL;
CREATE INDEX upload_sessions_active_idx ON upload_operations(owner_id, created_at, id)
    WHERE state = 'pending' AND session_request_id IS NOT NULL;
CREATE INDEX upload_sessions_recovery_idx ON upload_operations
    (GREATEST(LEAST(expires_at, idle_until), reconcile_next_at), id) WHERE state = 'pending';

CREATE FUNCTION guard_upload_session_update() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF ROW(NEW.session_request_id, NEW.declared_size, NEW.chunk_bytes, NEW.idle_timeout_us)
            IS DISTINCT FROM ROW(OLD.session_request_id, OLD.declared_size, OLD.chunk_bytes, OLD.idle_timeout_us)
        OR (NEW.disk_reserved_bytes IS NOT NULL AND NEW.disk_reserved_bytes IS DISTINCT FROM OLD.disk_reserved_bytes)
        OR (OLD.disk_reserved_bytes IS NOT NULL AND NEW.state = 'pending' AND NEW.disk_reserved_bytes IS NULL)
        OR NEW.confirmed_bytes < OLD.confirmed_bytes
        OR (NEW.confirmed_bytes = OLD.confirmed_bytes AND ROW(NEW.prefix_sha256, NEW.idle_until)
            IS DISTINCT FROM ROW(OLD.prefix_sha256, OLD.idle_until))
        OR (OLD.state <> 'pending' AND ROW(NEW.confirmed_bytes, NEW.prefix_sha256, NEW.idle_until, NEW.finalize_error)
            IS DISTINCT FROM ROW(OLD.confirmed_bytes, OLD.prefix_sha256, OLD.idle_until, OLD.finalize_error)) THEN
        RAISE EXCEPTION 'upload session intent, progress or terminal outcome is immutable' USING ERRCODE = '23514';
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER upload_sessions_update_guard BEFORE UPDATE ON upload_operations
    FOR EACH ROW EXECUTE FUNCTION guard_upload_session_update();
