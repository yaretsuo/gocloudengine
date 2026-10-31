-- Quota accounting now includes trashed files: space is only returned after
-- the janitor physically removes the row and the object. Replace the partial
-- index with a full one so SUM(size) does not scan the whole files table.
DROP INDEX IF EXISTS files_owner_quota_idx;
CREATE INDEX files_owner_quota_idx ON files (owner_id) INCLUDE (size);
