ALTER TABLE files ADD COLUMN starred_at timestamptz;
ALTER TABLE folders ADD COLUMN starred_at timestamptz;

CREATE INDEX files_starred_idx ON files (owner_id, starred_at DESC, id DESC)
    WHERE deleted_at IS NULL AND starred_at IS NOT NULL;
CREATE INDEX folders_starred_idx ON folders (owner_id, starred_at DESC, id DESC)
    WHERE deleted_at IS NULL AND starred_at IS NOT NULL;
