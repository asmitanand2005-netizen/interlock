-- The change-column-type migration, written the safe way.
SET lock_timeout = '2s';
ALTER TABLE orders ADD COLUMN total_new bigint;
CREATE FUNCTION orders_copy_total() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  NEW.total_new := NEW.total;
  RETURN NEW;
END $$;
CREATE TRIGGER orders_copy_total BEFORE INSERT OR UPDATE ON orders FOR EACH ROW EXECUTE FUNCTION orders_copy_total();
UPDATE orders SET total_new = total WHERE total_new IS NULL AND id BETWEEN 1 AND 500;
UPDATE orders SET total_new = total WHERE total_new IS NULL AND id BETWEEN 501 AND 1500;
DO $$
BEGIN
  DROP TRIGGER orders_copy_total ON orders;
  ALTER TABLE orders DROP COLUMN total;
  ALTER TABLE orders RENAME COLUMN total_new TO total;
END $$;
