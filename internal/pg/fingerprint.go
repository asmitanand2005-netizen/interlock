package pg

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

// userSchemas selects the schemas a workload can create objects in: every
// schema except PostgreSQL's own (pg_catalog, information_schema, pg_toast*)
// and the per-backend temporary ones, whose tables vanish with the session.
const userSchemas = `n.nspname NOT IN ('pg_catalog', 'information_schema')
	AND n.nspname NOT LIKE 'pg\_toast%' AND n.nspname NOT LIKE 'pg\_temp\_%'`

// Fingerprint describes the user-visible state of the database as text: in
// every user schema, each table and materialized view with its columns,
// indexes (and whether each is valid), constraints (and whether each is
// validated), row count and an md5 of its rows, and each sequence with its
// position. Two databases with the same fingerprint have the same schema
// and data. It lets a test say "these two ways of running leave the same
// database behind" without listing what to compare by hand.
//
// Each catalog query is bounded by CallTimeout; reading a table's rows is
// bounded by SetupTimeout, since a fixture may hold many rows.
func Fingerprint(ctx context.Context, conn *pgx.Conn) (string, error) {
	var b strings.Builder
	schemas, err := queryStrings(ctx, conn, `SELECT n.nspname FROM pg_namespace n WHERE `+userSchemas+` ORDER BY 1`)
	if err != nil {
		return "", err
	}
	for _, s := range schemas {
		fmt.Fprintf(&b, "schema %s\n", s)
	}
	type relation struct {
		name      string // schema.name, quoted where needed
		kind      string
		populated bool
	}
	qctx, cancel := Bounded(ctx)
	rows, err := conn.Query(qctx, `
		SELECT quote_ident(n.nspname) || '.' || quote_ident(c.relname), c.relkind::text, c.relispopulated
		FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE `+userSchemas+` AND c.relkind IN ('r', 'p', 'm') ORDER BY 1`)
	if err != nil {
		cancel()
		return "", err
	}
	rels, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (relation, error) {
		var r relation
		err := row.Scan(&r.name, &r.kind, &r.populated)
		return r, err
	})
	cancel()
	if err != nil {
		return "", err
	}
	for _, t := range rels {
		what := "table"
		if t.kind == "m" {
			what = "materialized view"
		}
		fmt.Fprintf(&b, "%s %s\n", what, t.name)
		cols, err := queryStrings(ctx, conn, `
			SELECT a.attname || ' ' || format_type(a.atttypid, a.atttypmod)
			       || CASE WHEN a.attnotnull THEN ' not null' ELSE '' END
			       || coalesce(' default ' || pg_get_expr(d.adbin, d.adrelid), '')
			FROM pg_attribute a LEFT JOIN pg_attrdef d ON d.adrelid = a.attrelid AND d.adnum = a.attnum
			WHERE a.attrelid = $1::regclass AND a.attnum > 0 AND NOT a.attisdropped
			ORDER BY a.attnum`, t.name)
		if err != nil {
			return "", err
		}
		for _, c := range cols {
			fmt.Fprintf(&b, "  column %s\n", c)
		}
		idx, err := queryStrings(ctx, conn, `
			SELECT pg_get_indexdef(i.indexrelid) || CASE WHEN i.indisvalid THEN '' ELSE ' INVALID' END
			FROM pg_index i WHERE i.indrelid = $1::regclass ORDER BY 1`, t.name)
		if err != nil {
			return "", err
		}
		for _, i := range idx {
			fmt.Fprintf(&b, "  index %s\n", i)
		}
		cons, err := queryStrings(ctx, conn, `
			SELECT conname || ' ' || pg_get_constraintdef(oid) || CASE WHEN convalidated THEN '' ELSE ' NOT VALIDATED' END
			FROM pg_constraint WHERE conrelid = $1::regclass ORDER BY 1`, t.name)
		if err != nil {
			return "", err
		}
		for _, c := range cons {
			fmt.Fprintf(&b, "  constraint %s\n", c)
		}
		if !t.populated {
			b.WriteString("  not populated\n")
			continue
		}
		var count int64
		var hash string
		q := fmt.Sprintf(`SELECT count(*), coalesce(md5(string_agg(r::text, ',' ORDER BY r::text)), '') FROM %s r`, t.name)
		rctx, cancel := context.WithTimeout(ctx, SetupTimeout)
		err = conn.QueryRow(rctx, q).Scan(&count, &hash)
		cancel()
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&b, "  rows %d md5 %s\n", count, hash)
	}
	seqs, err := queryStrings(ctx, conn, `
		SELECT 'sequence ' || quote_ident(schemaname) || '.' || quote_ident(sequencename) || ' ' || data_type::text
		       || ' last_value ' || coalesce(last_value::text, 'none')
		FROM pg_sequences n WHERE n.schemaname NOT IN ('pg_catalog', 'information_schema')
		  AND n.schemaname NOT LIKE 'pg\_toast%' AND n.schemaname NOT LIKE 'pg\_temp\_%' ORDER BY 1`)
	if err != nil {
		return "", err
	}
	for _, s := range seqs {
		fmt.Fprintf(&b, "%s\n", s)
	}
	return b.String(), nil
}

func queryStrings(ctx context.Context, conn *pgx.Conn, sql string, args ...any) ([]string, error) {
	ctx, cancel := Bounded(ctx)
	defer cancel()
	rows, err := conn.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
