CREATE EXTENSION IF NOT EXISTS pg_stat_statements;
CREATE TABLE customers(id bigserial primary key,name text not null,email text not null,region text,tier text);
INSERT INTO customers(name,email,region,tier) SELECT 'Customer '||g,'c'||g||'@example.com',(array['us','eu','apac'])[1+g%3],(array['free','pro'])[1+g%2] FROM generate_series(1,20000)g;
CREATE TABLE orders(id bigserial primary key,customer_id bigint not null,status text not null,total_cents int,created_at timestamptz) WITH (autovacuum_enabled=false);
INSERT INTO orders(customer_id,status,total_cents,created_at) SELECT 1+(random()*19999)::int,(array['new','paid','shipped','cancelled'])[1+g%4],(random()*20000)::int,now()-random()*interval '200 days' FROM generate_series(1,400000)g;
CREATE INDEX idx_orders_status_a ON orders(status); CREATE INDEX idx_orders_status_b ON orders(status);
CREATE TABLE order_items(id serial primary key,order_id bigint,sku text,qty int);
INSERT INTO order_items(order_id,sku,qty) SELECT 1+(random()*399999)::int,'SKU'||(g%500),1+g%5 FROM generate_series(1,500000)g;
CREATE TABLE events(id bigserial primary key,payload jsonb,created_at timestamptz default now());
INSERT INTO events(payload) SELECT jsonb_build_object('type',(array['click','view','buy'])[1+g%3],'user',g%5000) FROM generate_series(1,150000)g;
CREATE TABLE tickets(id serial primary key, subject text);
INSERT INTO tickets(subject) SELECT 'Help '||g FROM generate_series(1,1000)g;
SELECT setval('tickets_id_seq',1900000000);
UPDATE orders SET total_cents=total_cents+1 WHERE id%3=0; DELETE FROM orders o WHERE id%17=0 AND NOT EXISTS(SELECT 1 FROM order_items i WHERE i.order_id=o.id);
-- Validate the same unindexed foreign key after bulk cleanup. Building it earlier
-- would rescan 500,000 child rows for every deleted parent before the journey starts.
ALTER TABLE order_items ADD FOREIGN KEY (order_id) REFERENCES orders(id);
ANALYZE customers;
CREATE ROLE sage_agent NOSUPERUSER LOGIN PASSWORD :'monitor_password';
GRANT pg_monitor TO sage_agent;
CREATE SCHEMA IF NOT EXISTS sage AUTHORIZATION sage_agent;
GRANT SELECT ON ALL SEQUENCES IN SCHEMA public TO sage_agent;
