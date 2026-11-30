package sqldb

import "testing"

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
	for _, s := range []string{"select 1", "update t set a = 1", "commit", "create table t (id int)"} {
		if ChangesSession(Postgres, s) {
			t.Errorf("%q should not change the session", s)
		}
	}
}

func TestTrimAndBlank(t *testing.T) {
	if got := TrimStatement("  select 1;; \n"); got != "select 1" {
		t.Errorf("TrimStatement = %q", got)
	}
	for _, s := range []string{"", " ; ", "-- only a comment", "/* x */", "# mysql comment"} {
		if !Blank(MySQL, s) {
			t.Errorf("Blank(%q) = false", s)
		}
	}
	for _, s := range []string{"select 1", "'x'", "x"} {
		if Blank(Postgres, s) {
			t.Errorf("Blank(%q) = true", s)
		}
	}
	// # is an operator in Postgres, not a comment.
	if Blank(Postgres, "# 1") {
		t.Error("# is code on Postgres")
	}
}
