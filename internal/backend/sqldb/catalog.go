package sqldb

import (
	"context"
)

// Completer lists the names the Query editor completes. Methods are safe
// for concurrent use; every call honours ctx.
type Completer interface {
	// Catalog lists the tables and views of every namespace the user can
	// see, system namespaces included (pg_catalog, information_schema, …),
	// and the namespaces unqualified names resolve in. Columns come from
	// Describe, per table, when a statement names one.
	Catalog(ctx context.Context) (*Catalog, error)
}

// CatalogLimit caps how many tables and views Catalog returns.
const CatalogLimit = 20000

// CatalogTable is a table or view name for completion.
type CatalogTable struct {
	Namespace string
	Name      string
	// Kind is one of the Kind constants (KindTable, KindView, …).
	Kind string
}

// Catalog is what Completer.Catalog returns.
type Catalog struct {
	// Path lists the namespaces unqualified table names resolve in, in
	// order: the effective search_path with pg_catalog on Postgres, the
	// URL's database on MySQL / MariaDB (none when the URL names none).
	Path []string
	// Tables are sorted by namespace, then name. Partitions are left out
	// (their parent is listed).
	Tables []CatalogTable
	// Truncated says there were more than CatalogLimit tables.
	Truncated bool
}

// Catalog implements Completer.
func (d *DB) Catalog(ctx context.Context) (cat *Catalog, err error) {
	err = d.read(ctx, func(ctx context.Context) error {
		cat, err = d.catalog(ctx)
		return err
	})
	return cat, err
}

func (d *DB) catalog(ctx context.Context) (*Catalog, error) {
	cat := &Catalog{}
	q, kind := mysqlCatalogQuery, mysqlKind
	if d.flavor == Postgres {
		q, kind = pgCatalogQuery, pgKind
		path, err := d.strings(ctx, pgSearchPathQuery)
		if err != nil {
			return nil, err
		}
		cat.Path = path
	} else if d.defaultNS != "" {
		cat.Path = []string{d.defaultNS}
	}
	rows, err := d.on(ctx).QueryContext(ctx, q, CatalogLimit+1)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var t CatalogTable
		if err := rows.Scan(&t.Namespace, &t.Name, &t.Kind); err != nil {
			return nil, err
		}
		if len(cat.Tables) == CatalogLimit {
			cat.Truncated = true
			break
		}
		t.Kind = kind(t.Kind)
		cat.Tables = append(cat.Tables, t)
	}
	return cat, rows.Err()
}
