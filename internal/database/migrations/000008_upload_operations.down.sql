-- Destructive rollback is for development only: drain uploads and preserve the
-- journal before rollback in an environment that has used this protocol.
ALTER TABLE files DROP COLUMN upload_operation_id;
DROP TABLE upload_operations;
DROP FUNCTION guard_upload_operation_update();
