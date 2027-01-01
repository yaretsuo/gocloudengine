-- Preserve append-only audit entries and all durable credential bindings.
DO $$ BEGIN
    IF EXISTS (SELECT FROM personal_api_keys)
        OR EXISTS (SELECT FROM upload_operations WHERE api_key_id IS NOT NULL)
        OR EXISTS (SELECT FROM version_actions WHERE api_key_id IS NOT NULL)
        OR EXISTS (SELECT FROM admin_audit WHERE api_key_id IS NOT NULL) THEN
        RAISE EXCEPTION 'cannot downgrade after personal API key use';
    END IF;
END $$;
DROP TRIGGER invalidate_keys ON users;
DROP FUNCTION invalidate_user_keys();
DROP TABLE personal_api_keys;
DROP FUNCTION record_key_change();
DROP TRIGGER upload_key_guard ON upload_operations;
DROP FUNCTION protect_upload_key();
ALTER TABLE upload_operations DROP COLUMN api_key_id;
ALTER TABLE version_actions DROP COLUMN api_key_id;
ALTER TABLE admin_audit DROP COLUMN api_key_id, DROP COLUMN api_key_permissions,
    DROP CONSTRAINT admin_audit_action_check,
    ADD CONSTRAINT admin_audit_action_check CHECK (action IN (
        'create_user','update_user','reset_password','revoke_sessions','revoke_session',
        'bootstrap_admin','promote_admin','recover_admin_totp','change_password','delete_user'
    ));
