-- Two-factor authentication (TOTP, RFC 6238 / Google Authenticator compatible).
-- A NULL or empty otp_secret means the account has no second factor enabled.
ALTER TABLE users ADD COLUMN otp_secret text;
