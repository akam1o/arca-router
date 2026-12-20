//go:build cgo && sqlite_trace

package datastore

import (
	"database/sql"
	"os"
	"testing"
	"time"

	"github.com/mattn/go-sqlite3"
)

// Diagnostic run only. Trace the foreground connection; never request
// expanded SQL, print statement text, or trace a customer's configuration.
func TestMaintenanceTrace(t *testing.T) {
	if os.Getenv("ARCA_SQLITE_TRACE") != "1" {
		t.Skip("opt in to the instrumented vacuum latency comparison")
	}
	measureVacuumLatency(t, func(t *testing.T, db *sql.DB) func(time.Duration) {
		db.SetMaxOpenConns(1)
		conn, err := db.Conn(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		var begin, commit, stmt string
		var started, commitStarted, commitEnded time.Time
		trace := sqlite3.TraceConfig{
			EventMask: sqlite3.TraceStmt | sqlite3.TraceProfile,
			Callback: func(info sqlite3.TraceInfo) int {
				switch info.EventCode {
				case sqlite3.TraceStmt:
					stmt = info.StmtOrTrigger
					started = time.Now()
				case sqlite3.TraceProfile:
					switch stmt {
					case "BEGIN IMMEDIATE":
						begin = time.Since(started).String()
					case "COMMIT":
						commitStarted, commitEnded = started, time.Now()
						commit = commitEnded.Sub(commitStarted).String()
					}
				}
				return 0
			},
		}
		err = conn.Raw(func(c any) error { return c.(*sqlite3.SQLiteConn).SetTrace(&trace) })
		_ = conn.Close()
		if err != nil {
			t.Fatal(err)
		}
		return func(total time.Duration) {
			if begin == "" || commit == "" {
				t.Fatal("missing transaction trace")
			}
			if total >= 5*time.Millisecond {
				t.Logf("slow_commit=%v begin_immediate=%s sql_commit=%s sql_start_us=%d sql_end_us=%d",
					total, begin, commit, commitStarted.UnixMicro(), commitEnded.UnixMicro())
			}
			begin, commit = "", ""
		}
	})
}
