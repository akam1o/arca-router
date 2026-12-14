package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/akam1o/arca-router/pkg/vpp"
)

func TestRouteMonitorReplacementAndFailure(t *testing.T) {
	m := &routeMonitor{}
	m.observe(time.Unix(1, 0), vpp.RouteSocket{Inode: 5, Drops: 10}, nil)
	first := m.snapshot()
	m.observe(time.Unix(2, 0), vpp.RouteSocket{Inode: 5, Drops: 14}, nil)
	m.observe(time.Unix(3, 0), vpp.RouteSocket{}, context.DeadlineExceeded)
	var b strings.Builder
	writeRouteSocketMetrics(&b, m.snapshot())
	if !strings.Contains(b.String(), "arca_router_vpp_netlink_available 0\n") ||
		strings.Contains(b.String(), "netlink_socket_drops") || m.snapshot().LastSampleUnix != 2 {
		t.Fatal(b.String())
	}
	m.observe(time.Unix(4, 0), vpp.RouteSocket{Inode: 8, Drops: 2}, nil)
	m.observe(time.Unix(5, 0), vpp.RouteSocket{Inode: 9}, nil)
	m.observe(time.Unix(6, 0), vpp.RouteSocket{Inode: 9}, nil)
	got := m.snapshot()
	if !got.Available || got.ObservedDrops != 6 || got.Replacements != 2 ||
		got.LastDropUnix != 4 || got.LastReplacementUnix != 5 || got.LastSampleUnix != 6 ||
		first.ObservedDrops != 0 || first.SocketDrops != 10 {
		t.Fatalf("invalid snapshot history: %v, %v", first, got)
	}
}
