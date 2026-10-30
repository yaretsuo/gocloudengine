CREATE TABLE shares (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    file_id    uuid NOT NULL REFERENCES files (id) ON DELETE CASCADE,
    token_hash bytea NOT NULL,
    expires_at timestamptz NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),

    CONSTRAINT shares_token_hash_len CHECK (octet_length(token_hash) = 32)
);

CREATE UNIQUE INDEX shares_token_hash_key ON shares (token_hash);
CREATE INDEX shares_file_idx ON shares (file_id);
CREATE INDEX shares_expires_idx ON shares (expires_at);
