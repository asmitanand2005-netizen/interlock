-- The drop-index migration, written the safe way.
DROP INDEX CONCURRENTLY orders_customer_id;
