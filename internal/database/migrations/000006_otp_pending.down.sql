-- Collapse the two-phase enrollment back into a single column. Prefer the
-- active secret; fall back to an unconfirmed pending secret when no active
-- factor exists.
UPDATE users
SET otp_secret_pending = COALESCE(otp_secret, otp_secret_pending);

ALTER TABLE users DROP COLUMN IF EXISTS otp_secret;
ALTER TABLE users RENAME COLUMN otp_secret_pending TO otp_secret;
