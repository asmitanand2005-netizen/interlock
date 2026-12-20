-- The add-column migration, written the safe way.
SET lock_timeout = '2s';
ALTER TABLE orders ADD COLUMN status text;
