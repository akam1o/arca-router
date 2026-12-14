package main

import (
	"net/netip"
	"strings"
	"testing"

	apiv1 "github.com/akam1o/arca-router/api/v1"
)

func TestRouteWatchTargetsAndPrefixes(t *testing.T) {
	targets, err := parseRouteWatch("192.0.2.5, 2001:db8::5")
	if err != nil || len(targets) != 2 {
		t.Fatalf("targets: %v %v", targets, err)
	}
	for _, invalid := range []string{"", "192.0.2.1/32", "10.0.0.1,10.0.0.1", "::ffff:10.0.0.1", "fe80::1%eth0", "224.0.0.1", "10.0.0.1,10.0.0.2,10.0.0.3,10.0.0.4,10.0.0.5,10.0.0.6,10.0.0.7,10.0.0.8,10.0.0.9"} {
		if _, err := parseRouteWatch(invalid); err == nil {
			t.Errorf("accepted %q", invalid)
		}
	}
	if got := zebraMatch(targets[1], []byte(`{"2001:db8::/48":[{"selected":false},{"selected":true}]}`)); got != "2001:db8::/48" {
		t.Error(got)
	}
	for data, want := range map[string]string{
		`[{"dst":"default"}]`:                  "0.0.0.0/0",
		`[{"dst":"192.0.2.5"}]`:                "192.0.2.5/32",
		`[{"dst":"192.0.2.0/24","table":100}]`: "",
		`[{"dst":"198.51.100.0/24"}]`:          "",
	} {
		if got := linuxMatch(targets[0], []byte(data)); got != want {
			t.Errorf("%s: %q, want %q", data, got, want)
		}
	}
}

func TestRouteWatchIncident(t *testing.T) {
	dst := netip.MustParseAddr("192.0.2.5")
	const good, bad = "192.0.2.0/24", "0.0.0.0/0"
	var prev *apiv1.RouteWatchStatus
	for i, step := range []struct {
		prefix, state      string
		mismatch, recovery int64
	}{
		{bad, "pending", 0, 0}, {good, "ok", 0, 0},
		{bad, "pending", 0, 0}, {"", "unavailable", 0, 0},
		{bad, "pending", 0, 0}, {bad, "mismatch", 5, 0},
		{"", "unavailable", 5, 0}, {bad, "mismatch", 5, 0},
		{good, "ok", 5, 9}, {good, "ok", 5, 9},
	} {
		row := &apiv1.RouteWatchStatus{Destination: dst.String(), CheckedUnix: int64(i + 1), ZebraPrefix: good, KernelPrefix: good, VppPrefix: step.prefix}
		classifyRoute(row, prev)
		if row.State != step.state || row.LastMismatchUnix != step.mismatch || row.LastRecoveryUnix != step.recovery {
			t.Fatalf("step %d: %v", i, row)
		}
		prev = row
	}
	var b strings.Builder
	writeRouteWatchMetrics(&b, []*apiv1.RouteWatchStatus{prev})
	if !strings.Contains(b.String(), `arca_router_route_watch_last_recovery_timestamp_seconds{destination="192.0.2.5"} 9`) {
		t.Error(b.String())
	}
}
