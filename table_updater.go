package main

import (
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/dolthub/go-mysql-server/sql"
	"github.com/dolthub/go-mysql-server/sql/types"
	"github.com/shopspring/decimal"
)

var _ sql.UpdatableTable = (*LiveTable)(nil)

// Updater implements sql.UpdatableTable.
func (t *LiveTable) Updater(ctx *sql.Context) sql.RowUpdater {
	return &liveTableUpdater{table: t}
}

type liveTableUpdater struct {
	table *LiveTable
}

var _ sql.RowUpdater = (*liveTableUpdater)(nil)

// Update validates user write permissions and column writability, builds a primary-key
// `|item| ...` filter closure and changed `values` map, and executes Mutate.update in ThingsDB.
func (u *liveTableUpdater) Update(ctx *sql.Context, oldRow sql.Row, newRow sql.Row) error {
	t := u.table

	if t.queryUpdate == "" {
		return fmt.Errorf("table '%s' is read-only: update query is not configured", t.name)
	}

	user := ctx.Client().User
	if cfg, ok := userLookup.Get(user); !ok || !cfg.Write {
		return fmt.Errorf("user %q does not have write access", user)
	}

	// Collect changed, writable columns into `values`
	values := make(map[string]any)
	for i, col := range t.schema {
		if rowValuesEqual(oldRow[i], newRow[i]) {
			continue
		}
		if !t.writableCols[col.Name] {
			return fmt.Errorf("column '%s' on table '%s' is read-only", col.Name, t.name)
		}
		val, err := normalizeForThingsDB(newRow[i], col.Type)
		if err != nil {
			return fmt.Errorf("column '%s' on table '%s': %w", col.Name, t.name, err)
		}
		values[col.Name] = val
	}

	// No-op if SET assigned identical values
	if len(values) == 0 {
		return nil
	}

	scope, vars, err := t.resolveQueryContext(ctx)
	if err != nil {
		return err
	}

	// Build primary-key filter closure ("|item| item.id == v0") and bound variables
	filterParts := make([]string, 0, len(t.pkIndices))
	for i, idx := range t.pkIndices {
		col := t.schema[idx]
		val, err := normalizeForThingsDB(oldRow[idx], col.Type)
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
	vars["values"] = values

	if _, err := t.conn.Query(scope, t.queryUpdate, vars); err != nil {
		return fmt.Errorf("live update error on table '%s': %w", t.name, err)
	}

	return nil
}

func (u *liveTableUpdater) StatementBegin(ctx *sql.Context) {}

func (u *liveTableUpdater) DiscardChanges(ctx *sql.Context, errorEncountered error) error {
	return nil
}

func (u *liveTableUpdater) StatementComplete(ctx *sql.Context) error {
	return nil
}

func (u *liveTableUpdater) Close(ctx *sql.Context) error {
	return nil
}

// rowValuesEqual compares two column values from oldRow and newRow,
// handling decimal.Decimal and time.Time cleanly alongside standard Go types.
func rowValuesEqual(a, b any) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}

	if da, ok := a.(decimal.Decimal); ok {
		if db, ok := b.(decimal.Decimal); ok {
			return da.Equal(db)
		}
	}
	if ta, ok := a.(time.Time); ok {
		if tb, ok := b.(time.Time); ok {
			return ta.Equal(tb)
		}
	}

	return reflect.DeepEqual(a, b)
}

// normalizeForThingsDB converts go-mysql-server row values into Go types
// that go-thingsdb serializes cleanly via MsgPack.
func normalizeForThingsDB(val any, colType sql.Type) (any, error) {
	if val == nil {
		return nil, nil
	}

	switch v := val.(type) {
	case decimal.Decimal:
		f, _ := v.Float64()
		return f, nil
	case types.JSONDocument:
		return v.Val, nil
	case []byte:
		if types.IsText(colType) {
			return string(v), nil
		}
		return v, nil
	default:
		return val, nil
	}
}
