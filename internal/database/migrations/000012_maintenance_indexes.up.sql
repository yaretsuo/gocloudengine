-- Offline rollout, under the existing bounded migration/advisory-lock policy.
-- Full FK coverage includes deleted rows, unlike the old live-only indexes.
CREATE INDEX folders_parent_all_idx ON folders(parent_id);
CREATE INDEX files_folder_all_idx ON files(folder_id);
CREATE INDEX folders_deleted_idx ON folders(deleted_at,id) WHERE deleted_at IS NOT NULL;
-- Preserve the old index name/prefix; add deterministic keyset tie breaking.
DROP INDEX files_deleted_idx;
CREATE INDEX files_deleted_idx ON files(deleted_at,id) WHERE deleted_at IS NOT NULL;
