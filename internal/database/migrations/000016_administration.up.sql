ALTER TABLE users
    ADD COLUMN role text NOT NULL DEFAULT 'user' CHECK (role IN ('admin', 'user')),
    ADD COLUMN blocked_at timestamptz,
    ADD COLUMN password_change_required boolean NOT NULL DEFAULT false;

CREATE INDEX users_active_admin_idx ON users (id)
    WHERE role = 'admin' AND blocked_at IS NULL;

-- Audit identities survive deletion of the corresponding accounts and sessions.
CREATE TABLE admin_audit (
    id uuid PRIMARY KEY,
    occurred_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    source text NOT NULL CHECK (source IN ('web', 'cli', 'setup')),
    actor_id uuid,
    target_id uuid NOT NULL,
    action text NOT NULL CHECK (action IN (
        'create_user', 'update_user', 'reset_password', 'revoke_sessions',
        'revoke_session', 'bootstrap_admin', 'promote_admin', 'recover_admin_totp'
    )),
    old_email text,
    new_email text,
    old_role text CHECK (old_role IN ('admin', 'user')),
    new_role text CHECK (new_role IN ('admin', 'user')),
    old_blocked boolean,
    new_blocked boolean,
    old_quota_bytes bigint CHECK (old_quota_bytes >= -1),
    new_quota_bytes bigint CHECK (new_quota_bytes >= -1),
    family_id uuid,
    CHECK ((action = 'revoke_session') = (family_id IS NOT NULL))
);

CREATE INDEX admin_audit_cursor_idx ON admin_audit (occurred_at DESC, id DESC);
CREATE INDEX admin_audit_target_idx ON admin_audit (target_id, occurred_at DESC, id DESC);
CREATE INDEX admin_audit_actor_idx ON admin_audit (actor_id, occurred_at DESC, id DESC)
    WHERE actor_id IS NOT NULL;
CREATE INDEX admin_audit_action_idx ON admin_audit (action, occurred_at DESC, id DESC);

CREATE TABLE admin_confirmations (
    token_hash bytea PRIMARY KEY CHECK (octet_length(token_hash) = 32),
    admin_id uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    family_id uuid NOT NULL,
    security_version bigint NOT NULL CHECK (security_version > 0),
    expires_at timestamptz NOT NULL,
    request_hmac bytea NOT NULL CHECK (octet_length(request_hmac) = 32)
);

CREATE INDEX admin_confirmations_expiry_idx ON admin_confirmations (expires_at);
CREATE INDEX admin_confirmations_admin_idx ON admin_confirmations (admin_id);

REVOKE ALL ON admin_audit, admin_confirmations FROM PUBLIC;

-- B4 locks users before refresh rows. A caller may explicitly bump the
-- version to revoke all families, including in an UPDATE changing credentials.
CREATE OR REPLACE FUNCTION guard_security_change() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.otp_secret IS DISTINCT FROM OLD.otp_secret
        OR NEW.password_hash IS DISTINCT FROM OLD.password_hash
        OR NEW.email IS DISTINCT FROM OLD.email
        OR NEW.role IS DISTINCT FROM OLD.role
        OR (NEW.blocked_at IS NULL) <> (OLD.blocked_at IS NULL)
        OR NEW.security_version IS DISTINCT FROM OLD.security_version
    THEN
        NEW.security_version := OLD.security_version + 1;
        NEW.otp_secret_pending := NULL;
        NEW.otp_pending_until := NULL;
        UPDATE refresh_tokens SET revoked_at = clock_timestamp()
            WHERE user_id = OLD.id AND revoked_at IS NULL;
    END IF;
    RETURN NEW;
END;
$$;
CREATE OR REPLACE TRIGGER users_security_change
    BEFORE UPDATE OF otp_secret, password_hash, email, role, blocked_at, security_version ON users
    FOR EACH ROW EXECUTE FUNCTION guard_security_change();
REVOKE ALL ON FUNCTION guard_security_change() FROM PUBLIC;

-- The SQL-standard body binds the audit table when the migration runs.
-- Compute one cutoff from the database clock and cap every invocation.
CREATE FUNCTION prune_admin_audit(retention_microseconds bigint, batch_size integer)
RETURNS integer
LANGUAGE sql SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
BEGIN ATOMIC
    WITH expired AS (
        SELECT id FROM admin_audit
        WHERE occurred_at < CASE WHEN retention_microseconds > 0 THEN
            transaction_timestamp() - retention_microseconds * interval '1 microsecond'
        END
        ORDER BY occurred_at, id
        LIMIT LEAST(GREATEST(batch_size, 0), 1000)
        FOR UPDATE SKIP LOCKED
    ), deleted AS (
        DELETE FROM admin_audit AS audit USING expired
        WHERE audit.id = expired.id
        RETURNING audit.id
    )
    SELECT count(*)::integer FROM deleted;
END;

REVOKE ALL ON FUNCTION prune_admin_audit(bigint, integer) FROM PUBLIC;
