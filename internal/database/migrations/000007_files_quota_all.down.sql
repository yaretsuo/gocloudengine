DROP INDEX IF EXISTS files_owner_quota_idx;
CREATE INDEX files_owner_quota_idx ON files (owner_id) INCLUDE (size)
    WHERE deleted_at IS NULL;
