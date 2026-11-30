-- Sample data for lode on MySQL 8 and MariaDB 10.6+ (`make seed`, run by
-- `make it`). Idempotent: drops and recreates everything it owns.
-- Deterministic values so integration tests can rely on them.
--
-- lode            users, orders, order_items (composite key), events_log
--                 (no primary key, control characters), wide_table
--                 (50 columns), `Order Archive` (identifiers that need
--                 quoting), v_order_totals (view)
-- lode_analytics  daily_stats, sessions (BINARY(16) key, foreign key into
--                 lode)

SET NAMES utf8mb4;
DROP DATABASE IF EXISTS lode_analytics;
CREATE DATABASE IF NOT EXISTS lode;
USE lode;

SET FOREIGN_KEY_CHECKS = 0;
DROP VIEW IF EXISTS v_order_totals;
DROP TABLE IF EXISTS order_items, orders, users, events_log, wide_table, `Order Archive`;
SET FOREIGN_KEY_CHECKS = 1;

CREATE TABLE users (
    id           BIGINT AUTO_INCREMENT PRIMARY KEY,
    email        VARCHAR(255) NOT NULL UNIQUE,
    email_domain VARCHAR(255) AS (SUBSTRING_INDEX(email, '@', -1)) VIRTUAL,
    name         VARCHAR(100),
    created_at   DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    profile      JSON,
    avatar       BLOB,
    is_active    TINYINT(1) NOT NULL DEFAULT 1,
    balance      DECIMAL(12, 2) DEFAULT 0,
    tags         VARCHAR(100),
    flags        BIT(4),
    last_login   TIMESTAMP NULL,
    birthday     DATE
);

INSERT INTO users (email, name, created_at, profile, avatar, is_active, balance, tags, flags, last_login, birthday)
WITH RECURSIVE seq (n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM seq WHERE n < 120)
SELECT CONCAT('user', n, '@example.com'),
       CASE WHEN n % 7 = 0 THEN NULL ELSE CONCAT('User ', n) END,
       TIMESTAMP '2026-01-01 00:00:00' + INTERVAL n HOUR,
       CASE WHEN n % 5 = 0 THEN NULL
            ELSE JSON_OBJECT('plan', CASE WHEN n % 3 = 0 THEN 'pro' ELSE 'free' END,
                             'age', 20 + n % 40, 'langs', JSON_ARRAY('en', 'de'))
       END,
       CASE n % 4 WHEN 0 THEN UNHEX(MD5(n)) WHEN 1 THEN CONCAT('avatar-', n) END,
       n % 10 <> 0,
       ROUND(n * 13.37, 2),
       CONCAT('tag', n % 3, ',tag', n % 5),
       n % 16,
       CASE WHEN n % 6 = 0 THEN NULL ELSE TIMESTAMP '2026-06-01 12:00:00' + INTERVAL n MINUTE END,
       DATE '1980-01-01' + INTERVAL (n * 37) DAY
FROM seq;

CREATE TABLE orders (
    id         BIGINT AUTO_INCREMENT PRIMARY KEY,
    user_id    BIGINT NOT NULL,
    status     VARCHAR(20) NOT NULL DEFAULT 'pending',
    total      DECIMAL(10, 2),
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    meta       JSON,
    KEY orders_user_id_idx (user_id),
    KEY orders_status_created_idx (status, created_at),
    CONSTRAINT orders_user_id_fkey FOREIGN KEY (user_id) REFERENCES users (id)
);

INSERT INTO orders (user_id, status, total, created_at, meta)
WITH RECURSIVE seq (n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM seq WHERE n < 250)
SELECT 1 + n % 120,
       ELT(1 + n % 4, 'pending', 'paid', 'shipped', 'cancelled'),
       CASE WHEN n % 11 = 0 THEN NULL ELSE ROUND(n * 3.21, 2) END,
       TIMESTAMP '2026-02-01 00:00:00' + INTERVAL (n * 17) MINUTE,
       JSON_OBJECT('source', CASE WHEN n % 2 = 0 THEN 'web' ELSE 'app' END, 'items', 1 + n % 3)
FROM seq;

CREATE TABLE order_items (
    order_id BIGINT NOT NULL,
    line_no  INT NOT NULL,
    sku      VARCHAR(20) NOT NULL,
    qty      INT NOT NULL CHECK (qty > 0),
    price    DECIMAL(10, 2) NOT NULL,
    PRIMARY KEY (order_id, line_no),
    CONSTRAINT order_items_order_id_fkey FOREIGN KEY (order_id) REFERENCES orders (id) ON DELETE CASCADE
);

INSERT INTO order_items (order_id, line_no, sku, qty, price)
WITH RECURSIVE seq (n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM seq WHERE n < 250)
SELECT o.n, l.n, CONCAT('SKU-', LPAD((o.n * 7 + l.n) % 97, 3, '0')), 1 + (o.n + l.n) % 4, ROUND((o.n % 50) * 1.5 + l.n, 2)
FROM seq AS o
JOIN (SELECT 1 AS n UNION ALL SELECT 2 UNION ALL SELECT 3) AS l ON l.n <= 1 + o.n % 3;

-- No primary key: the Data view pages it with OFFSET.
CREATE TABLE events_log (
    at      DATETIME(3) NOT NULL,
    level   VARCHAR(10) NOT NULL,
    message TEXT,
    payload JSON
);

INSERT INTO events_log (at, level, message, payload)
WITH RECURSIVE seq (n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM seq WHERE n < 230)
SELECT TIMESTAMP '2026-03-01 00:00:00' + INTERVAL (n * 30) SECOND,
       ELT(1 + n % 4, 'debug', 'info', 'warn', 'error'),
       CASE WHEN n % 9 = 0 THEN NULL
            WHEN n % 10 = 0 THEN CONCAT('multi-line', CHAR(10), 'message', CHAR(9), 'with tab ', n)
            WHEN n % 25 = 0 THEN CONCAT('escape ', CHAR(27), '[31mred', CHAR(27), '[0m ', n)
            ELSE CONCAT('event ', n) END,
       CASE WHEN n % 3 = 0 THEN JSON_OBJECT('n', n, 'ok', n % 2 = 0, 'nested', JSON_OBJECT('k', 'v')) END
FROM seq;

-- 50 columns of mixed types for horizontal scrolling.
CREATE TABLE wide_table (
    id INT PRIMARY KEY,
    col_02 DECIMAL(10, 2),
    col_03 DATETIME,
    col_04 TINYINT(1),
    col_05 INT,
    col_06 VARCHAR(40),
    col_07 DECIMAL(10, 2),
    col_08 DATETIME,
    col_09 TINYINT(1),
    col_10 INT,
    col_11 VARCHAR(40),
    col_12 DECIMAL(10, 2),
    col_13 DATETIME,
    col_14 TINYINT(1),
    col_15 INT,
    col_16 VARCHAR(40),
    col_17 DECIMAL(10, 2),
    col_18 DATETIME,
    col_19 TINYINT(1),
    col_20 INT,
    col_21 VARCHAR(40),
    col_22 DECIMAL(10, 2),
    col_23 DATETIME,
    col_24 TINYINT(1),
    col_25 INT,
    col_26 VARCHAR(40),
    col_27 DECIMAL(10, 2),
    col_28 DATETIME,
    col_29 TINYINT(1),
    col_30 INT,
    col_31 VARCHAR(40),
    col_32 DECIMAL(10, 2),
    col_33 DATETIME,
    col_34 TINYINT(1),
    col_35 INT,
    col_36 VARCHAR(40),
    col_37 DECIMAL(10, 2),
    col_38 DATETIME,
    col_39 TINYINT(1),
    col_40 INT,
    col_41 VARCHAR(40),
    col_42 DECIMAL(10, 2),
    col_43 DATETIME,
    col_44 TINYINT(1),
    col_45 INT,
    col_46 VARCHAR(40),
    col_47 DECIMAL(10, 2),
    col_48 DATETIME,
    col_49 TINYINT(1),
    col_50 INT
);

INSERT INTO wide_table
WITH RECURSIVE seq (n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM seq WHERE n < 40)
SELECT n,
       ROUND(n * 2 / 3.0, 2),
       TIMESTAMP '2026-01-01 00:00:00' + INTERVAL (n * 3) HOUR,
       (n + 4) % 2 = 0,
       n * 5,
       CASE WHEN (n + 6) % 7 = 0 THEN NULL ELSE CONCAT('value ', n, '/', 6) END,
       ROUND(n * 7 / 3.0, 2),
       TIMESTAMP '2026-01-01 00:00:00' + INTERVAL (n * 8) HOUR,
       (n + 9) % 2 = 0,
       n * 10,
       CASE WHEN (n + 11) % 7 = 0 THEN NULL ELSE CONCAT('value ', n, '/', 11) END,
       ROUND(n * 12 / 3.0, 2),
       TIMESTAMP '2026-01-01 00:00:00' + INTERVAL (n * 13) HOUR,
       (n + 14) % 2 = 0,
       n * 15,
       CASE WHEN (n + 16) % 7 = 0 THEN NULL ELSE CONCAT('value ', n, '/', 16) END,
       ROUND(n * 17 / 3.0, 2),
       TIMESTAMP '2026-01-01 00:00:00' + INTERVAL (n * 18) HOUR,
       (n + 19) % 2 = 0,
       n * 20,
       CASE WHEN (n + 21) % 7 = 0 THEN NULL ELSE CONCAT('value ', n, '/', 21) END,
       ROUND(n * 22 / 3.0, 2),
       TIMESTAMP '2026-01-01 00:00:00' + INTERVAL (n * 23) HOUR,
       (n + 24) % 2 = 0,
       n * 25,
       CASE WHEN (n + 26) % 7 = 0 THEN NULL ELSE CONCAT('value ', n, '/', 26) END,
       ROUND(n * 27 / 3.0, 2),
       TIMESTAMP '2026-01-01 00:00:00' + INTERVAL (n * 28) HOUR,
       (n + 29) % 2 = 0,
       n * 30,
       CASE WHEN (n + 31) % 7 = 0 THEN NULL ELSE CONCAT('value ', n, '/', 31) END,
       ROUND(n * 32 / 3.0, 2),
       TIMESTAMP '2026-01-01 00:00:00' + INTERVAL (n * 33) HOUR,
       (n + 34) % 2 = 0,
       n * 35,
       CASE WHEN (n + 36) % 7 = 0 THEN NULL ELSE CONCAT('value ', n, '/', 36) END,
       ROUND(n * 37 / 3.0, 2),
       TIMESTAMP '2026-01-01 00:00:00' + INTERVAL (n * 38) HOUR,
       (n + 39) % 2 = 0,
       n * 40,
       CASE WHEN (n + 41) % 7 = 0 THEN NULL ELSE CONCAT('value ', n, '/', 41) END,
       ROUND(n * 42 / 3.0, 2),
       TIMESTAMP '2026-01-01 00:00:00' + INTERVAL (n * 43) HOUR,
       (n + 44) % 2 = 0,
       n * 45,
       CASE WHEN (n + 46) % 7 = 0 THEN NULL ELSE CONCAT('value ', n, '/', 46) END,
       ROUND(n * 47 / 3.0, 2),
       TIMESTAMP '2026-01-01 00:00:00' + INTERVAL (n * 48) HOUR,
       (n + 49) % 2 = 0,
       n * 50
FROM seq;

-- Identifiers that need quoting.
CREATE TABLE `Order Archive` (
    `Order ID`  BIGINT PRIMARY KEY,
    `select`    VARCHAR(50),
    archived_on DATE
);
INSERT INTO `Order Archive` VALUES (1, 'first', '2026-01-31'), (2, NULL, '2026-02-28'), (3, 'it''s "quoted"', NULL);

CREATE VIEW v_order_totals AS
SELECT u.id AS user_id, u.email, COUNT(o.id) AS orders, SUM(o.total) AS total
FROM users u
LEFT JOIN orders o ON o.user_id = u.id
GROUP BY u.id, u.email;

CREATE DATABASE lode_analytics;

CREATE TABLE lode_analytics.daily_stats (
    day          DATE PRIMARY KEY,
    orders       INT NOT NULL,
    revenue      DECIMAL(12, 2),
    refreshed_at DATETIME NULL
);

INSERT INTO lode_analytics.daily_stats
WITH RECURSIVE seq (n) AS (SELECT 0 UNION ALL SELECT n + 1 FROM seq WHERE n < 59)
SELECT DATE '2026-01-01' + INTERVAL n DAY, 10 + n % 13, ROUND(n * 101.5, 2),
       CASE WHEN n % 4 = 0 THEN NULL ELSE TIMESTAMP '2026-04-01 06:00:00' + INTERVAL n DAY END
FROM seq;

CREATE TABLE lode_analytics.sessions (
    id         BINARY(16) PRIMARY KEY,
    user_id    BIGINT NULL,
    started_at DATETIME(3) NOT NULL,
    duration_s INT,
    client     VARCHAR(45),
    data       JSON,
    CONSTRAINT sessions_user_id_fkey FOREIGN KEY (user_id) REFERENCES lode.users (id)
);

INSERT INTO lode_analytics.sessions
WITH RECURSIVE seq (n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM seq WHERE n < 150)
SELECT UNHEX(MD5(CONCAT('session', n))),
       CASE WHEN n % 8 = 0 THEN NULL ELSE 1 + n % 120 END,
       TIMESTAMP '2026-05-01 00:00:00' + INTERVAL (n * 5) MINUTE,
       n * 11,
       CONCAT('10.0.', n % 4, '.', n % 250),
       JSON_OBJECT('pages', n % 9, 'ua', 'test-agent')
FROM seq;

-- Primary keys whose text does not compare the way ORDER BY sorts:
-- DECIMAL values beyond double precision, ENUM (sorted by index) and SET.
-- The Data view pages them with ORDER BY key and OFFSET.
CREATE TABLE lode_analytics.keyset_decimal (
    amount DECIMAL(30, 10) PRIMARY KEY,
    label  VARCHAR(20) NOT NULL
);

INSERT INTO lode_analytics.keyset_decimal
WITH RECURSIVE seq (n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM seq WHERE n < 120)
SELECT CAST('1000000000000000000' AS DECIMAL(30, 10)) + n * 0.0000000001, CONCAT('row ', n)
FROM seq;

CREATE TABLE lode_analytics.keyset_enum (
    kind  ENUM('zeta', 'alpha', 'mid') NOT NULL,
    flags SET('x', 'y') NOT NULL,
    n     INT NOT NULL,
    PRIMARY KEY (kind, flags, n)
);

INSERT INTO lode_analytics.keyset_enum
WITH RECURSIVE seq (n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM seq WHERE n < 150)
SELECT ELT(1 + n % 3, 'zeta', 'alpha', 'mid'), ELT(1 + n % 3, 'x', 'y', 'x,y'), n
FROM seq;

ANALYZE TABLE users, orders, order_items, events_log, wide_table, `Order Archive`,
    lode_analytics.daily_stats, lode_analytics.sessions,
    lode_analytics.keyset_decimal, lode_analytics.keyset_enum;
