package main

import (
	"context"
	"strings"
	"sync/atomic"
	"time"

	apiv1 "github.com/akam1o/arca-router/api/v1"
	"github.com/akam1o/arca-router/pkg/vpp"
	"google.golang.org/protobuf/proto"
)

// One writer samples independently of scrapes. Readers only access immutable snapshots.
type routeMonitor struct {
	inode   uint64
	latest  atomic.Pointer[apiv1.RouteNetlinkStatus]
	watches atomic.Pointer[[]*apiv1.RouteWatchStatus]
	zebra   atomic.Pointer[zebraSample]
}

func (m *routeMonitor) snapshot() *apiv1.RouteNetlinkStatus {
	if m == nil {
		return nil
	}
	return m.latest.Load()
}

func (m *routeMonitor) run(ctx context.Context, reader vpp.RouteSocketReader) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		// Capture a counter increase before querying VPP. By the time
		// show file returns, linux-nl may already have closed this socket.
		if m.inode != 0 {
			if s, err := vpp.SampleRouteSocket(m.inode); err == nil && s.Drops > m.snapshot().SocketDrops {
				m.observe(time.Now(), s, nil)
			}
		}
		query, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
		socket, err := reader.RouteNetlinkSocket(query)
		cancel()
		m.observe(time.Now(), socket, err)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (m *routeMonitor) observe(at time.Time, socket vpp.RouteSocket, err error) {
	next := &apiv1.RouteNetlinkStatus{}
	if prev := m.snapshot(); prev != nil {
		next = proto.CloneOf(prev)
	}
	next.Available = err == nil && socket.Inode != 0
	if next.Available {
		next.LastSampleUnix = at.Unix()
		// Baseline the first socket. On replacement the previous socket's
		// final count is unknown; count only drops visible on the new one.
		var delta uint64
		switch {
		case m.inode == 0:
		case m.inode != socket.Inode:
			next.Replacements++
			next.LastReplacementUnix = at.Unix()
			delta = socket.Drops
		case socket.Drops >= next.SocketDrops:
			delta = socket.Drops - next.SocketDrops
		}
		if delta > 0 {
			next.ObservedDrops += delta
			next.LastDropUnix = at.Unix()
		}
		next.SocketDrops = socket.Drops
		m.inode = socket.Inode
	}
	m.latest.Store(next)
}

func writeRouteSocketMetrics(b *strings.Builder, s *apiv1.RouteNetlinkStatus) {
	write := func(name, kind, help string, value float64) {
		key := "arca_router_vpp_netlink_" + name
		writeMetricHelp(b, key, help)
		writeMetricType(b, key, kind)
		writeMetricValue(b, key, value)
	}
	var available float64
	if s.GetAvailable() {
		available = 1
		write("socket_drops", "gauge", "Drop count on the sampled VPP route socket.", float64(s.SocketDrops))
	}
	write("available", "gauge", "Whether the latest route socket query succeeded.", available)
	write("last_sample_timestamp_seconds", "gauge", "Last successful route socket sample.", float64(s.GetLastSampleUnix()))
	write("observed_drops_total", "counter", "Observed increases in route socket drops since the first sample.", float64(s.GetObservedDrops()))
	write("replacements_total", "counter", "Observed changes of VPP route socket since daemon startup.", float64(s.GetReplacements()))
	write("last_drop_timestamp_seconds", "gauge", "Last observed increase in route socket drops.", float64(s.GetLastDropUnix()))
	write("last_replacement_timestamp_seconds", "gauge", "Last observed route socket change.", float64(s.GetLastReplacementUnix()))
}
