//go:build !cgo

package datastore

// The static CLI links datastore types without a working SQLite driver.
func sqliteBusy(error) bool { return false }
