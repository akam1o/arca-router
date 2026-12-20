package main

import (
	"context"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	apiv1 "github.com/akam1o/arca-router/api/v1"
)

func TestRouteWatchStartupRetries(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		targets, err := parseRouteWatch("192.0.2.1,192.0.2.2,2001:db8::1,2001:db8::2,2001:db8::3")
		if err != nil {
			t.Fatal(err)
		}
		var m routeMonitor
		start := time.Now()
		calls := make(map[netip.Addr][]int)
		go m.runRouteWatch(ctx, targets, func(query context.Context, dst netip.Addr) *apiv1.RouteWatchStatus {
			if deadline, ok := query.Deadline(); !ok || time.Until(deadline) != time.Second {
				t.Error("missing per-target deadline")
			}
			at := int(time.Since(start) / time.Second)
			calls[dst] = append(calls[dst], at)
			prefix := netip.PrefixFrom(dst, dst.BitLen()).String()
			row := &apiv1.RouteWatchStatus{CheckedUnix: time.Now().Unix(), ZebraPrefix: prefix, KernelPrefix: prefix, VppPrefix: prefix}
			switch dst {
			case targets[0]:
				if at >= 5 {
					row.ZebraPrefix = ""
				}
			case targets[1]:
				row.VppPrefix = "0.0.0.0/0"
			case targets[2]:
				if at == 0 {
					row.ZebraPrefix = ""
				}
			case targets[3]:
				row.ZebraPrefix = ""
			case targets[4]:
				if at < 3 {
					row.ZebraPrefix = ""
				}
			}
			return row
		})
		synctest.Wait()
		first := m.routes()
		time.Sleep(2 * time.Second)
		synctest.Wait()
		rows := m.routes()
		if first[2].State != "unavailable" || rows[2].State != "ok" || rows[2].CheckedUnix != start.Unix()+1 ||
			rows[1].State != "pending" || rows[1].CheckedUnix != start.Unix() {
			t.Fatalf("incorrect startup snapshots: %v -> %v", first, rows)
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if rows[4].State != "unavailable" || m.routes()[4].State != "ok" {
			t.Fatal("expected recovery on the third retry")
		}
		time.Sleep(7 * time.Second)
		synctest.Wait()
		for i, want := range [][]int{{0, 5, 10}, {0, 5, 10}, {0, 1, 5, 10}, {0, 1, 2, 3, 5, 10}, {0, 1, 2, 3, 5, 10}} {
			if got := calls[targets[i]]; !slices.Equal(got, want) {
				t.Errorf("%v sampled at %v, want %v", targets[i], got, want)
			}
		}
		if row := m.routes()[1]; row.State != "mismatch" || row.LastMismatchUnix != start.Unix() {
			t.Fatal(row)
		}
	})
}

func TestRouteWatchSkipsThirdRetryWithoutBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var m routeMonitor
		start := time.Now()
		var calls []int64
		targets := []netip.Addr{netip.MustParseAddr("2001:db8::1")}
		go m.runRouteWatch(ctx, targets, func(_ context.Context, dst netip.Addr) *apiv1.RouteWatchStatus {
			calls = append(calls, time.Since(start).Milliseconds())
			time.Sleep(400 * time.Millisecond)
			return &apiv1.RouteWatchStatus{Destination: dst.String()}
		})
		time.Sleep(5500 * time.Millisecond)
		synctest.Wait()
		// At 4.2s a third retry would have only 800ms before the first tick.
		if !slices.Equal(calls, []int64{0, 1400, 2800, 5000}) {
			t.Fatalf("unexpected sample times (ms): %v", calls)
		}
	})
}

func TestRouteWatchSlowStartupAndCancellation(t *testing.T) {
	for _, stop := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var m routeMonitor
			targets, _ := parseRouteWatch("192.0.2.1,192.0.2.2,192.0.2.3,192.0.2.4")
			start := time.Now()
			var calls []int
			go m.runRouteWatch(ctx, targets, func(query context.Context, dst netip.Addr) *apiv1.RouteWatchStatus {
				calls = append(calls, int(time.Since(start)/time.Second))
				if !stop {
					<-query.Done()
				}
				return &apiv1.RouteWatchStatus{Destination: dst.String()}
			})
			synctest.Wait()
			if stop {
				cancel()
			}
			time.Sleep(5500 * time.Millisecond)
			synctest.Wait()
			want := []int{0, 1, 2, 3, 5}
			if stop {
				want = []int{0, 0, 0, 0}
			}
			if !slices.Equal(calls, want) {
				t.Fatalf("stop=%t: got %v, want %v", stop, calls, want)
			}
		})
	}
}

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
