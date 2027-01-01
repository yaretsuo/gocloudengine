ALTER TABLE users ALTER COLUMN email DROP NOT NULL,
    ADD COLUMN deletion_started_at timestamptz,
    ADD COLUMN deleted_at timestamptz,
    ADD COLUMN deletion_next_at timestamptz,
    ADD COLUMN deletion_upload_cursor uuid,
    ADD COLUMN deletion_file_cursor uuid,
    ADD COLUMN deletion_folder_cursor uuid,
    ADD COLUMN deletion_error_code text CHECK (deletion_error_code IN ('database','upload_cleanup','storage','integrity')),
    ADD CONSTRAINT users_deletion_shape CHECK (
        (deleted_at IS NULL) = (email IS NOT NULL)
        AND (deletion_next_at IS NOT NULL) = (deletion_started_at IS NOT NULL AND deleted_at IS NULL)
        AND (deletion_error_code IS NULL OR deletion_next_at IS NOT NULL)
        AND ((deletion_upload_cursor IS NULL AND deletion_file_cursor IS NULL AND deletion_folder_cursor IS NULL) OR deletion_next_at IS NOT NULL)
        AND (deleted_at IS NULL OR (deletion_started_at IS NOT NULL AND deleted_at >= deletion_started_at AND quota_bytes=0))
        AND (deletion_started_at IS NULL OR (blocked_at IS NOT NULL AND role='user'
            AND password_hash='!deleted' AND NOT password_change_required AND otp_secret IS NULL
            AND otp_secret_pending IS NULL AND otp_pending_until IS NULL AND otp_last_step IS NULL))
    );
CREATE INDEX users_deletion_due_idx ON users(deletion_next_at,id) WHERE deletion_next_at IS NOT NULL;

-- A durable proof is recorded only after a fresh terminal-operation ticket,
-- exclusive filesystem cleanup, and successful bookkeeping during deletion.
ALTER TABLE upload_operations ADD COLUMN account_cleanup_confirmed boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT upload_account_cleanup_shape CHECK (NOT account_cleanup_confirmed OR
        (state IN ('aborted','committed') AND disk_reserved_bytes IS NULL AND COALESCE(reserved_bytes,0)=0));
CREATE INDEX upload_account_cleanup_idx ON upload_operations(owner_id,id)
    WHERE state='pending' OR (state IN ('aborted','committed') AND NOT account_cleanup_confirmed)
        OR COALESCE(reserved_bytes,0)<>0 OR disk_reserved_bytes IS NOT NULL;
CREATE INDEX files_owner_deletion_idx ON files(owner_id,id);
CREATE INDEX folders_owner_deletion_idx ON folders(owner_id,id);

CREATE FUNCTION guard_account_deletion() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP='INSERT' THEN
        IF NEW.deletion_started_at IS NOT NULL THEN
            RAISE EXCEPTION 'new accounts must have a login identity' USING ERRCODE='23514';
        END IF;
        RETURN NEW;
    END IF;
    IF OLD.deletion_started_at IS NOT NULL AND (
        NEW.deletion_started_at IS DISTINCT FROM OLD.deletion_started_at
        OR NEW.id IS DISTINCT FROM OLD.id OR NEW.created_at IS DISTINCT FROM OLD.created_at
        OR NEW.blocked_at IS DISTINCT FROM OLD.blocked_at
        OR (OLD.deleted_at IS NOT NULL AND NEW IS DISTINCT FROM OLD)
        OR (NEW.deleted_at IS NULL AND (NEW.email IS DISTINCT FROM OLD.email OR NEW.quota_bytes IS DISTINCT FROM OLD.quota_bytes))
    ) THEN
        RAISE EXCEPTION 'account deletion is irreversible' USING ERRCODE='23514';
    END IF;
    IF OLD.deleted_at IS NULL AND NEW.deleted_at IS NOT NULL THEN
        IF OLD.deletion_started_at IS NULL OR EXISTS (SELECT 1 FROM files WHERE owner_id=OLD.id)
            OR EXISTS (SELECT 1 FROM folders WHERE owner_id=OLD.id)
            OR EXISTS (SELECT 1 FROM upload_operations WHERE owner_id=OLD.id AND (state='pending'
                OR (state IN ('aborted','committed') AND NOT account_cleanup_confirmed) OR COALESCE(reserved_bytes,0)<>0 OR disk_reserved_bytes IS NOT NULL))
            OR EXISTS (SELECT 1 FROM refresh_tokens WHERE user_id=OLD.id AND revoked_at IS NULL)
            OR EXISTS (SELECT 1 FROM admin_confirmations WHERE admin_id=OLD.id) THEN
            RAISE EXCEPTION 'account cleanup is incomplete' USING ERRCODE='23514';
        END IF;
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER users_deletion_guard BEFORE INSERT OR UPDATE ON users FOR EACH ROW EXECUTE FUNCTION guard_account_deletion();
REVOKE ALL ON FUNCTION guard_account_deletion() FROM PUBLIC;

ALTER TABLE admin_audit DROP CONSTRAINT admin_audit_action_check,
    ADD CONSTRAINT admin_audit_action_check CHECK (action IN (
        'create_user','update_user','reset_password','revoke_sessions','revoke_session',
        'bootstrap_admin','promote_admin','recover_admin_totp','change_password','delete_user'
    ));
-- Existing OCI runtime grants must be narrowed even before db-grants reruns.
REVOKE DELETE,TRUNCATE ON users FROM PUBLIC;
DO $$ BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname='gce_runtime') THEN
        REVOKE DELETE,TRUNCATE ON users FROM gce_runtime;
    END IF;
END $$;

-- Successful proof remains attached to the permanent terminal journal record.
CREATE FUNCTION guard_account_cleanup_confirmation() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF OLD.account_cleanup_confirmed AND NOT NEW.account_cleanup_confirmed THEN
        RAISE EXCEPTION 'account cleanup confirmation is immutable' USING ERRCODE='23514';
    END IF;
    IF NEW.account_cleanup_confirmed AND NOT OLD.account_cleanup_confirmed AND NOT EXISTS (
        SELECT 1 FROM users WHERE id=NEW.owner_id AND deletion_started_at IS NOT NULL
    ) THEN
        RAISE EXCEPTION 'account deletion has not been admitted' USING ERRCODE='23514';
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER upload_account_cleanup_guard BEFORE UPDATE OF account_cleanup_confirmed ON upload_operations
    FOR EACH ROW EXECUTE FUNCTION guard_account_cleanup_confirmation();
REVOKE ALL ON FUNCTION guard_account_cleanup_confirmation() FROM PUBLIC;
