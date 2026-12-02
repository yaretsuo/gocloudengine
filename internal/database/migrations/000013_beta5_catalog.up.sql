-- Offline rollout under the existing bounded migration lock.
CREATE EXTENSION IF NOT EXISTS pg_trgm WITH SCHEMA public;

CREATE INDEX files_live_name_trgm_idx ON files USING gin (lower(name) public.gin_trgm_ops)
    WHERE deleted_at IS NULL;
CREATE INDEX folders_live_name_trgm_idx ON folders USING gin (lower(name) public.gin_trgm_ops)
    WHERE deleted_at IS NULL;
CREATE INDEX folders_live_owner_created_idx ON folders(owner_id, created_at DESC, id DESC)
    WHERE deleted_at IS NULL;

ALTER TABLE files ADD COLUMN trash_root_id uuid,
    ADD COLUMN trash_path text,
    ADD COLUMN purge_started boolean NOT NULL DEFAULT false;
ALTER TABLE folders ADD COLUMN trash_root_id uuid,
    ADD COLUMN trash_path text,
    ADD COLUMN purge_started boolean NOT NULL DEFAULT false;

CREATE INDEX files_trash_owner_deleted_idx ON files(owner_id, deleted_at DESC, id DESC)
    WHERE deleted_at IS NOT NULL;
CREATE INDEX folders_trash_owner_deleted_idx ON folders(owner_id, deleted_at DESC, id DESC)
    WHERE deleted_at IS NOT NULL;
