package main

import "github.com/dolthub/go-mysql-server/sql"

type liveAutoIncrementSetter struct {
	table *LiveTable
}

var _ sql.AutoIncrementSetter = (*liveAutoIncrementSetter)(nil)

func (s *liveAutoIncrementSetter) AcquireAutoIncrementLock(ctx *sql.Context) (func(), error) {
	return func() {}, nil
}
