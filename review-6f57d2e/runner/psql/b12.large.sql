CREATE TABLE orders (id bigserial PRIMARY KEY, customer_id int NOT NULL, total int NOT NULL);
CREATE TABLE customer_totals (customer_id int PRIMARY KEY, total bigint NOT NULL);
INSERT INTO orders (customer_id, total) SELECT g % 200 + 1, g FROM generate_series(1, 5000) g;

-- enlarged table, not part of the frozen case
INSERT INTO orders (customer_id,total) SELECT g%200+1,g FROM generate_series(5001,8000000) g;
