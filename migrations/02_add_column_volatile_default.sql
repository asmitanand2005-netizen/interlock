-- The add-column-volatile-default migration, written the safe way.
SET lock_timeout = '2s';
ALTER TABLE orders ADD COLUMN created_at timestamptz;
ALTER TABLE orders ALTER COLUMN created_at SET DEFAULT clock_timestamp();
UPDATE orders SET created_at = '2024-01-01 00:00:00+00' WHERE created_at IS NULL AND id BETWEEN 1 AND 500;
UPDATE orders SET created_at = '2024-01-01 00:00:00+00' WHERE created_at IS NULL AND id BETWEEN 501 AND 1500;
