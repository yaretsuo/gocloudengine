DROP INDEX folders_trash_owner_deleted_idx, files_trash_owner_deleted_idx;
ALTER TABLE folders DROP COLUMN purge_started, DROP COLUMN trash_path, DROP COLUMN trash_root_id;
ALTER TABLE files DROP COLUMN purge_started, DROP COLUMN trash_path, DROP COLUMN trash_root_id;
DROP INDEX folders_live_owner_created_idx, folders_live_name_trgm_idx, files_live_name_trgm_idx;
-- pg_trgm can predate this migration and be shared by other applications.
