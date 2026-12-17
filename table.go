package main

import (
	"fmt"
	"io"
	"maps"
	"strings"
	"sync"
	"time"

	"github.com/dolthub/go-mysql-server/sql"
	"github.com/dolthub/go-mysql-server/sql/types"
	"github.com/thingsdb/go-thingsdb"
)

type cachedCount struct {
	val       uint64
	expiresAt time.Time
}

type LiveTable struct {
	dbName      string
	name        string
	schema      sql.Schema
	scope       string
	queryAll    string
	queryCount  string
	queryFilter string
	conn        *thingsdb.Conn
	fks         []sql.ForeignKeyConstraint
	filterVars  map[string]any
	countMu     *sync.Mutex
	countCache  map[string]cachedCount

	// Updater
	queryUpdate  string
	queryInsert  string
	queryDelete  string
	writableCols map[string]bool
	pkIndices    []int
}

var _ sql.Table = (*LiveTable)(nil)
var _ sql.IndexAddressableTable = (*LiveTable)(nil)
var _ sql.IndexedTable = (*LiveTable)(nil)
var _ sql.ForeignKeyTable = (*LiveTable)(nil)
var _ sql.StatisticsTable = (*LiveTable)(nil)
var _ sql.AutoIncrementTable = (*LiveTable)(nil)

// GetNextAutoIncrementValue implements sql.AutoIncrementTable.
// ThingsDB generates the real '#' ID on insert, so returning 0 when omitted
// lets liveTableInserter skip the primary key and defer to ThingsDB.
func (t *LiveTable) GetNextAutoIncrementValue(ctx *sql.Context, insertVal any) (uint64, error) {
	if insertVal == nil {
		return 0, nil
	}
	v, _, err := types.Uint64.Convert(ctx, insertVal)
	if err != nil {
		return 0, err
	}
	if u, ok := v.(uint64); ok {
		return u, nil
	}
	return 0, nil
}

// PeekNextAutoIncrementValue returns the next expected auto-increment value.
// ThingsDB assigns the actual '#' ID on insert, returning 0 satisfies GMS.
func (t *LiveTable) PeekNextAutoIncrementValue(ctx *sql.Context) (uint64, error) {
	return 0, nil
}

// AutoIncrementSetter returns a no-op setter since ThingsDB manages '#' IDs internally.
func (t *LiveTable) AutoIncrementSetter(ctx *sql.Context) sql.AutoIncrementSetter {
	return &liveAutoIncrementSetter{table: t}
}

func (s *liveAutoIncrementSetter) SetAutoIncrementValue(ctx *sql.Context, val uint64) error {
	return nil
}

func (s *liveAutoIncrementSetter) StatementBegin(ctx *sql.Context) {}

func (s *liveAutoIncrementSetter) DiscardChanges(ctx *sql.Context, errorEncountered error) error {
	return nil
}

func (s *liveAutoIncrementSetter) StatementComplete(ctx *sql.Context) error {
	return nil
}

func (s *liveAutoIncrementSetter) Close(ctx *sql.Context) error {
	return nil
}

func (t *LiveTable) Name() string {
	return t.name
}

func (t *LiveTable) String() string {
	return t.name
}

func (t *LiveTable) Schema() sql.Schema {
	return t.schema
}

func (t *LiveTable) Collation() sql.CollationID {
	return sql.Collation_Default
}

// Partitions returns a single partition since ThingsDB executes the query as a single stream.
func (t *LiveTable) Partitions(ctx *sql.Context) (sql.PartitionIter, error) {
	return &singlePartitionIter{done: false}, nil
}

// LookupPartitions implements sql.IndexedTable.
func (t *LiveTable) LookupPartitions(ctx *sql.Context, lookup sql.IndexLookup) (sql.PartitionIter, error) {
	return t.Partitions(ctx)
}

// PartitionRows executes the live query against ThingsDB and returns the streaming RowIter.
func (t *LiveTable) PartitionRows(ctx *sql.Context, part sql.Partition) (sql.RowIter, error) {
	scope, vars, err := t.resolveQueryContext(ctx)
	if err != nil {
		return nil, err
	}

	query := t.queryAll
	if len(t.filterVars) > 0 && t.queryFilter != "" {
		query = t.queryFilter
	}

	var rawRows [][]any
	if err := t.conn.QueryInto(scope, query, vars, &rawRows); err != nil {
		return nil, fmt.Errorf("live query error on table '%s': %w", t.Name(), err)
	}
	return &thingsDBRowIter{
		rows: rawRows,
		idx:  0,
	}, nil
}

// GetDeclaredForeignKeys implements sql.ForeignKeyTable.
func (t *LiveTable) GetDeclaredForeignKeys(ctx *sql.Context) ([]sql.ForeignKeyConstraint, error) {
	return t.fks, nil
}

// AddForeignKey implements sql.ForeignKeyTable.
func (t *LiveTable) AddForeignKey(ctx *sql.Context, fk sql.ForeignKeyConstraint) error {
	return fmt.Errorf("table '%s' is read-only: adding foreign keys is not supported", t.name)
}

// UpdateForeignKey implements sql.ForeignKeyTable.
func (t *LiveTable) UpdateForeignKey(ctx *sql.Context, fkName string, fk sql.ForeignKeyConstraint) error {
	return fmt.Errorf("table '%s' is read-only: updating foreign keys is not supported", t.name)
}

// DropForeignKey implements sql.ForeignKeyTable.
func (t *LiveTable) DropForeignKey(ctx *sql.Context, fkName string) error {
	return fmt.Errorf("table '%s' is read-only: dropping foreign keys is not supported", t.name)
}

// CreateIndexForForeignKey implements sql.ForeignKeyTable.
func (t *LiveTable) CreateIndexForForeignKey(ctx *sql.Context, idxDef sql.IndexDef) error {
	return nil
}

// GetForeignKeyEditor implements sql.ForeignKeyTable.
func (t *LiveTable) GetForeignKeyEditor(ctx *sql.Context) sql.ForeignKeyEditor {
	return nil
}

// GetReferencedForeignKeys implements sql.ForeignKeyTable.
func (t *LiveTable) GetReferencedForeignKeys(ctx *sql.Context) ([]sql.ForeignKeyConstraint, error) {
	return nil, nil
}

// GetIndexes implements sql.IndexAddressableTable by exposing a virtual index per column
// whenever queryFilter is configured on the table.
func (t *LiveTable) GetIndexes(ctx *sql.Context) ([]sql.Index, error) {
	if t.queryFilter == "" {
		return nil, nil
	}

	idxs := make([]sql.Index, 0, len(t.schema))
	for _, col := range t.schema {
		idxs = append(idxs, &virtualColumnIndex{
			id:       fmt.Sprintf("idx_%s_%s", t.name, col.Name),
			db:       t.dbName,
			table:    t.name,
			colExpr:  fmt.Sprintf("%s.%s", t.name, col.Name),
			sqlType:  col.Type,
			isUnique: col.PrimaryKey,
		})
	}
	return idxs, nil
}

func rangeCutKey(cut sql.MySQLRangeCut) (any, bool) {
	switch c := cut.(type) {
	case sql.Below:
		return c.Key, true
	case sql.Above:
		return c.Key, true
	default:
		return nil, false
	}
}

// IndexedAccess translates go-mysql-server index range lookups into a ThingsDB
// `|item| ...` filter closure and bound query variables.
// Always returns a non-nil sql.IndexedTable; unsupported ranges fall back to a
// full scan (filterVars == nil) so go-mysql-server evaluates the filter in Go.
func (t *LiveTable) IndexedAccess(ctx *sql.Context, lookup sql.IndexLookup) sql.IndexedTable {
	fallback := func() sql.IndexedTable {
		clone := *t
		clone.filterVars = nil
		return &clone
	}

	if t.queryFilter == "" || lookup.Index == nil || lookup.Ranges.Len() == 0 {
		return fallback()
	}

	exprs := lookup.Index.Expressions()
	if len(exprs) != 1 {
		return fallback()
	}

	// Strip "table." prefix
	colName := exprs[0]
	if dot := strings.LastIndexByte(colName, '.'); dot >= 0 {
		colName = colName[dot+1:]
	}

	vars := make(map[string]any)
	varIdx := 0
	addVar := func(val any) string {
		name := fmt.Sprintf("v%d", varIdx)
		varIdx++
		vars[name] = val
		return name
	}

	var orParts []string
	for _, rng := range lookup.Ranges.ToRanges() {
		myRng, ok := rng.(sql.MySQLRange)
		if !ok || len(myRng) != 1 {
			return fallback()
		}
		colRange := myRng[0]

		switch colRange.Type() {
		case sql.RangeType_All:
			return fallback()

		case sql.RangeType_Empty:
			orParts = append(orParts, "false")

		case sql.RangeType_EqualNull:
			orParts = append(orParts, fmt.Sprintf("item.%s == nil", colName))

		case sql.RangeType_GreaterThan:
			key, ok := rangeCutKey(colRange.LowerBound)
			if !ok || key == nil {
				// key == nil corresponds to IS NOT NULL (Above{Key: nil}); let Go evaluate it
				return fallback()
			}
			v := addVar(key)
			orParts = append(orParts, fmt.Sprintf("item.%s > %s", colName, v))

		case sql.RangeType_GreaterOrEqual:
			key, ok := rangeCutKey(colRange.LowerBound)
			if !ok || key == nil {
				return fallback()
			}
			v := addVar(key)
			orParts = append(orParts, fmt.Sprintf("item.%s >= %s", colName, v))

		case sql.RangeType_LessThanOrNull:
			key, ok := rangeCutKey(colRange.UpperBound)
			if !ok || key == nil {
				return fallback()
			}
			v := addVar(key)
			orParts = append(orParts, fmt.Sprintf("(item.%s == nil || item.%s < %s)", colName, colName, v))

		case sql.RangeType_LessOrEqualOrNull:
			key, ok := rangeCutKey(colRange.UpperBound)
			if !ok || key == nil {
				return fallback()
			}
			v := addVar(key)
			orParts = append(orParts, fmt.Sprintf("(item.%s == nil || item.%s <= %s)", colName, colName, v))

		case sql.RangeType_ClosedClosed, sql.RangeType_OpenOpen, sql.RangeType_OpenClosed, sql.RangeType_ClosedOpen:
			lowKey, okL := rangeCutKey(colRange.LowerBound)
			highKey, okH := rangeCutKey(colRange.UpperBound)
			if !okL || !okH || lowKey == nil || highKey == nil {
				return fallback()
			}
			// Point lookup (e.g. id = 'art1') is represented as ClosedClosed with identical keys
			if colRange.Type() == sql.RangeType_ClosedClosed && lowKey == highKey {
				v := addVar(lowKey)
				orParts = append(orParts, fmt.Sprintf("item.%s == %s", colName, v))
				continue
			}

			lowOp := ">"
			if _, inclusive := colRange.LowerBound.(sql.Below); inclusive {
				lowOp = ">="
			}
			highOp := "<"
			if _, inclusive := colRange.UpperBound.(sql.Above); inclusive {
				highOp = "<="
			}
			vLow := addVar(lowKey)
			vHigh := addVar(highKey)
			orParts = append(orParts, fmt.Sprintf("(item.%s %s %s && item.%s %s %s)", colName, lowOp, vLow, colName, highOp, vHigh))

		default:
			return fallback()
		}
	}

	if len(orParts) == 0 {
		return fallback()
	}

	vars["filter"] = "|item| " + strings.Join(orParts, " || ")

	clone := *t
	clone.filterVars = vars
	return &clone
}

// PreciseMatch implements sql.IndexAddressableTable.
// Returning false lets go-mysql-server verify MySQL collation/type rules on returned rows
// while still pushing the range lookup down to ThingsDB.
func (t *LiveTable) PreciseMatch() bool {
	return false
}

// DataLength returns the estimated size in bytes (can safely return 0).
func (t *LiveTable) DataLength(ctx *sql.Context) (uint64, error) {
	return 0, nil
}

// RowCount returns (count, exact, err).
func (t *LiveTable) RowCount(ctx *sql.Context) (uint64, bool, error) {
	if t.queryCount == "" || len(t.filterVars) > 0 {
		return 0, false, nil
	}

	scope, vars, err := t.resolveQueryContext(ctx)
	if err != nil {
		return 0, false, err
	}

	now := time.Now()
	t.countMu.Lock()
	if entry, ok := t.countCache[scope]; ok && now.Before(entry.expiresAt) {
		t.countMu.Unlock()
		return entry.val, true, nil
	}
	t.countMu.Unlock()

	var count uint64
	if err := t.conn.QueryInto(scope, t.queryCount, vars, &count); err != nil {
		return 0, false, fmt.Errorf("live count query error on table '%s': %w", t.Name(), err)
	}

	t.countMu.Lock()
	if t.countCache == nil {
		t.countCache = make(map[string]cachedCount)
	}
	t.countCache[scope] = cachedCount{
		val:       count,
		expiresAt: now.Add(2 * time.Second),
	}
	t.countMu.Unlock()

	return count, true, nil
}

func NewLiveTable(dbName string, tblDef Table, conn *thingsdb.Conn) (*LiveTable, error) {
	sqlCols := make(sql.Schema, 0, len(tblDef.Columns))
	var fks []sql.ForeignKeyConstraint

	writableCols := make(map[string]bool, len(tblDef.Columns))
	var pkIndices []int

	for i, col := range tblDef.Columns {
		sqlType, err := mapColumnType(col.Type)
		if err != nil {
			return nil, fmt.Errorf("table '%s' column '%s': %w", tblDef.Name, col.Name, err)
		}

		var colDefault *sql.ColumnDefaultValue
		if col.DefaultExpr != "" {
			colDefault, err = parseColumnDefault(col.DefaultExpr, sqlType, col.Nullable)
			if err != nil {
				return nil, fmt.Errorf("table '%s' column '%s': %w", tblDef.Name, col.Name, err)
			}
		}

		sqlCols = append(sqlCols, &sql.Column{
			Name:          col.Name,
			Type:          sqlType,
			Source:        tblDef.Name,
			Default:       colDefault,
			PrimaryKey:    col.Primary,
			Nullable:      col.Nullable,
			Comment:       col.Comment,
			AutoIncrement: col.AutoIncrement,
		})

		if col.ForeignKey != nil && col.ForeignKey.Table != "" && col.ForeignKey.Column != "" {
			fks = append(fks, sql.ForeignKeyConstraint{
				Name:           fmt.Sprintf("fk_%s_%s", tblDef.Name, col.Name),
				Database:       dbName,
				Table:          tblDef.Name,
				Columns:        []string{col.Name},
				ParentDatabase: dbName,
				ParentTable:    col.ForeignKey.Table,
				ParentColumns:  []string{col.ForeignKey.Column},
				OnUpdate:       sql.ForeignKeyReferentialAction_NoAction,
				OnDelete:       sql.ForeignKeyReferentialAction_NoAction,
			})
		}

		if col.Writable {
			writableCols[col.Name] = true
		}
		if col.Primary {
			pkIndices = append(pkIndices, i)
		}
	}

	if (tblDef.Mutate.Update != "" || tblDef.Mutate.Delete != "") && len(pkIndices) == 0 {
		return nil, fmt.Errorf("table '%s' defines mutate.update or mutate.delete without a primary key column", tblDef.Name)
	}

	return &LiveTable{
		dbName:      dbName,
		name:        tblDef.Name,
		schema:      sqlCols,
		scope:       tblDef.Scope,
		queryAll:    tblDef.Select.All,
		queryCount:  tblDef.Select.Count,
		queryFilter: tblDef.Select.Filter,
		conn:        conn,
		fks:         fks,
		countMu:     &sync.Mutex{},
		countCache:  make(map[string]cachedCount),

		queryUpdate:  tblDef.Mutate.Update,
		queryInsert:  tblDef.Mutate.Insert,
		queryDelete:  tblDef.Mutate.Delete,
		writableCols: writableCols,
		pkIndices:    pkIndices,
	}, nil
}

// ---------------- Virtual Column Index ----------------
type virtualColumnIndex struct {
	id       string
	db       string
	table    string
	colExpr  string
	sqlType  sql.Type
	isUnique bool
}

var _ sql.Index = (*virtualColumnIndex)(nil)

func (i *virtualColumnIndex) ID() string              { return i.id }
func (i *virtualColumnIndex) Database() string        { return i.db }
func (i *virtualColumnIndex) Table() string           { return i.table }
func (i *virtualColumnIndex) Expressions() []string   { return []string{i.colExpr} }
func (i *virtualColumnIndex) IsUnique() bool          { return i.isUnique }
func (i *virtualColumnIndex) IsSpatial() bool         { return false }
func (i *virtualColumnIndex) IsFullText() bool        { return false }
func (i *virtualColumnIndex) IsVector() bool          { return false }
func (i *virtualColumnIndex) Comment() string         { return "" }
func (i *virtualColumnIndex) IndexType() string       { return "BTREE" }
func (i *virtualColumnIndex) IsGenerated() bool       { return false }
func (i *virtualColumnIndex) PrefixLengths() []uint16 { return nil }

func (i *virtualColumnIndex) ColumnExpressionTypes() []sql.ColumnExpressionType {
	return []sql.ColumnExpressionType{
		{Expression: i.colExpr, Type: i.sqlType},
	}
}

func (i *virtualColumnIndex) CanSupport(ctx *sql.Context, r ...sql.Range) bool {
	if len(r) == 0 {
		return false
	}
	for _, rng := range r {
		myRng, ok := rng.(sql.MySQLRange)
		if !ok || len(myRng) != 1 {
			return false
		}
		if myRng[0].Type() == sql.RangeType_All {
			return false
		}
	}
	return true
}

func (i *virtualColumnIndex) CanSupportOrderBy(expr sql.Expression) bool {
	return false
}

// ---------------- Partition Iterator ----------------
type singlePartitionIter struct {
	done bool
}

type singlePartition struct{}

func (singlePartition) Key() []byte {
	return []byte("thingsdb_partition_0")
}

func (i *singlePartitionIter) Next(*sql.Context) (sql.Partition, error) {
	if i.done {
		return nil, io.EOF
	}
	i.done = true
	return singlePartition{}, nil
}

func (i *singlePartitionIter) Close(*sql.Context) error {
	return nil
}

// ---------------- Row Iterator ----------------
type thingsDBRowIter struct {
	rows [][]any
	idx  int
}

func (i *thingsDBRowIter) Next(ctx *sql.Context) (sql.Row, error) {
	if i.idx >= len(i.rows) {
		return nil, io.EOF
	}

	raw := i.rows[i.idx]
	i.idx++

	row := make(sql.Row, len(raw))
	copy(row, raw)

	return row, nil
}

func (i *thingsDBRowIter) Close(*sql.Context) error {
	i.rows = nil
	return nil
}

// ---------------- Context user & scope ----------------
func (t *LiveTable) resolveQueryContext(ctx *sql.Context) (string, map[string]any, error) {
	user := ctx.Client().User

	scope := ""
	if userConfig, ok := userLookup.Get(user); ok && userConfig.Scope != "" {
		scope = userConfig.Scope
	}
	if t.scope != "" {
		scope = t.scope
	}
	if scope == "" {
		return "", nil, fmt.Errorf("missing ThingsDB scope for user %q on table %q: configure a scope on the user or set a fixed scope on the table", user, t.Name())
	}

	vars := map[string]any{
		"username": user,
	}
	if len(t.filterVars) > 0 {
		maps.Copy(vars, t.filterVars)
	}
	return scope, vars, nil
}
