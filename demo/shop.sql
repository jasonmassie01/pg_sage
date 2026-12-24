\set ON_ERROR_STOP on
\getenv monitor_password SAGE_DEMO_LOGIN
CREATE EXTENSION pg_stat_statements;
CREATE ROLE sage_agent LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE PASSWORD :'monitor_password';
\unset monitor_password
GRANT pg_monitor TO sage_agent;
CREATE SCHEMA sage AUTHORIZATION sage_agent;
CREATE ROLE shop_owner NOLOGIN;
GRANT USAGE, CREATE ON SCHEMA public TO shop_owner;
SET ROLE shop_owner;
CREATE TABLE customers(id bigserial PRIMARY KEY, name text NOT NULL);
INSERT INTO customers(name) SELECT 'Customer ' || g FROM generate_series(1,20000) g;
CREATE TABLE orders(
 id bigserial PRIMARY KEY, customer_id bigint NOT NULL, status text NOT NULL,
 total_cents integer, created_at timestamptz
);
INSERT INTO orders(customer_id,status,total_cents,created_at)
 SELECT 1+(g%20000), (ARRAY['new','paid','shipped','cancelled'])[1+g%4],
 (g*11)%20000, now()-interval '1 hour'*(g%4800)
 FROM generate_series(1,400000) g;
CREATE INDEX idx_orders_status_a ON orders(status);
CREATE INDEX idx_orders_status_b ON orders(status);
CREATE TABLE order_items(
 id serial PRIMARY KEY, order_id bigint REFERENCES orders(id), sku text, qty integer
);
INSERT INTO order_items(order_id,sku,qty)
 SELECT 1+(g%400000), 'SKU'||(g%500), 1+g%5 FROM generate_series(1,500000) g;
CREATE TABLE tickets(id serial PRIMARY KEY, subject text);
INSERT INTO tickets(subject) SELECT 'Help '||g FROM generate_series(1,1000) g;
SELECT setval('tickets_id_seq',1900000000);
GRANT SELECT ON ALL SEQUENCES IN SCHEMA public TO sage_agent;
ANALYZE customers;
ANALYZE orders;
ANALYZE order_items;
ANALYZE tickets;
RESET ROLE;
