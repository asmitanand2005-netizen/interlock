-- The create-index migration, written the safe way.
CREATE INDEX CONCURRENTLY orders_user_id ON orders (user_id);
