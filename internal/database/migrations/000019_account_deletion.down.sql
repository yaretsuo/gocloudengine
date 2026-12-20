-- Downgrade is possible only before any irreversible deletion was admitted.
DO $$ BEGIN
    IF EXISTS (SELECT 1 FROM users WHERE deletion_started_at IS NOT NULL) THEN
        RAISE EXCEPTION 'cannot downgrade after account deletion was admitted';
    END IF;
END $$;
ALTER TABLE admin_audit DROP CONSTRAINT admin_audit_action_check,
    ADD CONSTRAINT admin_audit_action_check CHECK (action IN (
        'create_user','update_user','reset_password','revoke_sessions','revoke_session',
        'bootstrap_admin','promote_admin','recover_admin_totp','change_password'
    ));
DROP TRIGGER users_deletion_guard ON users;
DROP FUNCTION guard_account_deletion();
DROP TRIGGER upload_account_cleanup_guard ON upload_operations;
DROP FUNCTION guard_account_cleanup_confirmation();
DROP INDEX upload_account_cleanup_idx;
DROP INDEX folders_owner_deletion_idx;
DROP INDEX files_owner_deletion_idx;
ALTER TABLE upload_operations DROP CONSTRAINT upload_account_cleanup_shape, DROP COLUMN account_cleanup_confirmed;
DROP INDEX users_deletion_due_idx;
ALTER TABLE users DROP CONSTRAINT users_deletion_shape,
    DROP COLUMN deletion_started_at, DROP COLUMN deleted_at, DROP COLUMN deletion_next_at, DROP COLUMN deletion_upload_cursor, DROP COLUMN deletion_file_cursor, DROP COLUMN deletion_folder_cursor, DROP COLUMN deletion_error_code,
    ALTER COLUMN email SET NOT NULL;
