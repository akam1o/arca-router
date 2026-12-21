package main

import (
	"context"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	apiv1 "github.com/akam1o/arca-router/api/v1"
)

func TestRouteWatchPartialSources(t *testing.T) {
	var b strings.Builder
	writeRouteWatchMetrics(&b, []*apiv1.RouteWatchStatus{
		{Destination: "10.42.2.2", KernelPrefix: "10.42.2.0/24", VppPrefix: "10.42.2.0/24", State: "unavailable"},
		{Destination: "2001:db8::2", ZebraPrefix: "::/0", KernelPrefix: "2001:db8::/64", VppPrefix: "::/0", State: "pending"},
	})
	for _, want := range []string{
		`prefix_available{destination="10.42.2.2",source="zebra"} 0`,
		`prefix_equal{destination="10.42.2.2",pair="linux_vpp"} 1`,
		`prefix_equal{destination="2001:db8::2",pair="zebra_linux"} 0`,
		`prefix_equal{destination="2001:db8::2",pair="zebra_vpp"} 1`,
	} {
		if !strings.Contains(b.String(), want) {
			t.Error(want)
		}
	}
	if strings.Contains(b.String(), `destination="10.42.2.2",pair="zebra_`) {
		t.Fatal("missing prefix reported as mismatch")
	}
}

func TestZebraObservations(t *testing.T) {
	const row = "0 0 519 800405f5 0 0 0 2 10 15641\n"
	const other = "0 0 123 11800111 0 0 0 2 99 15644\n"
	for _, table := range []string{other, row + row, "0 0 1 800405f5", strings.Replace(row, "10", "bad", 1)} {
		if _, err := zebraCandidate(table); err == nil {
			t.Error(table)
		}
	}
	stat := "520 (zebra) S " + strings.Repeat("0 ", 18) + "1765"
	files := map[string]string{"/run/frr/zebra.pid": "520\n", "/proc/520/stat": stat, "/proc/net/netlink": other + row}
	read := func(path string) ([]byte, error) {
		if v, ok := files[path]; ok {
			return []byte(v), nil
		}
		return nil, os.ErrNotExist
	}
	var m, candidate routeMonitor
	sample := func() *zebraSample {
		m.sampleZebra(&candidate, read, time.Unix(42, 0))
		return m.zebra.Load()
	}
	first := sample()
	if !first.seen || !first.candidate.Available || first.candidate.ObservedDrops != 0 {
		t.Fatal(first)
	}
	files["/proc/net/netlink"] = strings.Replace(row, "10", "17", 1)
	if sample().candidate.ObservedDrops != 7 {
		t.Fatal("missed drops")
	}
	delete(files, "/proc/net/netlink")
	if s := sample(); !s.seen || s.candidate.Available {
		t.Fatal(s)
	}
	for _, bad := range []string{"", "520 (bgpd) S", strings.Replace(stat, " S ", " Z ", 1), stat + "x"} {
		files["/proc/520/stat"] = bad
		if sample().seen {
			t.Error(bad)
		}
	}
	files["/proc/520/stat"] = stat + "1"
	files["/proc/net/netlink"] = "0 0 725 800404ec 0 0 0 2 3 8345"
	var b strings.Builder
	writeZebraMetrics(&b, nil)
	writeZebraMetrics(&b, sample())
	for _, want := range []string{"process_observed 1", "process_changes_total 1", "candidate_available 1", "candidate_socket_drops 3", "candidate_observed_drops_total 10", "checked_timestamp_seconds 42"} {
		if !strings.Contains(b.String(), want+"\n") {
			t.Error(want)
		}
	}
	delete(files, "/run/frr/zebra.pid")
	if sample().seen || first.candidate.SocketDrops != 10 || m.snapshot() != nil {
		t.Fatal("invalid baseline or leaked VPP state")
	}
}

func TestZebraWatchStops(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var m routeMonitor
		go m.watchZebra(ctx)
		time.Sleep(1500 * time.Millisecond)
		cancel()
		synctest.Wait()
		if s := m.zebra.Load(); s == nil || s.checked != time.Now().Unix() {
			t.Fatal(s)
		}
	})
}

func TestZebraDebianLive(t *testing.T) {
	if os.Getenv("ARCA_TEST_LIVE_ZEBRA") != "1" {
		t.Skip("requires Debian FRR in the current namespace")
	}
	var m, candidate routeMonitor
	m.sampleZebra(&candidate, os.ReadFile, time.Now())
	var b strings.Builder
	s := m.zebra.Load()
	writeZebraMetrics(&b, s)
	t.Log(b.String())
	if !s.seen || !s.candidate.Available {
		t.Fatal("missing process or subscription")
	}
}
