package main

import (
	"context"
	"strings"
	"time"
)

func (s metricsSource) writeDatabaseMetrics(ctx context.Context, b *strings.Builder) {
	if s.database == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	d, err := s.database.SQLiteStatus(ctx)
	metric := func(name, help string, value float64) {
		name = "arca_router_sqlite_" + name
		kind := "gauge"
		if strings.HasSuffix(name, "_total") {
			kind = "counter"
		}
		writeMetricHelp(b, name, help)
		writeMetricType(b, name, kind)
		writeMetricValue(b, name, value)
	}
	flag := func(name, help string, value bool) {
		var n float64
		if value {
			n = 1
		}
		metric(name, help, n)
	}
	flag("status_available", "Whether SQLite status was read successfully.", err == nil)
	if err != nil {
		return
	}
	metric("schema_version", "SQLite schema version.", float64(d.Schema))
	metric("history_revisions", "Stored revisions including current.", float64(d.Revisions))
	metric("max_configurations", "Effective retention limit including current, zero for unlimited.", float64(d.MaxConfigurations))
	flag("confirmation_pending", "Whether a confirmation record exists.", d.Pending)
	metric("database_bytes", "Main SQLite file length in bytes.", float64(d.DatabaseBytes))
	metric("wal_bytes", "SQLite WAL file length including reusable space.", float64(d.WALBytes))
	metric("freelist_bytes", "Bytes available for reuse in SQLite.", float64(d.FreeBytes))
	flag("worker_running", "Whether the maintenance worker is running.", d.WorkerRunning)
	metric("gc_deleted_total", "Revisions removed by history GC.", float64(d.Deleted))
	metric("vacuum_reclaimed_bytes_total", "Freelist bytes removed by incremental vacuum.", float64(d.ReclaimedBytes))
	metric("maintenance_busy_retries_total", "Maintenance retries after SQLite lock contention.", float64(d.BusyRetries))
	metric("maintenance_failures_total", "Maintenance failures excluding lock contention.", float64(d.Failures))
	if d.CheckpointObserved {
		metric("checkpoint_busy", "Busy result of the last worker checkpoint.", float64(d.CheckpointBusy))
		metric("checkpoint_frames", "WAL frames at last worker checkpoint.", float64(d.CheckpointFrames))
		metric("checkpoint_copied", "Frames copied at last worker checkpoint.", float64(d.CheckpointCopied))
	}
}
