//go:build cgo

package datastore

import (
	"errors"

	"github.com/mattn/go-sqlite3"
)

func sqliteBusy(err error) bool {
	var e sqlite3.Error
	return errors.As(err, &e) && (e.Code == sqlite3.ErrBusy || e.Code == sqlite3.ErrLocked)
}
