-- The original journal file_id remains the immutable physical identity.
ALTER TABLE upload_operations
    ADD COLUMN replace_file_id uuid,
    ADD COLUMN expected_generation bigint,
    ADD CONSTRAINT replacement_intent CHECK (
        (replace_file_id IS NULL AND expected_generation IS NULL) OR
        (replace_file_id IS NOT NULL AND session_request_id IS NOT NULL AND
         expected_generation IS NOT NULL AND expected_generation > 0 AND folder_id IS NULL));
CREATE INDEX pending_replacements ON upload_operations(owner_id,replace_file_id)
    WHERE state='pending' AND replace_file_id IS NOT NULL;
CREATE FUNCTION protect_replacement() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF ROW(NEW.replace_file_id,NEW.expected_generation) IS DISTINCT FROM
       ROW(OLD.replace_file_id,OLD.expected_generation) THEN
        RAISE EXCEPTION 'immutable replacement intent' USING ERRCODE='23514';
    END IF;
    RETURN NEW;
END $$;
CREATE TRIGGER replacement_guard BEFORE UPDATE OF replace_file_id,expected_generation ON upload_operations
    FOR EACH ROW EXECUTE FUNCTION protect_replacement();

ALTER TABLE files ADD COLUMN current_version_id uuid,
    ADD COLUMN content_generation bigint NOT NULL DEFAULT 1 CHECK(content_generation>0),
    ADD CONSTRAINT files_owner_identity UNIQUE(owner_id,id);
-- The composite unique constraint covers the schema 19 deletion scan.
DROP INDEX files_owner_deletion_idx;
UPDATE files SET current_version_id=id;
ALTER TABLE files ALTER COLUMN current_version_id SET NOT NULL;

CREATE TABLE file_versions (
    id uuid PRIMARY KEY,
    owner_id uuid NOT NULL,
    file_id uuid NOT NULL,
    storage_key text NOT NULL UNIQUE,
    upload_operation_id uuid UNIQUE REFERENCES upload_operations(id),
    size bigint NOT NULL CHECK(size>=0),
    mime text NOT NULL,
    sha256 bytea NOT NULL CHECK(octet_length(sha256)=32),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    archived_at timestamptz,
    purge_started boolean NOT NULL DEFAULT false,
    cleanup_next_at timestamptz,
    CHECK ((archived_at IS NULL)=(cleanup_next_at IS NULL) AND (NOT purge_started OR archived_at IS NOT NULL)),
    FOREIGN KEY(owner_id,file_id) REFERENCES files(owner_id,id) ON DELETE CASCADE
);
CREATE INDEX versions_owner_file ON file_versions(owner_id,file_id);
CREATE INDEX versions_due ON file_versions(cleanup_next_at,id) WHERE archived_at IS NOT NULL;
INSERT INTO file_versions(id,owner_id,file_id,storage_key,upload_operation_id,size,mime,sha256,created_at)
    SELECT id,owner_id,id,storage_key,upload_operation_id,size,mime,sha256,created_at FROM files;
ALTER TABLE files ADD CONSTRAINT current_version FOREIGN KEY(current_version_id)
    REFERENCES file_versions(id) DEFERRABLE INITIALLY DEFERRED;
CREATE TABLE version_actions (
    owner_id uuid NOT NULL,
    request_id uuid NOT NULL,
    file_id uuid NOT NULL,
    version_id uuid NOT NULL,
    expected_generation bigint NOT NULL,
    restore boolean NOT NULL,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY(owner_id,request_id),
    FOREIGN KEY(owner_id,file_id) REFERENCES files(owner_id,id) ON DELETE CASCADE
);
CREATE INDEX version_actions_file ON version_actions(owner_id,file_id,created_at);

CREATE FUNCTION protect_version() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF OLD.purge_started AND NOT NEW.purge_started OR
        ROW(NEW.id,NEW.owner_id,NEW.file_id,NEW.storage_key,NEW.upload_operation_id,NEW.size,NEW.mime,NEW.sha256,NEW.created_at)
        IS DISTINCT FROM
        ROW(OLD.id,OLD.owner_id,OLD.file_id,OLD.storage_key,OLD.upload_operation_id,OLD.size,OLD.mime,OLD.sha256,OLD.created_at) THEN
        RAISE EXCEPTION 'immutable version' USING ERRCODE='23514';
    END IF;
    RETURN NEW;
END $$;
CREATE TRIGGER version_guard BEFORE UPDATE ON file_versions FOR EACH ROW EXECUTE FUNCTION protect_version();

CREATE FUNCTION initial_version() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO file_versions(id,owner_id,file_id,storage_key,upload_operation_id,size,mime,sha256,created_at)
        VALUES(NEW.id,NEW.owner_id,NEW.id,NEW.storage_key,NEW.upload_operation_id,NEW.size,NEW.mime,NEW.sha256,NEW.created_at);
    RETURN NULL;
END $$;
CREATE TRIGGER initial_version AFTER INSERT ON files FOR EACH ROW EXECUTE FUNCTION initial_version();

-- Only the pointer can be changed. All current metadata is derived in the
-- same statement. The owner row is locked before the file by every writer.
CREATE FUNCTION project_version() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    v file_versions;
    ts timestamptz := clock_timestamp();
BEGIN
    IF TG_OP='INSERT' THEN
        NEW.current_version_id := NEW.id;
        NEW.content_generation := 1;
        RETURN NEW;
    END IF;
    IF NEW.deleted_at IS NOT NULL AND OLD.deleted_at IS NULL THEN
        UPDATE upload_operations SET state='aborted',failure_code='target_deleted',reserved_bytes=0,
            updated_at=ts,completed_at=ts,cleanup_next_at=ts
            WHERE owner_id=OLD.owner_id AND replace_file_id=OLD.id AND state='pending';
    END IF;
    IF NEW.current_version_id=OLD.current_version_id THEN
        IF ROW(NEW.content_generation,NEW.storage_key,NEW.upload_operation_id,NEW.size,NEW.mime,NEW.sha256)
            IS DISTINCT FROM ROW(OLD.content_generation,OLD.storage_key,OLD.upload_operation_id,OLD.size,OLD.mime,OLD.sha256) THEN
            RAISE EXCEPTION 'immutable current content' USING ERRCODE='23514';
        END IF;
        RETURN NEW;
    END IF;
    SELECT * INTO STRICT v FROM file_versions WHERE id=NEW.current_version_id
        AND owner_id=OLD.owner_id AND file_id=OLD.id AND NOT purge_started
        AND archived_at>ts-interval '30 days' AND OLD.deleted_at IS NULL AND NEW.deleted_at IS NULL FOR UPDATE;
    UPDATE file_versions SET archived_at=ts,cleanup_next_at=ts+interval '30 days' WHERE id=OLD.current_version_id;
    UPDATE file_versions SET archived_at=NULL,cleanup_next_at=NULL WHERE id=v.id;
    UPDATE file_versions SET purge_started=true,cleanup_next_at=ts WHERE id IN (
        SELECT id FROM (SELECT id,row_number() OVER(ORDER BY archived_at DESC,id DESC) AS pos
          FROM file_versions WHERE owner_id=OLD.owner_id AND file_id=OLD.id
            AND archived_at IS NOT NULL AND NOT purge_started) ranked WHERE pos>10);
    DELETE FROM shares WHERE file_id=OLD.id;
    NEW.content_generation := OLD.content_generation+1;
    NEW.modified_at := ts;
    NEW.storage_key := v.storage_key;
    NEW.upload_operation_id := v.upload_operation_id;
    NEW.size := v.size;
    NEW.mime := v.mime;
    NEW.sha256 := v.sha256;
    RETURN NEW;
END $$;
CREATE TRIGGER project_version BEFORE INSERT OR UPDATE OF current_version_id,content_generation,
    storage_key,upload_operation_id,size,mime,sha256,deleted_at ON files
    FOR EACH ROW EXECUTE FUNCTION project_version();

CREATE FUNCTION validate_version() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF EXISTS (SELECT 1 FROM file_versions v JOIN files f ON f.id=v.file_id
        WHERE v.id=NEW.id AND ((v.archived_at IS NULL)<>(f.current_version_id=v.id))) THEN
        RAISE EXCEPTION 'invalid current version' USING ERRCODE='23514';
    END IF;
    RETURN NULL;
END $$;
CREATE CONSTRAINT TRIGGER validate_version AFTER INSERT OR UPDATE ON file_versions
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION validate_version();
CREATE INDEX version_slots ON file_versions(owner_id,file_id) WHERE archived_at IS NOT NULL;
