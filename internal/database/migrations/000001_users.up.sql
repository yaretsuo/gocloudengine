CREATE TABLE users (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    email         text NOT NULL,
    password_hash text NOT NULL,
    quota_bytes   bigint NOT NULL DEFAULT 5368709120 CHECK (quota_bytes >= 0),
    created_at    timestamptz NOT NULL DEFAULT now(),

    CONSTRAINT users_email_normalized CHECK (email = lower(email)),
    CONSTRAINT users_email_nonempty CHECK (email <> '')
);

CREATE UNIQUE INDEX users_email_key ON users (email);
