package grpc

import (
	"net/netip"
	"os"
	"os/exec"
	"strings"
	"testing"

	apiv1 "github.com/akam1o/arca-router/api/v1"
	"github.com/akam1o/arca-router/internal/engine"
	"github.com/akam1o/arca-router/internal/model"
	sbvpp "github.com/akam1o/arca-router/internal/southbound/vpp"
	"github.com/akam1o/arca-router/pkg/config"
	"github.com/akam1o/arca-router/pkg/device"
	"github.com/akam1o/arca-router/pkg/vpp"
)

func TestForwardingLab(t *testing.T) {
	if os.Getenv("ARCA_PATH_LAB") != "1" {
		t.Skip("requires scripts/forwarding-lab.py")
	}
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	_, err := os.Stat("/run/private-path-lab")
	check(err)
	ctx := t.Context()
	client := vpp.NewGovppClientWithOptions(vpp.GovppClientOptions{SocketPath: "/run/vpp/api.sock", StatsSocketPath: "/run/vpp/stats.sock"})
	hw := &device.HardwareConfig{Interfaces: []device.PhysicalInterface{
		{Name: "ge-0/0/0", PCI: "0000:01:00.0"},
		{Name: "ge-0/0/1", PCI: "0000:02:00.0"},
	}}
	plugin := sbvpp.NewVPPPlugin(client, hw, testLogger())
	check(plugin.Init(ctx))
	defer func() { check(plugin.Close()) }()
	ports, err := client.ListInterfaces(ctx)
	check(err)
	idx := map[string]uint32{}
	for _, p := range ports {
		idx[p.Name] = p.SwIfIndex
	}
	if idx["host-left"] == 0 || idx["host-right"] == 0 {
		t.Fatal(idx)
	}
	cfg, err := config.NewParser(strings.NewReader(`set interfaces ge-0/0/0 unit 0 family inet address 192.0.2.1/24
set interfaces ge-0/0/1 unit 0 family inet address 198.51.100.1/24
set interfaces ge-0/0/0 unit 0 family inet filter input EDGE
set firewall family inet filter EDGE term block from destination-address 198.51.100.3/32
set firewall family inet filter EDGE term block then discard
set firewall family inet filter EDGE term pass then accept
`)).Parse()
	check(err)
	check(cfg.Validate())
	running := model.FromLegacyConfig(cfg)
	eng := engine.NewEngine(nil, testLogger())
	eng.InitializeRunning(running, 1)
	s := NewServer(eng, nil, testLogger())
	s.SetInterfaceStateCollector(plugin)
	var filters vpp.Filters
	filters[0][0] = vpp.FilterPolicy{Name: "EDGE", Terms: running.Firewall["inet/EDGE"]}
	fw := client.(vpp.FirewallClient)
	active, err := fw.SetFilters(ctx, idx["host-left"], "host-left", vpp.Filters{}, filters)
	check(err)
	for _, tc := range []struct {
		suffix, term, neighbor string
		pass                   bool
	}{
		{"2", "pass accept", "Neighbor: ", true},
		{"3", "block discard", "Neighbor: ", false},
		{"99", "pass accept", "unresolved", false},
	} {
		dst := "198.51.100." + tc.suffix
		out, err := s.GetForwardingPath(ctx, &apiv1.GetForwardingPathRequest{Source: "192.0.2.2", Destination: dst, Ingress: "ge-0/0/0", Protocol: "icmp"})
		check(err)
		t.Log(out)
		for _, want := range []string{"FRR: 198.51.100.0/24 connected", "interface ge-0/0/1", "Effective MTU: 1500", tc.term, tc.neighbor} {
			if !strings.Contains(out, want) {
				t.Fatalf("missing %q", want)
			}
		}
		before, err := client.ListInterfaceCounters(ctx)
		check(err)
		counts, err := fw.FilterCounters(active)
		check(err)
		probe := exec.CommandContext(ctx, "nsenter", "-t", os.Getenv("ARCA_PATH_SOURCE"), "-n", "ping", "-n", "-c", "3", "-i", "0.2", "-W", "1", dst)
		reply, err := probe.CombinedOutput()
		t.Log(string(reply))
		if (err == nil) != tc.pass || (tc.pass && !strings.Contains(string(reply), "3 received")) {
			t.Fatal("unexpected delivery", err)
		}
		after, err := client.ListInterfaceCounters(ctx)
		check(err)
		now, err := fw.FilterCounters(active)
		check(err)
		rx := after[idx["host-left"]].RxPackets - before[idx["host-left"]].RxPackets
		tx := after[idx["host-right"]].TxPackets - before[idx["host-right"]].TxPackets
		t.Logf("ingress=%d egress=%d ACL before=%v after=%v", rx, tx, counts, now)
		if rx < 3 || (tc.pass && tx < 3) || (tc.suffix == "3" && tx != 0) {
			t.Fatal("counter mismatch")
		}
		matched := false
		for k, v := range now {
			if strings.Contains(k, strings.Fields(tc.term)[0]) && v-counts[k] == 3 {
				matched = true
			}
		}
		if !matched {
			t.Fatal("predicted ACL did not count three probes")
		}
	}
	segments := client.(vpp.SegmentClient)
	check(segments.SetSegmentLabel(ctx, vpp.SegmentLabel{Label: 16003, OutLabel: 16003, Interface: idx["host-right"], NextHop: netip.MustParseAddr("198.51.100.2")}, true))
	running.Protocols = &model.ProtocolsConfig{SegmentRouting: &config.SegmentRoutingConfig{
		Policies: []config.SegmentPolicy{
			{Name: "BLUE", BindingSID: "24001", Segments: []string{"16003", "16004"}},
			{Name: "GREEN", BindingSID: "2001:db8:100::10", Source: "2001:db8:1::1", Segments: []string{"2001:db8:1::2", "2001:db8:400::1"}},
		},
		Steering: []config.SegmentSteering{{Prefix: "203.0.113.10/32", Policy: "BLUE"}, {Prefix: "203.0.113.20/32", Policy: "GREEN"}},
	}}
	eng.InitializeRunning(running, 2)
	for i, policy := range []vpp.SegmentPolicy{
		{BindingLabel: 24001, Labels: []uint32{16003, 16004}},
		{BindingSID: netip.MustParseAddr("2001:db8:100::10"), Source: netip.MustParseAddr("2001:db8:1::1"), SIDs: []netip.Addr{netip.MustParseAddr("2001:db8:1::2"), netip.MustParseAddr("2001:db8:400::1")}},
	} {
		prefix := netip.MustParsePrefix(running.Protocols.SegmentRouting.Steering[i].Prefix)
		check(segments.SetSegmentPolicy(ctx, policy, true))
		check(segments.SetSteering(ctx, prefix, policy, true))
		dst := prefix.Addr().String()
		out, err := s.GetForwardingPath(ctx, &apiv1.GetForwardingPathRequest{Source: "192.0.2.2", Destination: dst, Ingress: "ge-0/0/0", Protocol: "icmp"})
		check(err)
		t.Log(out)
		if !strings.Contains(out, "Effective MTU: "+[]string{"1492", "1420"}[i]) || !strings.Contains(out, "interface ge-0/0/1") {
			t.Fatal("incorrect steering diagnosis")
		}
		// The CE captures the encapsulated packet without terminating SR.
		probe := exec.CommandContext(ctx, "nsenter", "-t", os.Getenv("ARCA_PATH_SOURCE"), "-n", "ping", "-n", "-c", "1", "-W", "1", dst)
		reply, _ := probe.CombinedOutput()
		if !strings.Contains(string(reply), "1 packets transmitted") {
			t.Fatal(string(reply))
		}
	}
}
