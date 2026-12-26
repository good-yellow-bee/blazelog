// Copyright (C) 2019 Yasuhiro Matsumoto <mattn.jp@gmail.com>.
//
// Use of this source code is governed by an MIT-style
// license that can be found in the LICENSE file.

//go:build !cgo

package sqlite3

import (
	"database/sql/driver"
	"errors"
)

var errorMsg = errors.New("Binary was compiled with 'CGO_ENABLED=0', go-sqlite3 requires cgo to work. This is a stub")

type (
	SQLiteDriver struct {
		Extensions  []string
		KeyHook     func(*SQLiteConn) error
		ConnectHook func(*SQLiteConn) error
	}
	SQLiteConn struct{}
)

func (SQLiteDriver) Open(s string) (driver.Conn, error)                        { return nil, errorMsg }
func (c *SQLiteConn) Exec(string, []driver.Value) (driver.Result, error)       { return nil, errorMsg }
func (c *SQLiteConn) Query(string, []driver.Value) (driver.Rows, error)        { return nil, errorMsg }
func (c *SQLiteConn) Key([]byte) error                                         { return errorMsg }
func (c *SQLiteConn) KeyV2(string, []byte) error                               { return errorMsg }
func (c *SQLiteConn) SetNoCkptOnClose(bool) error                              { return errorMsg }
func ReadFileHeader(string, int) ([]byte, error)                               { return nil, errorMsg }
func (c *SQLiteConn) RegisterAggregator(string, any, bool) error               { return errorMsg }
func (c *SQLiteConn) RegisterAuthorizer(func(int, string, string, string) int) {}
func (c *SQLiteConn) RegisterCollation(string, func(string, string) int) error { return errorMsg }
func (c *SQLiteConn) RegisterCommitHook(func() int)                            {}
func (c *SQLiteConn) RegisterFunc(string, any, bool) error                     { return errorMsg }
func (c *SQLiteConn) RegisterRollbackHook(func())                              {}
func (c *SQLiteConn) RegisterUpdateHook(func(int, string, string, int64))      {}
