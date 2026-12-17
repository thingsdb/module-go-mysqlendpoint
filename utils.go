package main

import (
	"fmt"
	"strings"

	"github.com/dolthub/go-mysql-server/sql"
	"github.com/dolthub/go-mysql-server/sql/expression"
	"github.com/dolthub/go-mysql-server/sql/expression/function"
	"github.com/dolthub/go-mysql-server/sql/types"
)

func parseColumnDefault(defaultExpr string, colType sql.Type, nullable bool) (*sql.ColumnDefaultValue, error) {
	raw := strings.TrimSpace(defaultExpr)
	if raw == "" {
		return nil, nil
	}

	upper := strings.ToUpper(raw)

	// 1. Handle NULL
	if upper == "NULL" {
		return sql.NewColumnDefaultValue(expression.NewLiteral(nil, types.Null), colType, true, false, nullable)
	}

	// 2. Handle CURRENT_TIMESTAMP / NOW()
	if upper == "CURRENT_TIMESTAMP" || upper == "CURRENT_TIMESTAMP()" || upper == "NOW()" {
		nowExpr, err := function.NewNow()
		if err != nil {
			return nil, err
		}
		return sql.NewColumnDefaultValue(nowExpr, colType, false, true, nullable)
	}

	// 3. Strip surrounding SQL single quotes for string literals (e.g. "'Kitchen'" -> "Kitchen")
	valStr := raw
	if len(valStr) >= 2 && valStr[0] == '\'' && valStr[len(valStr)-1] == '\'' {
		valStr = strings.ReplaceAll(valStr[1:len(valStr)-1], "''", "'")
	}

	// Convert the string into the Go type expected by colType
	converted, _, err := colType.Convert(sql.NewEmptyContext(), valStr)
	if err != nil {
		return nil, fmt.Errorf("cannot convert default %q to %s: %w", defaultExpr, colType.String(), err)
	}

	lit := expression.NewLiteral(converted, colType)
	return sql.NewColumnDefaultValue(lit, colType, true, false, nullable)
}
