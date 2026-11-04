CREATE TABLE upload_operations (
    id uuid PRIMARY KEY,
    owner_id uuid NOT NULL REFERENCES users(id) ON DELETE RESTRICT,
    file_id uuid NOT NULL UNIQUE,
    storage_key text NOT NULL UNIQUE,
    state text NOT NULL DEFAULT 'pending' CHECK (state IN ('pending', 'committed', 'aborted')),
    name text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 255),
    -- Historical intent: deleting a folder must not erase or rewrite the journal.
    folder_id uuid,
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL CHECK (expires_at > created_at),
    completed_at timestamptz,
    failure_code text,
    size bigint CHECK (size >= 0),
    mime text CHECK (mime <> ''),
    sha256 bytea CHECK (octet_length(sha256) = 32),
    cleanup_next_at timestamptz,
    cleanup_attempts bigint NOT NULL DEFAULT 0 CHECK (cleanup_attempts >= 0),
    cleanup_rechecks bigint NOT NULL DEFAULT 0 CHECK (cleanup_rechecks >= 0),
    cleanup_last_error_code text,
    last_checked_at timestamptz,
    CHECK (storage_key ~ '^[0-9a-f]{2}/[0-9a-f]{2}/[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'),
    CONSTRAINT upload_operations_result CHECK (
        (state = 'pending' AND completed_at IS NULL AND failure_code IS NULL
            AND size IS NULL AND mime IS NULL AND sha256 IS NULL AND cleanup_next_at IS NULL)
        OR (state = 'committed' AND completed_at IS NOT NULL AND failure_code IS NULL
            AND size IS NOT NULL AND mime IS NOT NULL AND sha256 IS NOT NULL AND cleanup_next_at IS NULL)
        OR (state = 'aborted' AND completed_at IS NOT NULL AND failure_code IS NOT NULL AND failure_code <> ''
            AND size IS NULL AND mime IS NULL AND sha256 IS NULL AND cleanup_next_at IS NOT NULL)
    )
);

CREATE INDEX upload_operations_pending_idx ON upload_operations(expires_at, id) WHERE state = 'pending';
CREATE INDEX upload_operations_cleanup_idx ON upload_operations(cleanup_next_at, id) WHERE state = 'aborted';
CREATE INDEX upload_operations_owner_idx ON upload_operations(owner_id);

-- CHECK constraints validate a row, not a transition. Preserve terminal states
-- and immutable intent even if an UPDATE bypasses the repository protocol.
CREATE FUNCTION guard_upload_operation_update() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF ROW(NEW.id, NEW.owner_id, NEW.file_id, NEW.storage_key, NEW.name, NEW.folder_id, NEW.created_at, NEW.expires_at)
        IS DISTINCT FROM ROW(OLD.id, OLD.owner_id, OLD.file_id, OLD.storage_key, OLD.name, OLD.folder_id, OLD.created_at, OLD.expires_at)
        OR (OLD.state <> 'pending' AND NEW.state <> OLD.state)
        OR (OLD.state <> 'pending' AND ROW(NEW.completed_at, NEW.failure_code, NEW.size, NEW.mime, NEW.sha256)
            IS DISTINCT FROM ROW(OLD.completed_at, OLD.failure_code, OLD.size, OLD.mime, OLD.sha256)) THEN
        RAISE EXCEPTION 'upload operation intent and terminal outcome are immutable' USING ERRCODE = '23514';
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER upload_operations_update_guard BEFORE UPDATE ON upload_operations
    FOR EACH ROW EXECUTE FUNCTION guard_upload_operation_update();

ALTER TABLE files ADD COLUMN upload_operation_id uuid
    UNIQUE REFERENCES upload_operations(id) ON DELETE RESTRICT;
