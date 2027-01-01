-- NULL means no recorded change. Search falls back to created_at, including
-- for legacy rows, without rewriting either table or inventing rename history.
ALTER TABLE files ADD COLUMN modified_at timestamptz;
ALTER TABLE folders ADD COLUMN modified_at timestamptz;
