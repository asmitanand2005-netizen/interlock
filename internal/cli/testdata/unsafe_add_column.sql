-- The add-column migration as it was before the fix: no lock_timeout.
ALTER TABLE orders ADD COLUMN status text;
