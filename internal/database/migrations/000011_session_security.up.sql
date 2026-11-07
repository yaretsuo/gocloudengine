-- Offline auth rollout: invalidate old sessions whose JWTs lack version/MFA.
ALTER TABLE users ADD COLUMN security_version bigint NOT NULL DEFAULT 1 CHECK(security_version>0);
ALTER TABLE users ADD COLUMN otp_last_step bigint CHECK(otp_last_step>=0);
ALTER TABLE users ADD COLUMN otp_pending_until timestamptz;
-- Pending ceremonies from old binaries are not proof of reauthentication.
UPDATE users SET otp_secret_pending=NULL;

ALTER TABLE refresh_tokens ADD COLUMN security_version bigint NOT NULL DEFAULT 0;
ALTER TABLE refresh_tokens ADD COLUMN mfa boolean NOT NULL DEFAULT false;
ALTER TABLE refresh_tokens ADD COLUMN family_expires_at timestamptz;
WITH families AS (SELECT family_id,min(created_at)+interval '30 days' AS deadline FROM refresh_tokens GROUP BY family_id)
 UPDATE refresh_tokens t SET family_expires_at=f.deadline,revoked_at=COALESCE(t.revoked_at,clock_timestamp()) FROM families f WHERE t.family_id=f.family_id;
ALTER TABLE refresh_tokens ALTER COLUMN family_expires_at SET NOT NULL;
CREATE INDEX refresh_tokens_family_expiry_idx ON refresh_tokens(family_expires_at);
CREATE INDEX refresh_tokens_live_family_idx ON refresh_tokens(user_id,family_id) WHERE revoked_at IS NULL;

-- Enforce revocation even if a future caller updates a factor/password through
-- another repository. All auth mutations take users first, then refresh rows.
CREATE FUNCTION guard_security_change() RETURNS trigger LANGUAGE plpgsql AS $$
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
CREATE TRIGGER users_security_change BEFORE UPDATE OF otp_secret,password_hash ON users FOR EACH ROW EXECUTE FUNCTION guard_security_change();
