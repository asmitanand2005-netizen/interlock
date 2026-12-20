-- The hold-one-wait-on-another migration, written the safe way.
SET lock_timeout = '2s';
ALTER TABLE orders ADD COLUMN region text;
ALTER TABLE customers ADD COLUMN region text;
