-- Two-phase TOTP enrollment. The candidate secret lives in
-- otp_secret_pending until the user proves possession of it; only the active
-- otp_secret is checked at login.
ALTER TABLE users RENAME COLUMN otp_secret TO otp_secret_pending;
ALTER TABLE users ADD COLUMN otp_secret text;

-- Existing secrets were already active before the split. Promote them instead
-- of silently disabling two-factor authentication for current accounts.
UPDATE users
SET otp_secret = otp_secret_pending,
    otp_secret_pending = NULL
WHERE otp_secret_pending IS NOT NULL;
