package main

import (
	"fmt"
	"strings"

	"github.com/dolthub/go-mysql-server/sql"
)

// Deleter implements sql.DeletableTable.
func (t *LiveTable) Deleter(ctx *sql.Context) sql.RowDeleter {
	return &liveTableDeleter{table: t}
}

type liveTableDeleter struct {
	table *LiveTable
}

var _ sql.RowDeleter = (*liveTableDeleter)(nil)

// Delete validates user write permissions, builds a primary-key `|item| ...` filter closure,
// and executes Mutate.delete in ThingsDB.
func (d *liveTableDeleter) Delete(ctx *sql.Context, row sql.Row) error {
	t := d.table

	if t.queryDelete == "" {
		return fmt.Errorf("table '%s' does not support DELETE: delete query is not configured", t.name)
	}

	user := ctx.Client().User
	if cfg, ok := userLookup.Get(user); !ok || !cfg.Write {
		return fmt.Errorf("user %q does not have write access", user)
	}

	scope, vars, err := t.resolveQueryContext(ctx)
	if err != nil {
		return err
	}

	if err := t.bindPKFilterVars(row, vars); err != nil {
		return err
	}

	if _, err := t.conn.Query(scope, t.queryDelete, vars); err != nil {
		return fmt.Errorf("live delete error on table '%s': %w", t.name, err)
	}

	// Invalidate cached row count for this scope since row count changed
	t.invalidateCountCache(scope)

	return nil
}

func (d *liveTableDeleter) StatementBegin(ctx *sql.Context) {}

func (d *liveTableDeleter) DiscardChanges(ctx *sql.Context, errorEncountered error) error {
	return nil
}

func (d *liveTableDeleter) StatementComplete(ctx *sql.Context) error {
	return nil
}

func (d *liveTableDeleter) Close(ctx *sql.Context) error {
	return nil
}

// bindPKFilterVars populates `vars["filter"]` ("|item| item.id == v0") and bound `v0`, `v1`, ...
// variables from the primary key column values in `row`.
func (t *LiveTable) bindPKFilterVars(row sql.Row, vars map[string]any) error {
	filterParts := make([]string, 0, len(t.pkIndices))
	for i, idx := range t.pkIndices {
		col := t.schema[idx]
		val, err := normalizeForThingsDB(row[idx], col.Type)
		if err != nil {
			return fmt.Errorf("primary key column '%s' on table '%s': %w", col.Name, t.name, err)
		}
		varName := fmt.Sprintf("v%d", i)
		vars[varName] = val
		if val == nil {
			filterParts = append(filterParts, fmt.Sprintf("item.%s == nil", col.Name))
		} else {
			filterParts = append(filterParts, fmt.Sprintf("item.%s == %s", col.Name, varName))
		}
	}

	vars["filter"] = "|item| " + strings.Join(filterParts, " && ")
	return nil
}

func (t *LiveTable) invalidateCountCache(scope string) {
	if t.countMu == nil {
		return
	}
	t.countMu.Lock()
	delete(t.countCache, scope)
	t.countMu.Unlock()
}
