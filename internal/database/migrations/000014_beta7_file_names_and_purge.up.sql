-- Keep historic duplicate names. New mutations serialize on the owner row.
CREATE INDEX files_live_owner_folder_name_idx ON files(owner_id, folder_id, lower(name))
    WHERE deleted_at IS NULL;

CREATE INDEX files_purge_queue_idx ON files(deleted_at, id)
    WHERE deleted_at IS NOT NULL AND purge_started;
CREATE INDEX folders_purge_queue_idx ON folders(deleted_at, id)
    WHERE deleted_at IS NOT NULL AND purge_started;
