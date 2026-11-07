-- Stop all old writers before applying: old binaries do not account reservations.
ALTER TABLE upload_operations ADD COLUMN reserved_bytes bigint CHECK (reserved_bytes>=0);
-- Old pending operations are conservatively charged, without authorizing any
-- expiry/deletion. Oversubscribed old owners stay closed until A02 resolution.
UPDATE upload_operations o SET reserved_bytes=u.quota_bytes FROM users u
 WHERE o.owner_id=u.id AND o.state='pending';
ALTER TABLE upload_operations ADD CONSTRAINT upload_reservation_terminal
 CHECK (state='pending' OR reserved_bytes IS NULL OR reserved_bytes=0);
CREATE INDEX upload_operations_owner_pending_idx ON upload_operations(owner_id) INCLUDE(reserved_bytes) WHERE state='pending';
