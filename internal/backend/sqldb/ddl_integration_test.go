//go:build integration

package sqldb

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/aurelius15/lode/internal/config"
)

// TestIntegrationPartitionColumnOptions checks that the reconstructed DDL
// of a partition keeps the column options set on the partition itself
// (M7 follow-up) and that it recreates the same partition.
func TestIntegrationPartitionColumnOptions(t *testing.T) {
	forEachQueryEngine(t, func(t *testing.T, ctx context.Context, e engine) {
		if e.typ != config.TypePostgres {
			t.Skip("Postgres only: MySQL / MariaDB DDL is SHOW CREATE TABLE")
		}
		db := openEngine(t, e, config.EnvDev)
		parent := fmt.Sprintf("lode_it_parted_%d", time.Now().UnixNano())
		part := parent + "_p1"
		exec := func(q string) {
			t.Helper()
			if _, err := db.db.ExecContext(ctx, q); err != nil {
				t.Fatalf("%s: %v", q, err)
			}
		}
		t.Cleanup(func() {
			_, _ = db.db.ExecContext(context.Background(), "DROP TABLE IF EXISTS public."+parent+" CASCADE")
		})
		exec("CREATE TABLE public." + parent + ` (
    id   bigint NOT NULL,
    day  date,
    note text DEFAULT 'parent',
    qty  integer DEFAULT 1,
    src  text
) PARTITION BY RANGE (id)`)
		exec("CREATE TABLE public." + part + " PARTITION OF public." + parent + ` (
    day WITH OPTIONS NOT NULL,
    note WITH OPTIONS DEFAULT 'child',
    CONSTRAINT ` + part + `_qty_check CHECK (qty > 0)
) FOR VALUES FROM (0) TO (100)`)
		exec("ALTER TABLE public." + part + " ALTER COLUMN qty DROP DEFAULT")
		exec("ALTER TABLE public." + part + " ALTER COLUMN src SET DEFAULT 'own'")

		ddl, err := db.DDL(ctx, "public", part)
		if err != nil {
			t.Fatal(err)
		}
		want := "CREATE TABLE public." + part + " PARTITION OF public." + parent + " (\n" +
			"    day WITH OPTIONS NOT NULL,\n" +
			"    note WITH OPTIONS DEFAULT 'child'::text,\n" +
			"    qty WITH OPTIONS DEFAULT NULL,\n" +
			"    src WITH OPTIONS DEFAULT 'own'::text,\n" +
			"    CONSTRAINT " + part + "_qty_check CHECK (qty > 0)\n" +
			") FOR VALUES FROM ('0') TO ('100');\n"
		if !strings.Contains(ddl.SQL, want) {
			t.Fatalf("DDL lacks\n%s\ngot\n%s", want, ddl.SQL)
		}
		// The DDL recreates the partition as it was.
		exec("DROP TABLE public." + part)
		exec(ddl.SQL)
		again, err := db.DDL(ctx, "public", part)
		if err != nil || again.SQL != ddl.SQL {
			t.Fatalf("recreated partition differs: %v\n%s\nwant\n%s", err, again.SQL, ddl.SQL)
		}
	})
}
