CREATE TABLE accounts (id int PRIMARY KEY, email text NOT NULL, email_lower text);
INSERT INTO accounts (id, email) SELECT g, 'User' || g || '@Example.com' FROM generate_series(1, 3000) g;
