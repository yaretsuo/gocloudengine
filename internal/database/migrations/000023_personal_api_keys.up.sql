CREATE TABLE personal_api_keys (
    id uuid PRIMARY KEY,
    owner_id uuid NOT NULL REFERENCES users(id),
    creation_request_id uuid NOT NULL,
    name text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 80 AND name !~ '[[:cntrl:]]'),
    secret_hash bytea NOT NULL UNIQUE CHECK (octet_length(secret_hash)=32),
    permissions smallint NOT NULL CHECK (permissions BETWEEN 1 AND 15),
    security_version bigint NOT NULL,
    created_at timestamptz NOT NULL DEFAULT statement_timestamp(),
    expires_at timestamptz NOT NULL CHECK (expires_at>created_at AND expires_at<=created_at+interval '8760 hours'),
    last_used_at timestamptz,
    revoked_at timestamptz,
    revocation_reason text CHECK (revocation_reason IN ('owner','security_change','restore')),
    CHECK ((revoked_at IS NULL)=(revocation_reason IS NULL)),
    UNIQUE(owner_id,creation_request_id)
);
CREATE INDEX personal_keys_owner ON personal_api_keys(owner_id,created_at DESC);
CREATE INDEX personal_keys_active ON personal_api_keys(owner_id,expires_at) WHERE revoked_at IS NULL;

-- Terminal journal entries and receipts outlive credential removal.
ALTER TABLE upload_operations ADD COLUMN api_key_id uuid;
CREATE INDEX pending_key_uploads ON upload_operations(api_key_id) WHERE api_key_id IS NOT NULL AND state='pending';
ALTER TABLE version_actions ADD COLUMN api_key_id uuid;
CREATE FUNCTION protect_upload_key() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.api_key_id IS DISTINCT FROM OLD.api_key_id THEN
        RAISE EXCEPTION 'immutable upload credential';
    END IF;
    RETURN NEW;
END $$;
CREATE TRIGGER upload_key_guard BEFORE UPDATE OF api_key_id ON upload_operations
    FOR EACH ROW EXECUTE FUNCTION protect_upload_key();

ALTER TABLE admin_audit ADD COLUMN api_key_id uuid, ADD COLUMN api_key_permissions smallint,
    DROP CONSTRAINT admin_audit_action_check,
    ADD CONSTRAINT admin_audit_action_check CHECK (action IN (
        'create_user','update_user','reset_password','revoke_sessions','revoke_session',
        'bootstrap_admin','promote_admin','recover_admin_totp','change_password','delete_user',
        'create_api_key','revoke_api_key','invalidate_api_key','invalidate_restored_key'
    ));

CREATE FUNCTION record_key_change() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    event text := 'create_api_key';
    actor uuid := NEW.owner_id;
    origin text := 'web';
BEGIN
    IF TG_OP='UPDATE' THEN
        IF (NEW.id,NEW.owner_id,NEW.creation_request_id,NEW.name,NEW.secret_hash,NEW.permissions,
            NEW.security_version,NEW.created_at,NEW.expires_at) IS DISTINCT FROM
           (OLD.id,OLD.owner_id,OLD.creation_request_id,OLD.name,OLD.secret_hash,OLD.permissions,
            OLD.security_version,OLD.created_at,OLD.expires_at) OR OLD.revoked_at IS NOT NULL THEN
            RAISE EXCEPTION 'immutable API credential';
        END IF;
        IF NEW.revoked_at IS NULL THEN RETURN NEW; END IF;
        event := 'revoke_api_key';
        IF NEW.revocation_reason='security_change' THEN
            event := 'invalidate_api_key';
            actor := NULL;
        ELSIF NEW.revocation_reason='restore' THEN
            event := 'invalidate_restored_key';
            origin := 'cli';
            actor := NULL;
        END IF;
        -- Physical reservations remain until the normal storage cleanup confirms removal.
        UPDATE upload_operations SET state='aborted',failure_code='key_revoked',reserved_bytes=0,
            updated_at=clock_timestamp(),completed_at=clock_timestamp(),cleanup_next_at=clock_timestamp()
            WHERE owner_id=NEW.owner_id AND api_key_id=NEW.id AND state='pending';
    END IF;
    INSERT INTO admin_audit(id,source,actor_id,target_id,action,api_key_id,api_key_permissions)
        VALUES(gen_random_uuid(),origin,actor,NEW.owner_id,event,NEW.id,NEW.permissions);
    RETURN NEW;
END $$;
CREATE TRIGGER key_changes AFTER INSERT OR UPDATE ON personal_api_keys
    FOR EACH ROW EXECUTE FUNCTION record_key_change();

-- AFTER observes security_version set by the existing BEFORE security trigger.
CREATE FUNCTION invalidate_user_keys() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    UPDATE personal_api_keys SET revoked_at=clock_timestamp(),revocation_reason='security_change'
        WHERE owner_id=NEW.id AND revoked_at IS NULL;
    IF NEW.deletion_started_at IS NOT NULL THEN
        DELETE FROM personal_api_keys WHERE owner_id=NEW.id;
    END IF;
    RETURN NEW;
END $$;
CREATE TRIGGER invalidate_keys AFTER UPDATE ON users FOR EACH ROW
    WHEN (OLD.security_version IS DISTINCT FROM NEW.security_version OR
          (NEW.password_change_required AND NOT OLD.password_change_required) OR
          OLD.deletion_started_at IS DISTINCT FROM NEW.deletion_started_at)
    EXECUTE FUNCTION invalidate_user_keys();
REVOKE ALL ON FUNCTION invalidate_user_keys(),record_key_change(),protect_upload_key() FROM PUBLIC;
