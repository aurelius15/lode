package sqldb

import (
	"errors"
	"testing"
)

func TestMayWrite(t *testing.T) {
	cases := []struct {
		f     Flavor
		stmt  string
		write bool
	}{
		{Postgres, "select 1", false},
		{Postgres, "  SELECT * FROM orders WHERE status = 'paid';", false},
		{Postgres, "-- comment\n/* block */ select 1", false},
		{Postgres, "(select 1) union (select 2)", false},
		{Postgres, "with t as (select 1) select * from t", false},
		{Postgres, "values (1), (2)", false},
		{Postgres, "table orders", false},
		{Postgres, "show search_path", false},
		{Postgres, "explain select * from orders", false},
		{MySQL, "SHOW CREATE TABLE orders", false},
		{MySQL, "describe orders", false},
		{MySQL, "desc orders", false},
		{MySQL, "select replace(name, 'a', 'b') from users", false},
		{Postgres, "select 'delete from users' as s", false},
		{Postgres, `select "update" from t`, false},
		{MySQL, "select `drop` from t", false},
		{Postgres, "select $$ insert into x $$", false},
		{Postgres, "select $tag$ drop table x $tag$, $1", false},
		{Postgres, "select 1 -- drop table x", false},
		{Postgres, "select /* nested /* drop */ still comment */ 1", false},
		{MySQL, `select 'it\'s; drop table x'`, false},
		{Postgres, "", false},
		{Postgres, "  ;  ", false},

		{Postgres, "insert into t values (1)", true},
		{Postgres, "UPDATE orders SET status = 'x'", true},
		{Postgres, "delete from t", true},
		{Postgres, "create table t (id int)", true},
		{Postgres, "drop table t", true},
		{Postgres, "alter table t add c int", true},
		{Postgres, "truncate t", true},
		{Postgres, "begin", true},
		{Postgres, "set role admin", true},
		{Postgres, "vacuum t", true},
		{Postgres, "call proc()", true},
		{Postgres, "do $$ begin delete from t; end $$", true},
		{Postgres, "with d as (delete from t returning *) select * from d", true},
		{Postgres, "select * into new_table from t", true},
		{Postgres, "explain analyze delete from t", true},
		{Postgres, "select * from t for update", true},
		{Postgres, "/* select */ delete from t", true},
		{Postgres, "-- select\ndelete from t", true},
		{MySQL, "replace into t values (1)", true},
		{MySQL, "# select\ndelete from t", true},
		{MySQL, "select 1 /*! into outfile '/tmp/x' */", true},
		{MySQL, "select * from t into outfile '/tmp/x'", true},
		{MySQL, "load data infile 'x' into table t", true},
		{MySQL, "use other", true},
		{Postgres, "copy t to stdout", true},
		{Postgres, "grant select on t to u", true},
		{Postgres, "refresh materialized view mv", true},

		// Review findings: DESC ANALYZE runs the statement; MySQL needs
		// white space after -- for a comment; MariaDB runs /*M! … */.
		{MySQL, "DESC ANALYZE DELETE o FROM orders o JOIN users u ON u.id = o.user_id", true},
		{MySQL, "describe analyze update t set a = 1", true},
		{MySQL, "WITH t AS (SELECT 1--1) UPDATE orders SET status = 'x'", true},
		{MySQL, "SELECT 1--1 INTO OUTFILE '/tmp/x'", true},
		{MySQL, "select 1 -- into outfile", false},
		{MySQL, "select 1 --\tinto outfile", false},
		{MariaDB, "SELECT 1 /*M! INTO OUTFILE '/tmp/dump' */", true},
		{MariaDB, "SELECT 1 /*M!100100 INTO OUTFILE '/tmp/dump' */", true},
		{Postgres, "select 1--1 into x", false}, // -- always starts a comment on Postgres

		// M7 follow-up: reading statements that call built-ins with side
		// effects may write; user-defined functions are not detected.
		{Postgres, "select nextval('orders_id_seq')", true},
		{Postgres, "SELECT pg_catalog.setval('s', 42)", true},
		{Postgres, "select set_config('search_path', 'x', false)", true},
		{Postgres, "select pg_advisory_lock(1)", true},
		{Postgres, "select pg_advisory_xact_lock_shared(1, 2)", true},
		{Postgres, "select pg_try_advisory_lock(1)", true},
		{Postgres, "select pg_advisory_unlock_all()", true},
		{Postgres, "select pg_terminate_backend(pid) from pg_stat_activity where usename = 'x'", true},
		{Postgres, "SELECT pg_cancel_backend(123)", true},
		{Postgres, "select pg_reload_conf()", true},
		{Postgres, "select pg_switch_wal()", true},
		{Postgres, "select pg_rotate_logfile()", true},
		{Postgres, "select lo_unlink(16401)", true},
		{Postgres, "select lo_from_bytea(0, '\\x00')", true},
		{Postgres, "select dblink_exec('dbname=x', 'delete from t')", true},
		{Postgres, "select * from dblink('dbname=x', 'select 1') as t(a int)", true},
		{Postgres, "select dblink_send_query('c', 'delete from t')", true},
		{Postgres, "select query_to_xml('select pg_terminate_backend(1)', true, true, '')", true},
		{Postgres, `select "query_to_xml_and_xmlschema"('select 1', true, true, '')`, true},
		{Postgres, "select * from ts_stat('select setval(''s'', 1)::text::tsvector')", true},
		{Postgres, "select table_to_xml('orders', true, true, '')", false},
		{Postgres, "select txid_current()", true},
		{Postgres, "select pg_current_xact_id()", true},
		{Postgres, "select pg_stat_reset()", true},
		{Postgres, "with s as (select nextval('x') as n) select n from s", true},
		{Postgres, "select currval('s'), lastval(), txid_current_if_assigned(), lo_get(1)", false},
		{Postgres, "select pg_sleep(1)", false},
		{Postgres, "select 'nextval(1)'", false},
		{Postgres, "select nextval from t", false}, // a column, not a call
		{Postgres, "select my_function_that_deletes()", false},
		{Postgres, "show nextval", false},
		{MySQL, "SELECT GET_LOCK('job', 10)", true},
		{MySQL, "select release_lock('job')", true},
		{MySQL, "select RELEASE_ALL_LOCKS()", true},
		{MySQL, "SELECT LAST_INSERT_ID(42)", true},
		{MySQL, "SELECT LAST_INSERT_ID( )", false},
		{MySQL, "SELECT LAST_INSERT_ID()", false},
		{MySQL, "SELECT SLEEP(30)", false},
		{MySQL, "select is_free_lock('job')", false},
		{MariaDB, "SELECT NEXTVAL(s)", true},
		{MariaDB, "select setval(s, 100)", true},
		{MariaDB, "SELECT NEXT VALUE FOR s", true},
		{MariaDB, "SELECT PREVIOUS VALUE FOR s, LASTVAL(s)", false},
		{MySQL, "select nextval from t", false},
		{MySQL, "select pg_terminate_backend(1)", false}, // not a MySQL built-in

		// Security review: a quoted function name, or a comment between
		// the name and its parenthesis, still calls the built-in.
		{Postgres, `SELECT "pg_terminate_backend"(123)`, true},
		{Postgres, `SELECT pg_catalog."pg_reload_conf"()`, true},
		{Postgres, `SELECT "pg_catalog"."nextval"('s')`, true},
		{Postgres, `SELECT "PG_SLEEP"(1)`, false},
		{Postgres, `SELECT "PG_TERMINATE_BACKEND"(1)`, true}, // another function on Postgres; flagging it is fine
		{Postgres, `SELECT "pg_advisory""_lock"(1)`, false},  // the name holds a quote
		{Postgres, "SELECT pg_advisory_lock/**/(1)", true},
		{Postgres, "SELECT pg_terminate_backend /* x */ (1)", true},
		{Postgres, "SELECT pg_terminate_backend /* a /* nested */ b */ (1)", true},
		{Postgres, "SELECT pg_terminate_backend -- c\n(1)", true},
		{Postgres, "SELECT pg_terminate_backend\f(1)", true},
		{Postgres, "SELECT pg_terminate_backend\v(1)", true},
		{Postgres, "SELECT \"pg_terminate_backend\"\n -- c\n /* d */ (pid) FROM pg_stat_activity", true},
		{Postgres, `SELECT U&"pg_terminate_backend"(1)`, true},
		{Postgres, `SELECT U&"\0070g_terminate_backend"(1)`, true},
		{Postgres, `SELECT U&"!0070g_terminate_backend" UESCAPE '!' (1)`, true},
		{Postgres, `SELECT U&"d\0061ta" FROM t`, false},
		{Postgres, `SELECT "id", "count"(*) FROM "orders" GROUP BY "id"`, false},
		{Postgres, `SELECT "delete", "insert" FROM "update"`, false},
		{Postgres, `SELECT * FROM "orders" WHERE "nextval" = 1`, false},
		{Postgres, `"select" 1`, true}, // not the SELECT keyword
		{Postgres, "SELECT pg_sleep /* x */ (1)", false},
		{Postgres, "SELECT 'pg_terminate_backend' -- x\n(1)", false},
		{MySQL, "SELECT `GET_LOCK`('a', 1)", true},
		{MySQL, "SELECT `get_lock` ('a', 1)", true},
		{MySQL, "SELECT GET_LOCK/**/('a', 1)", true},
		{MySQL, "SELECT GET_LOCK /* x */ ('a', 1)", true},
		{MySQL, "SELECT GET_LOCK -- c\n('a', 1)", true},
		{MySQL, "SELECT GET_LOCK # c\n('a', 1)", true},
		{MySQL, "SELECT /*!GET_LOCK*/('a', 1)", true},
		{MySQL, "SELECT GET_LOCK/*!50000 ('a', 1)*/", true},
		{MySQL, "SELECT `RELEASE_ALL_LOCKS` -- c\n()", true},
		{MySQL, "SELECT LAST_INSERT_ID(/* x */)", false},
		{MySQL, "SELECT `LAST_INSERT_ID`(/* x */ 5)", true},
		{MySQL, `SELECT "GET_LOCK"('a', 1)`, true}, // an identifier under ANSI_QUOTES
		{MySQL, "SELECT `id`, `count`(*) FROM `orders` WHERE `insert` = 1", false},
		{MySQL, `SELECT "GET_LOCK('a', 1)"`, false},
		{MariaDB, "SELECT `NEXTVAL`(s)", true},
		{MariaDB, "SELECT `setval` /* x */ (s, 1)", true},
		{MariaDB, "SELECT `next`, `value`, `for` FROM t", false},

		// Security review: text holding several statements may write
		// (MySQL with multiStatements would run them all).
		{MySQL, "SELECT 1; KILL 5", true},
		{MySQL, "SET SESSION transaction_read_only=0; DELETE FROM t", true},
		{MariaDB, "select 1;select 2", true},
		{Postgres, "select 1; select 2", true},
		{Postgres, "select 1 /* x */ ; -- y\n select 2", true},
		{MySQL, "SELECT 1 /*! ; DELETE FROM t */", true},
		{MySQL, "SELECT 1;", false},
		{Postgres, "select 1 ;  ", false},
		{Postgres, "select 1;;", false},
		{Postgres, "select 1; -- done", false},
		{Postgres, "select 1; /* done */", false},
		{MySQL, "select 1; # done", false},
		{MySQL, "select 1; */", false},
		{Postgres, "; select 1", false},
		{Postgres, "select 'a; delete from t'", false},
		{Postgres, `select "a;b" from t`, false},
		{Postgres, "select $$ a; b $$", false},
		{Postgres, "select 1 -- ; delete from t", false},
		{Postgres, "select 1 /* ; delete from t */", false},
		{MySQL, "select 'it\\'s; delete'", false},
		{MySQL, "select `a;b` from t", false},
	}
	for _, c := range cases {
		if got := MayWrite(c.f, c.stmt); got != c.write {
			t.Errorf("MayWrite(%s, %q) = %v, want %v", c.f, c.stmt, got, c.write)
		}
	}
}

func TestChangesSession(t *testing.T) {
	for _, s := range []string{"begin", "START TRANSACTION", "set search_path = x", "SET SESSION transaction_read_only = 0", "use other", "lock tables t write", "reset all", "-- x\nlisten ch"} {
		if !ChangesSession(MySQL, s) && !ChangesSession(Postgres, s) {
			t.Errorf("%q should change the session", s)
		}
	}
	// Review finding: locks, settings and temporary tables taken by other
	// statements also stay with the connection.
	for _, s := range []string{
		"select pg_advisory_lock(42)", "SELECT pg_try_advisory_lock(1, 2)", "SELECT GET_LOCK('x', 1)",
		"create temp table t (id int)", "CREATE TEMPORARY TABLE t (id int)", "select * into temp t from u",
		"select set_config('search_path', 'x', false)",
	} {
		if !ChangesSession(Postgres, s) {
			t.Errorf("%q should change the session", s)
		}
	}
	for _, s := range []string{"select 1", "update t set a = 1", "commit", "create table t (id int)", "select 'pg_advisory_lock(1)'"} {
		if ChangesSession(Postgres, s) {
			t.Errorf("%q should not change the session", s)
		}
	}
	// Security review: quoted names, comments before the parenthesis and
	// several statements.
	cases := []struct {
		f       Flavor
		stmt    string
		changes bool
	}{
		{Postgres, `select "pg_advisory_lock"(42)`, true},
		{Postgres, `select pg_catalog."set_config"('search_path', 'x', false)`, true},
		{Postgres, "select pg_try_advisory_lock /* x */ (1)", true},
		{Postgres, "select pg_advisory_lock -- c\n(1)", true},
		{Postgres, `select U&"\0070g_advisory_lock"(1)`, true},
		{MySQL, "SELECT `GET_LOCK`('x', 1)", true},
		{MySQL, "SELECT GET_LOCK/**/('x', 1)", true},
		{MySQL, "SELECT 1; SET @a = 1", true},
		{MySQL, "select 1; use other", true},
		{Postgres, `select "temp", "temporary" from t`, false},
		{Postgres, `select "set" from t`, false},
		{Postgres, `"set" x`, false},
		{MySQL, "select `get_lock` from t", false},
		{Postgres, "select 1;", false},
	}
	for _, c := range cases {
		if got := ChangesSession(c.f, c.stmt); got != c.changes {
			t.Errorf("ChangesSession(%s, %q) = %v, want %v", c.f, c.stmt, got, c.changes)
		}
	}
}

func TestTrimAndBlank(t *testing.T) {
	if got := TrimStatement("  select 1;; \n"); got != "select 1" {
		t.Errorf("TrimStatement = %q", got)
	}
	for _, s := range []string{"", " ; ", "-- only a comment", "/* x */", "# mysql comment", " ;\v; -- x"} {
		if !Blank(MySQL, s) {
			t.Errorf("Blank(%q) = false", s)
		}
	}
	for _, s := range []string{"select 1", "'x'", "x", `"x"`, "; x"} {
		if Blank(Postgres, s) {
			t.Errorf("Blank(%q) = true", s)
		}
	}
	// # is an operator in Postgres, not a comment.
	if Blank(Postgres, "# 1") {
		t.Error("# is code on Postgres")
	}
}

func TestExplain(t *testing.T) {
	cases := []struct {
		f       Flavor
		query   string
		analyze bool
		want    string
	}{
		{Postgres, "select * from orders;", false, "EXPLAIN (FORMAT TEXT) select * from orders"},
		{Postgres, "select 1", true, "EXPLAIN (ANALYZE, BUFFERS, FORMAT TEXT) select 1"},
		{Postgres, "  -- why slow?\nWITH x AS (SELECT 1) SELECT * FROM x", false, "EXPLAIN (FORMAT TEXT) -- why slow?\nWITH x AS (SELECT 1) SELECT * FROM x"},
		{Postgres, "(select 1) union (select 2)", false, "EXPLAIN (FORMAT TEXT) (select 1) union (select 2)"},
		{Postgres, "values (1), (2)", false, "EXPLAIN (FORMAT TEXT) values (1), (2)"},
		{Postgres, "table orders", true, "EXPLAIN (ANALYZE, BUFFERS, FORMAT TEXT) table orders"},
		{MySQL, "select 1", false, "EXPLAIN FORMAT=TREE select 1"},
		{MySQL, "/* c */ select 1", true, "EXPLAIN ANALYZE FORMAT=TREE /* c */ select 1"},
		{MySQL, "TABLE orders", false, "EXPLAIN FORMAT=TREE TABLE orders"},
		{MariaDB, "select 1", false, "EXPLAIN FORMAT=JSON select 1"},
		{MariaDB, "select 1", true, "ANALYZE FORMAT=JSON select 1"},
	}
	for _, c := range cases {
		got, err := Explain(c.f, c.query, c.analyze)
		if err != nil || got != c.want {
			t.Errorf("Explain(%s, %q, %v) = %q, %v; want %q", c.f, c.query, c.analyze, got, err, c.want)
		}
	}

	refused := []struct {
		f     Flavor
		query string
		want  error
	}{
		{Postgres, " ; -- nothing", ErrEmptyStatement},
		{Postgres, "explain select 1", ErrExplainTwice},
		{Postgres, "/* x */ EXPLAIN (ANALYZE) select 1", ErrExplainTwice},
		{MySQL, "describe orders", ErrExplainTwice},
		{MySQL, "DESC ANALYZE select 1", ErrExplainTwice},
		{MariaDB, "analyze format=json select 1", ErrExplainTwice},
		{Postgres, "analyze orders", ErrNotExplainable},
		{MySQL, "ANALYZE TABLE orders", ErrNotExplainable},
		// MariaDB has no TABLE statement, and ANALYZE … TABLE would
		// update statistics.
		{MariaDB, "table orders", ErrNotExplainable},
		{MySQL, "/*! ANALYZE */ select 1", ErrNotExplainable},
		{MySQL, "FOR CONNECTION 12", ErrNotExplainable},
		{Postgres, "show work_mem", ErrNotExplainable},
		{Postgres, "delete from orders", ErrNotExplainable},
		{Postgres, "execute plan1", ErrNotExplainable},
		{Postgres, `"select" 1`, ErrNotExplainable},
		{Postgres, "(1)", ErrNotExplainable},
		{Postgres, "select 1; select 2", ErrNotExplainable},
		{MySQL, "select 1; delete from orders", ErrNotExplainable},
	}
	for _, c := range refused {
		if got, err := Explain(c.f, c.query, true); !errors.Is(err, c.want) {
			t.Errorf("Explain(%s, %q) = %q, %v; want %v", c.f, c.query, got, err, c.want)
		}
	}

	for f, want := range map[Flavor]string{Postgres: "text", MySQL: "tree", MariaDB: "json"} {
		if got := PlanFormat(f); got != want {
			t.Errorf("PlanFormat(%s) = %q, want %q", f, got, want)
		}
	}
}
