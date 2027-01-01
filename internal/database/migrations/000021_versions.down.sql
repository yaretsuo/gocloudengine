DO $$ BEGIN
    IF EXISTS(SELECT 1 FROM files WHERE content_generation<>1)
       OR EXISTS(SELECT 1 FROM upload_operations WHERE replace_file_id IS NOT NULL) THEN
        RAISE EXCEPTION 'rollback would destroy version history';
    END IF;
END $$;
DROP TRIGGER initial_version ON files;
DROP TRIGGER project_version ON files;
DROP TRIGGER replacement_guard ON upload_operations;
DROP TABLE version_actions;
ALTER TABLE files DROP CONSTRAINT current_version;
DROP TABLE file_versions;
DROP FUNCTION validate_version(),protect_version(),initial_version(),project_version(),protect_replacement();
ALTER TABLE files DROP COLUMN current_version_id,DROP COLUMN content_generation,DROP CONSTRAINT files_owner_identity;
ALTER TABLE upload_operations DROP COLUMN replace_file_id,DROP COLUMN expected_generation;
CREATE INDEX files_owner_deletion_idx ON files(owner_id,id);
