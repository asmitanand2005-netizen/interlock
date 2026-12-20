-- The two-ddls-one-transaction migration, written the safe way.
SET lock_timeout = '2s';
ALTER TABLE orders ADD COLUMN region text;
ALTER TABLE orders ADD COLUMN channel text;
