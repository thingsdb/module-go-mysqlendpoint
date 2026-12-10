package main

import (
	"fmt"

	"github.com/dolthub/go-mysql-server/sql"
)

var _ sql.InsertableTable = (*LiveTable)(nil)

// Inserter implements sql.InsertableTable.
func (t *LiveTable) Inserter(ctx *sql.Context) sql.RowInserter {
	return &liveTableInserter{table: t}
}

type liveTableInserter struct {
	table *LiveTable
}

var _ sql.RowInserter = (*liveTableInserter)(nil)

// Insert validates user write permissions and column writability, builds the `values` map,
// and executes Mutate.insert in ThingsDB.
func (ins *liveTableInserter) Insert(ctx *sql.Context, row sql.Row) error {
	t := ins.table

	if t.queryInsert == "" {
		return fmt.Errorf("table '%s' does not support INSERT: insert query is not configured", t.name)
	}

	user := ctx.Client().User
	if cfg, ok := userLookup.Get(user); !ok || !cfg.Write {
		return fmt.Errorf("user %q does not have write access", user)
	}

	values := make(map[string]any, len(t.schema))
	for i, col := range t.schema {
		val := row[i]

		// For non-writable columns (e.g. server-generated ID or computed columns):
		// allow client-supplied primary keys on INSERT, skip omitted/zero defaults,
		// and reject explicit values on non-writable columns.
		if !t.writableCols[col.Name] && !col.PrimaryKey {
			if isDefaultInsertValue(val, col) {
				continue
			}
			return fmt.Errorf("column '%s' on table '%s' is read-only", col.Name, t.name)
		}

		// Skip nil primary key so ThingsDB can auto-generate it when omitted
		if col.PrimaryKey && !t.writableCols[col.Name] && isDefaultInsertValue(val, col) {
			continue
		}

		norm, err := normalizeForThingsDB(val, col.Type)
		if err != nil {
			return fmt.Errorf("column '%s' on table '%s': %w", col.Name, t.name, err)
		}
		values[col.Name] = norm
	}

	scope, vars, err := t.resolveQueryContext(ctx)
	if err != nil {
		return err
	}
	vars["values"] = values

	if _, err := t.conn.Query(scope, t.queryInsert, vars); err != nil {
		return fmt.Errorf("live insert error on table '%s': %w", t.name, err)
	}

	// Invalidate cached row count for this scope since row count changed
	t.invalidateCountCache(scope)

	return nil
}

func (ins *liveTableInserter) StatementBegin(ctx *sql.Context) {}

func (ins *liveTableInserter) DiscardChanges(ctx *sql.Context, errorEncountered error) error {
	return nil
}

func (ins *liveTableInserter) StatementComplete(ctx *sql.Context) error {
	return nil
}

func (ins *liveTableInserter) Close(ctx *sql.Context) error {
	return nil
}

// isDefaultInsertValue checks whether `val` matches the omitted column default
// produced by go-mysql-server when a column is not listed in an INSERT statement.
func isDefaultInsertValue(val any, col *sql.Column) bool {
	if val == nil {
		return true
	}
	if col.Default != nil {
		defVal, err := col.Default.Eval(sql.NewEmptyContext(), nil)
		if err == nil && rowValuesEqual(val, defVal) {
			return true
		}
	}
	zeroVal := col.Type.Zero()
	return rowValuesEqual(val, zeroVal)
}
