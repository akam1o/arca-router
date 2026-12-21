package main

import (
	"context"
	"errors"
	"os"
	"strconv"
	"strings"
	"time"

	apiv1 "github.com/akam1o/arca-router/api/v1"
	"github.com/akam1o/arca-router/pkg/vpp"
)

type zebraSample struct {
	identity  string
	seen      bool
	changes   uint64
	checked   int64
	candidate *apiv1.RouteNetlinkStatus
}

// PID plus start ticks distinguishes restarts even when the PID is reused.
func zebraIdentity(read func(string) ([]byte, error)) string {
	raw, err := read("/run/frr/zebra.pid")
	pid, parseErr := strconv.ParseUint(strings.TrimSpace(string(raw)), 10, 32)
	if err != nil || parseErr != nil || pid == 0 {
		return ""
	}
	id := strconv.FormatUint(pid, 10)
	stat, err := read("/proc/" + id + "/stat")
	f := strings.Fields(string(stat))
	if err != nil || len(f) < 22 || f[0] != id || f[1] != "(zebra)" || strings.ContainsAny(f[2], "ZXx") {
		return ""
	}
	if _, err := strconv.ParseUint(f[21], 10, 64); err != nil {
		return ""
	}
	return id + ":" + f[21]
}

// Debian's daemonized zebra can inherit a port ID different from its PID.
// These exact FRR 8.4/10.3 subscriptions are hints, never proof of ownership.
func zebraCandidate(table string) (vpp.RouteSocket, error) {
	var socket vpp.RouteSocket
	unknown := errors.New("missing or ambiguous zebra route subscription")
	for line := range strings.SplitSeq(table, "\n") {
		f := strings.Fields(line)
		if len(f) < 4 || f[1] != "0" || (f[3] != "800405f5" && f[3] != "800404ec") {
			continue
		}
		if len(f) != 10 || socket.Inode != 0 {
			return vpp.RouteSocket{}, unknown
		}
		inode, err := strconv.ParseUint(f[9], 10, 64)
		drops, dropErr := strconv.ParseUint(f[8], 10, 64)
		if err != nil || inode == 0 || dropErr != nil {
			return vpp.RouteSocket{}, unknown
		}
		socket = vpp.RouteSocket{Inode: inode, Drops: drops}
	}
	if socket.Inode == 0 {
		return socket, unknown
	}
	return socket, nil
}

func (m *routeMonitor) watchZebra(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	var candidate routeMonitor // independent socket baseline, never mixed with VPP
	for ctx.Err() == nil {
		m.sampleZebra(&candidate, os.ReadFile, time.Now())
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (m *routeMonitor) sampleZebra(candidate *routeMonitor, read func(string) ([]byte, error), at time.Time) {
	var next zebraSample
	if prev := m.zebra.Load(); prev != nil {
		next = *prev
	}
	next.checked = at.Unix()
	id := zebraIdentity(read)
	next.seen = id != ""
	var socket vpp.RouteSocket
	err := errors.New("zebra not observed")
	if next.seen {
		if next.identity != "" && id != next.identity {
			next.changes++
		}
		next.identity = id
		var table []byte
		if table, err = read("/proc/net/netlink"); err == nil {
			socket, err = zebraCandidate(string(table))
		}
	}
	candidate.observe(at, socket, err)
	next.candidate = candidate.snapshot()
	m.zebra.Store(&next)
}

func writeZebraMetrics(b *strings.Builder, s *zebraSample) {
	if s == nil {
		return
	}
	write := func(name, kind, help string, value float64) {
		key := "arca_router_zebra_" + name
		writeMetricHelp(b, key, help)
		writeMetricType(b, key, kind)
		writeMetricValue(b, key, value)
	}
	var seen, available float64
	if s.seen {
		seen = 1
	}
	if s.candidate.Available {
		available = 1
		write("netlink_candidate_socket_drops", "gauge", "Current drop count on the matching socket; ownership unverified.", float64(s.candidate.SocketDrops))
	}
	write("process_observed", "gauge", "Whether the FRR PID file identified a live zebra process.", seen)
	write("process_changes_total", "counter", "Observed zebra process identity changes since the first observation.", float64(s.changes))
	write("checked_timestamp_seconds", "gauge", "Last attempted zebra observation.", float64(s.checked))
	write("netlink_candidate_available", "gauge", "Whether zebra was observed and exactly one known route subscription matched.", available)
	write("netlink_candidate_observed_drops_total", "counter", "Observed drop increases on matching sockets; ownership unverified.", float64(s.candidate.ObservedDrops))
}
