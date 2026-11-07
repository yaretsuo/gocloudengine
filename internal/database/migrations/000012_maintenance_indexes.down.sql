DROP INDEX folders_parent_all_idx;
DROP INDEX files_folder_all_idx;
DROP INDEX folders_deleted_idx;
DROP INDEX files_deleted_idx;
CREATE INDEX files_deleted_idx ON files(deleted_at) WHERE deleted_at IS NOT NULL;
