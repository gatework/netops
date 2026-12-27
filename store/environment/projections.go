package environment

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

var columnDefinition = regexp.MustCompile(`^[a-z][a-z0-9_]* (TEXT|INTEGER|REAL)$`)
var viewName = regexp.MustCompile(`^v1_[a-z][a-z0-9_]*$`)

func projectionFields(name string, columns []string) ([]string, error) {
	if !viewName.MatchString(name) || len(columns) == 0 {
		return nil, errors.New("environment: invalid public projection")
	}
	var names []string
	for _, c := range columns {
		if !columnDefinition.MatchString(c) {
			return nil, errors.New("environment: expected public column name and scalar SQL type")
		}
		col, _, _ := strings.Cut(c, " ")
		if slices.Contains(names, col) {
			return nil, errors.New("environment: duplicate projection column")
		}
		names = append(names, col)
	}
	return names, nil
}

// RegisterProjection declares specific scalar columns of a domain view as safe to
// export. Call it from the transaction that installs the domain's SQL schema.
func RegisterProjection(ctx context.Context, tx *sql.Tx, name string, columns ...string) error {
	if _, err := projectionFields(name, columns); err != nil {
		return err
	}
	b, err := json.Marshal(columns)
	if err != nil {
		return fmt.Errorf("environment: fields: %w", err)
	}
	return exec(ctx, tx, "INSERT INTO public_projections VALUES(?,?) ON CONFLICT(view_name) DO UPDATE SET fields=excluded.fields", name, string(b))
}

func copyExtensions(ctx context.Context, from, to *sql.Tx) (err error) {
	rows, err := from.QueryContext(ctx, "SELECT view_name,fields FROM public_projections ORDER BY view_name")
	if err != nil {
		return fmt.Errorf("environment: projections: %w", err)
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	for rows.Next() {
		var name, fields string
		if err = rows.Scan(&name, &fields); err != nil {
			return fmt.Errorf("environment: projection: %w", err)
		}
		var cols []string
		if err = json.Unmarshal([]byte(fields), &cols); err != nil {
			return fmt.Errorf("environment: projection fields: %w", err)
		}
		names, e := projectionFields(name, cols)
		if e != nil {
			return e
		}
		if err = exec(ctx, to, "CREATE TABLE export_"+name+" ("+strings.Join(cols, ",")+")"); err != nil {
			return err
		}
		selectList := strings.Join(names, ",")
		if err = exec(ctx, to, "CREATE VIEW "+name+" AS SELECT "+selectList+" FROM export_"+name); err != nil {
			return err
		}
		if err = copyRows(ctx, from, to, "SELECT "+selectList+" FROM "+name, "export_"+name); err != nil {
			return err
		}
		if err = RegisterProjection(ctx, to, name, cols...); err != nil {
			return err
		}
	}
	return errors.Join(rows.Err())
}

// RegisterPrivateIndexes declares rebuildable domain tables to retention.
// Their only history dependencies must be cascading references. Keep their
// DDL so an unexpected dependency after registration still blocks pruning.
func RegisterPrivateIndexes(ctx context.Context, tx *sql.Tx, names ...string) error {
	if err := exec(ctx, tx, "CREATE TABLE IF NOT EXISTS private_index_tables(name TEXT PRIMARY KEY, ddl TEXT NOT NULL) WITHOUT ROWID"); err != nil {
		return err
	}
	for _, name := range names {
		if !validName.MatchString(name) {
			return errors.New("environment: invalid index name")
		}
		if err := exec(ctx, tx, `INSERT INTO private_index_tables SELECT name,sql FROM sqlite_schema WHERE type='table' AND name=? ON CONFLICT(name) DO NOTHING`, name); err != nil {
			return err
		}
	}
	return nil
}
