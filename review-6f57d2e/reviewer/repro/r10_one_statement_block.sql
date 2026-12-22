SET lock_timeout = '2s';
BEGIN;
ALTER TABLE orders ADD COLUMN status text;
COMMIT;
