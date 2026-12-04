DROP FUNCTION prune_admin_audit(bigint, integer);
DROP TABLE admin_confirmations;
DROP TABLE admin_audit;

CREATE OR REPLACE FUNCTION guard_security_change() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF NEW.otp_secret IS DISTINCT FROM OLD.otp_secret OR NEW.password_hash IS DISTINCT FROM OLD.password_hash THEN
  NEW.security_version=OLD.security_version+1;
  NEW.otp_secret_pending=NULL;
  NEW.otp_pending_until=NULL;
  UPDATE refresh_tokens SET revoked_at=COALESCE(revoked_at,clock_timestamp()) WHERE user_id=OLD.id AND revoked_at IS NULL;
 END IF;
 RETURN NEW;
END;
$$;
CREATE OR REPLACE TRIGGER users_security_change
    BEFORE UPDATE OF otp_secret, password_hash ON users
    FOR EACH ROW EXECUTE FUNCTION guard_security_change();

DROP INDEX users_active_admin_idx;
ALTER TABLE users DROP COLUMN role, DROP COLUMN blocked_at, DROP COLUMN password_change_required;
