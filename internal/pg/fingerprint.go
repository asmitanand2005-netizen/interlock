package pg

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

// Fingerprint describes the user-visible state of the database as text:
// every table in the public schema with its columns, indexes (and whether
// each is valid), constraints (and whether each is validated), row count and
// an md5 of its rows. Two databases with the same fingerprint have the same
// schema and data. It lets a test say "these two ways of running leave the
// same database behind" without listing what to compare by hand.
//
// Each catalog query is bounded by CallTimeout; reading a table's rows is
// bounded by SetupTimeout, since a fixture may hold many rows.
func Fingerprint(ctx context.Context, conn *pgx.Conn) (string, error) {
	var b strings.Builder
	tables, err := queryStrings(ctx, conn, `
		SELECT c.relname FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = 'public' AND c.relkind IN ('r', 'p') ORDER BY 1`)
	if err != nil {
		return "", err
	}
	for _, t := range tables {
		fmt.Fprintf(&b, "table %s\n", t)
		cols, err := queryStrings(ctx, conn, `
			SELECT a.attname || ' ' || format_type(a.atttypid, a.atttypmod)
			       || CASE WHEN a.attnotnull THEN ' not null' ELSE '' END
			       || coalesce(' default ' || pg_get_expr(d.adbin, d.adrelid), '')
			FROM pg_attribute a LEFT JOIN pg_attrdef d ON d.adrelid = a.attrelid AND d.adnum = a.attnum
			WHERE a.attrelid = $1::regclass AND a.attnum > 0 AND NOT a.attisdropped
			ORDER BY a.attnum`, quoteIdent(t))
		if err != nil {
			return "", err
		}
		for _, c := range cols {
			fmt.Fprintf(&b, "  column %s\n", c)
		}
		idx, err := queryStrings(ctx, conn, `
			SELECT pg_get_indexdef(i.indexrelid) || CASE WHEN i.indisvalid THEN '' ELSE ' INVALID' END
			FROM pg_index i WHERE i.indrelid = $1::regclass ORDER BY 1`, quoteIdent(t))
		if err != nil {
			return "", err
		}
		for _, i := range idx {
			fmt.Fprintf(&b, "  index %s\n", i)
		}
		cons, err := queryStrings(ctx, conn, `
			SELECT conname || ' ' || pg_get_constraintdef(oid) || CASE WHEN convalidated THEN '' ELSE ' NOT VALIDATED' END
			FROM pg_constraint WHERE conrelid = $1::regclass ORDER BY 1`, quoteIdent(t))
		if err != nil {
			return "", err
		}
		for _, c := range cons {
			fmt.Fprintf(&b, "  constraint %s\n", c)
		}
		var count int64
		var hash string
		q := fmt.Sprintf(`SELECT count(*), coalesce(md5(string_agg(r::text, ',' ORDER BY r::text)), '') FROM %s r`, quoteIdent(t))
		rctx, cancel := context.WithTimeout(ctx, SetupTimeout)
		err = conn.QueryRow(rctx, q).Scan(&count, &hash)
		cancel()
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&b, "  rows %d md5 %s\n", count, hash)
	}
	return b.String(), nil
}

func quoteIdent(s string) string { return pgx.Identifier{s}.Sanitize() }

func queryStrings(ctx context.Context, conn *pgx.Conn, sql string, args ...any) ([]string, error) {
	ctx, cancel := Bounded(ctx)
	defer cancel()
	rows, err := conn.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
