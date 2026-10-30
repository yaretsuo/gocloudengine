CREATE TABLE folders (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    owner_id   uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    parent_id  uuid REFERENCES folders (id) ON DELETE CASCADE,
    name       text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    deleted_at timestamptz,

    CONSTRAINT folders_name_len CHECK (char_length(name) BETWEEN 1 AND 255),
    CONSTRAINT folders_no_self_parent CHECK (id <> parent_id)
);

CREATE INDEX folders_owner_parent_idx ON folders (owner_id, parent_id)
    WHERE deleted_at IS NULL;

-- NULL parent_id would make a plain UNIQUE constraint accept duplicate root
-- folders, so the expression index coalesces it to the zero UUID.
CREATE UNIQUE INDEX folders_unique_name_idx
    ON folders (owner_id, COALESCE(parent_id, '00000000-0000-0000-0000-000000000000'::uuid), lower(name))
    WHERE deleted_at IS NULL;

CREATE TABLE files (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    owner_id    uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    folder_id   uuid REFERENCES folders (id) ON DELETE SET NULL,
    name        text NOT NULL,
    size        bigint NOT NULL,
    mime        text NOT NULL,
    sha256      bytea NOT NULL,
    storage_key text NOT NULL,
    created_at  timestamptz NOT NULL DEFAULT now(),
    deleted_at  timestamptz,

    CONSTRAINT files_name_len CHECK (char_length(name) BETWEEN 1 AND 255),
    CONSTRAINT files_size_nonnegative CHECK (size >= 0),
    CONSTRAINT files_sha256_len CHECK (octet_length(sha256) = 32)
);

CREATE UNIQUE INDEX files_storage_key_key ON files (storage_key);
CREATE INDEX files_owner_created_idx ON files (owner_id, created_at DESC, id DESC)
    WHERE deleted_at IS NULL;
CREATE INDEX files_folder_created_idx ON files (folder_id, created_at DESC, id DESC)
    WHERE deleted_at IS NULL;
CREATE INDEX files_owner_quota_idx ON files (owner_id) INCLUDE (size)
    WHERE deleted_at IS NULL;
CREATE INDEX files_deleted_idx ON files (deleted_at)
    WHERE deleted_at IS NOT NULL;
