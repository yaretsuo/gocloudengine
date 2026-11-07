-- Offline rollback only. Rotate JWT_SECRET before starting an old binary: it
-- cannot validate security versions. All refresh sessions require a new login.
UPDATE refresh_tokens SET revoked_at=COALESCE(revoked_at,clock_timestamp());
DROP TRIGGER users_security_change ON users;
DROP FUNCTION guard_security_change();
DROP INDEX refresh_tokens_family_expiry_idx;
DROP INDEX refresh_tokens_live_family_idx;
ALTER TABLE refresh_tokens DROP COLUMN family_expires_at,DROP COLUMN mfa,DROP COLUMN security_version;
ALTER TABLE users DROP COLUMN otp_pending_until,DROP COLUMN otp_last_step,DROP COLUMN security_version;
