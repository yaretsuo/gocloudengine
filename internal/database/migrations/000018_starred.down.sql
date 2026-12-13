-- Explicit development rollback discards marks. Production restores a paired backup.
ALTER TABLE folders DROP COLUMN starred_at;
ALTER TABLE files DROP COLUMN starred_at;
