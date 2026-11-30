-- Sample data for lode on Postgres (`make seed`, run by `make it`).
-- Idempotent: drops and recreates everything it owns. Deterministic values
-- (no random(), no now()) so integration tests can rely on them.
--
-- public     users, orders, order_items (composite key), events_log (no
--            primary key, control characters), wide_table (50 columns),
--            "Order Archive" (identifiers that need quoting), v_order_totals
--            (view)
-- analytics  daily_stats (key with INCLUDE columns), sessions (uuid key,
--            foreign key into public), mv_status_counts (materialised
--            view), remote_orders (foreign table via postgres_fdw)

\set ON_ERROR_STOP on
SET client_min_messages = warning;

DROP SCHEMA IF EXISTS analytics CASCADE;
DROP SERVER IF EXISTS lode_loopback CASCADE;
DROP VIEW IF EXISTS public.v_order_totals;
DROP TABLE IF EXISTS public.order_items, public.orders, public.users, public.events_log,
    public.wide_table, public."Order Archive" CASCADE;

CREATE TABLE public.users (
    id         bigserial PRIMARY KEY,
    email      text NOT NULL UNIQUE,
    name       text,
    created_at timestamptz NOT NULL DEFAULT now(),
    profile    jsonb,
    avatar     bytea,
    is_active  boolean NOT NULL DEFAULT true,
    balance    numeric(12, 2) DEFAULT 0,
    tags       text[],
    last_login timestamp,
    birthday   date
);

INSERT INTO public.users (email, name, created_at, profile, avatar, is_active, balance, tags, last_login, birthday)
SELECT 'user' || g || '@example.com',
       CASE WHEN g % 7 = 0 THEN NULL ELSE 'User ' || g END,
       timestamptz '2026-01-01 00:00:00+00' + make_interval(hours => g),
       CASE WHEN g % 5 = 0 THEN NULL
            ELSE jsonb_build_object('plan', CASE WHEN g % 3 = 0 THEN 'pro' ELSE 'free' END,
                                    'age', 20 + g % 40, 'langs', jsonb_build_array('en', 'de'))
       END,
       CASE g % 4 WHEN 0 THEN decode(md5(g::text), 'hex')
                  WHEN 1 THEN convert_to('avatar-' || g, 'UTF8') END,
       g % 10 <> 0,
       round(g * 13.37, 2),
       ARRAY['tag' || g % 3, 'tag' || g % 5],
       CASE WHEN g % 6 = 0 THEN NULL ELSE timestamp '2026-06-01 12:00:00' + make_interval(mins => g) END,
       date '1980-01-01' + g * 37
FROM generate_series(1, 120) AS g;

CREATE TABLE public.orders (
    id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    user_id    bigint NOT NULL REFERENCES public.users (id),
    status     text NOT NULL DEFAULT 'pending',
    total      numeric(10, 2),
    created_at timestamptz NOT NULL DEFAULT now(),
    meta       json
);
CREATE INDEX orders_user_id_idx ON public.orders (user_id);
CREATE INDEX orders_status_created_idx ON public.orders (status, created_at);

INSERT INTO public.orders (user_id, status, total, created_at, meta)
SELECT 1 + g % 120,
       (ARRAY['pending', 'paid', 'shipped', 'cancelled'])[1 + g % 4],
       CASE WHEN g % 11 = 0 THEN NULL ELSE round(g * 3.21, 2) END,
       timestamptz '2026-02-01 00:00:00+00' + make_interval(mins => g * 17),
       json_build_object('source', CASE WHEN g % 2 = 0 THEN 'web' ELSE 'app' END, 'items', 1 + g % 3)
FROM generate_series(1, 250) AS g;

CREATE TABLE public.order_items (
    order_id bigint NOT NULL REFERENCES public.orders (id) ON DELETE CASCADE,
    line_no  integer NOT NULL,
    sku      text NOT NULL,
    qty      integer NOT NULL CHECK (qty > 0),
    price    numeric(10, 2) NOT NULL,
    PRIMARY KEY (order_id, line_no)
);

INSERT INTO public.order_items (order_id, line_no, sku, qty, price)
SELECT o, l, 'SKU-' || lpad(((o * 7 + l) % 97)::text, 3, '0'), 1 + (o + l) % 4, round((o % 50) * 1.5 + l, 2)
FROM generate_series(1, 250) AS o, generate_series(1, 3) AS l
WHERE l <= 1 + o % 3;

-- No primary key: the Data view pages it with OFFSET.
CREATE TABLE public.events_log (
    at      timestamptz NOT NULL,
    level   text NOT NULL,
    message text,
    payload jsonb
);

INSERT INTO public.events_log (at, level, message, payload)
SELECT timestamptz '2026-03-01 00:00:00+00' + make_interval(secs => g * 30),
       (ARRAY['debug', 'info', 'warn', 'error'])[1 + g % 4],
       CASE WHEN g % 9 = 0 THEN NULL
            WHEN g % 10 = 0 THEN E'multi-line\nmessage\twith tab ' || g
            WHEN g % 25 = 0 THEN E'escape \x1b[31mred\x1b[0m ' || g
            ELSE 'event ' || g END,
       CASE WHEN g % 3 = 0 THEN jsonb_build_object('n', g, 'ok', g % 2 = 0, 'nested', jsonb_build_object('k', 'v')) END
FROM generate_series(1, 230) AS g;

-- 50 columns of mixed types for horizontal scrolling.
DO $$
DECLARE
    defs text := '';
    vals text := '';
    col  text;
BEGIN
    FOR i IN 2..50 LOOP
        col := format('col_%s', lpad(i::text, 2, '0'));
        CASE i % 5
            WHEN 0 THEN
                defs := defs || format(', %I integer', col);
                vals := vals || format(', g * %s', i);
            WHEN 1 THEN
                defs := defs || format(', %I text', col);
                vals := vals || format(', CASE WHEN (g + %s) %% 7 = 0 THEN NULL ELSE ''value '' || g || ''/'' || %s END', i, i);
            WHEN 2 THEN
                defs := defs || format(', %I numeric(10, 2)', col);
                vals := vals || format(', round(g * %s / 3.0, 2)', i);
            WHEN 3 THEN
                defs := defs || format(', %I timestamptz', col);
                vals := vals || format(', timestamptz ''2026-01-01 00:00:00+00'' + make_interval(hours => g * %s)', i);
            ELSE
                defs := defs || format(', %I boolean', col);
                vals := vals || format(', (g + %s) %% 2 = 0', i);
        END CASE;
    END LOOP;
    EXECUTE 'CREATE TABLE public.wide_table (id integer PRIMARY KEY' || defs || ')';
    EXECUTE 'INSERT INTO public.wide_table SELECT g' || vals || ' FROM generate_series(1, 40) AS g';
END $$;

-- Identifiers that need quoting.
CREATE TABLE public."Order Archive" (
    "Order ID"  bigint PRIMARY KEY,
    "select"    text,
    archived_on date
);
INSERT INTO public."Order Archive" VALUES (1, 'first', '2026-01-31'), (2, NULL, '2026-02-28'), (3, 'it''s "quoted"', NULL);

CREATE VIEW public.v_order_totals AS
SELECT u.id AS user_id, u.email, count(o.id) AS orders, sum(o.total) AS total
FROM public.users u
LEFT JOIN public.orders o ON o.user_id = u.id
GROUP BY u.id, u.email;

CREATE SCHEMA analytics;

-- A primary key with INCLUDE columns: only "day" is the key.
CREATE TABLE analytics.daily_stats (
    day          date,
    orders       integer NOT NULL,
    revenue      numeric(12, 2),
    refreshed_at timestamp,
    PRIMARY KEY (day) INCLUDE (orders)
);

INSERT INTO analytics.daily_stats
SELECT date '2026-01-01' + g, 10 + g % 13, round(g * 101.5, 2),
       CASE WHEN g % 4 = 0 THEN NULL ELSE timestamp '2026-04-01 06:00:00' + make_interval(days => g) END
FROM generate_series(0, 59) AS g;

CREATE TABLE analytics.sessions (
    id         uuid PRIMARY KEY,
    user_id    bigint REFERENCES public.users (id),
    started_at timestamptz NOT NULL,
    duration   interval,
    client     inet,
    data       jsonb
);

INSERT INTO analytics.sessions
SELECT md5('session' || g)::uuid,
       CASE WHEN g % 8 = 0 THEN NULL ELSE 1 + g % 120 END,
       timestamptz '2026-05-01 00:00:00+00' + make_interval(mins => g * 5),
       make_interval(secs => g * 11),
       ('10.0.' || g % 4 || '.' || g % 250)::inet,
       jsonb_build_object('pages', g % 9, 'ua', 'test-agent')
FROM generate_series(1, 150) AS g;

CREATE MATERIALIZED VIEW analytics.mv_status_counts AS
SELECT status, count(*) AS orders FROM public.orders GROUP BY status;

-- A foreign table, for the DDL view (no user mapping: it is not readable).
CREATE EXTENSION IF NOT EXISTS postgres_fdw;
CREATE SERVER lode_loopback FOREIGN DATA WRAPPER postgres_fdw OPTIONS (dbname 'lode');
CREATE FOREIGN TABLE analytics.remote_orders (id bigint NOT NULL, status text)
    SERVER lode_loopback OPTIONS (schema_name 'public', table_name 'orders');

-- Partitions, inheritance, UNLOGGED and COLLATE, for the reconstructed DDL.
CREATE TABLE analytics.events_parted (
    id   bigint NOT NULL,
    day  date NOT NULL,
    note text COLLATE "C"
) PARTITION BY RANGE (day);
CREATE TABLE analytics.events_parted_2026_01 PARTITION OF analytics.events_parted
    FOR VALUES FROM ('2026-01-01') TO ('2026-02-01');
CREATE TABLE analytics.events_parted_rest PARTITION OF analytics.events_parted DEFAULT;
CREATE INDEX events_parted_day_idx ON analytics.events_parted (day);
INSERT INTO analytics.events_parted
SELECT g, date '2026-01-01' + g, 'note ' || g FROM generate_series(1, 40) AS g;

CREATE UNLOGGED TABLE analytics.cache_entries (
    key   text COLLATE "C" PRIMARY KEY,
    value jsonb
);

CREATE TABLE analytics.base_items (
    id   bigint PRIMARY KEY,
    name text NOT NULL CHECK (name <> '')
);
CREATE TABLE analytics.special_items (discount numeric(5, 2)) INHERITS (analytics.base_items);

ANALYZE;
