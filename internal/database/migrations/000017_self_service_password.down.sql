-- Keep historical self-service audit events on downgrade while restricting new writes.
ALTER TABLE admin_audit
    DROP CONSTRAINT admin_audit_action_check,
    ADD CONSTRAINT admin_audit_action_check CHECK (action IN (
        'create_user', 'update_user', 'reset_password', 'revoke_sessions',
        'revoke_session', 'bootstrap_admin', 'promote_admin', 'recover_admin_totp'
    )) NOT VALID;
