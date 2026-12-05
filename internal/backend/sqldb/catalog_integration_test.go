//go:build integration

package sqldb

import (
	"context"
	"slices"
	"testing"
)

func TestIntegrationCatalog(t *testing.T) {
	forEachEngine(t, func(t *testing.T, ctx context.Context, db *DB, e engine) {
		cat, err := db.Catalog(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if cat.Truncated {
			t.Errorf("truncated with %d tables", len(cat.Tables))
		}
		if !slices.Contains(cat.Path, e.ns) {
			t.Errorf("path %v lacks %s", cat.Path, e.ns)
		}
		if e.typ == "postgres" && !slices.Contains(cat.Path, "pg_catalog") {
			t.Errorf("path %v lacks pg_catalog", cat.Path)
		}
		find := func(ns, name string) *CatalogTable {
			for i, c := range cat.Tables {
				if c.Namespace == ns && c.Name == name {
					return &cat.Tables[i]
				}
			}
			return nil
		}
		for _, want := range []CatalogTable{
			{e.ns, "orders", KindTable},
			{e.ns, "Order Archive", KindTable},
			{e.ns, "v_order_totals", KindView},
			{e.ns2, "daily_stats", KindTable},
		} {
			got := find(want.Namespace, want.Name)
			if got == nil || got.Kind != want.Kind {
				t.Errorf("%s.%s: got %+v, want kind %s", want.Namespace, want.Name, got, want.Kind)
			}
		}
		// System namespaces are listed, for qualified completion.
		if !slices.ContainsFunc(cat.Tables, func(c CatalogTable) bool { return c.Namespace == e.sys }) {
			t.Errorf("no table of %s", e.sys)
		}
		if e.typ == "postgres" {
			if got := find("analytics", "events_parted"); got == nil || got.Kind != KindPartitioned {
				t.Errorf("events_parted: %+v", got)
			}
			if find("analytics", "events_parted_2026_01") != nil {
				t.Error("partitions are listed")
			}
			if got := find("analytics", "mv_status_counts"); got == nil || got.Kind != KindMatView {
				t.Errorf("mv_status_counts: %+v", got)
			}
		}
		// Namespaces come grouped (the order within one follows the
		// server's collation).
		var seen []string
		for _, c := range cat.Tables {
			if len(seen) == 0 || seen[len(seen)-1] != c.Namespace {
				if slices.Contains(seen, c.Namespace) {
					t.Fatalf("namespace %s not grouped", c.Namespace)
				}
				seen = append(seen, c.Namespace)
			}
		}
	})
}
