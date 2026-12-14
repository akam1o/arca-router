package vpp

import (
	"context"
	"net/netip"
	"os"
	"testing"
	"time"
)

// TestSegmentLab is called inside each disposable VPP mount namespace.
func TestSegmentLab(t *testing.T) {
	node := os.Getenv("ARCA_SR_NODE")
	if node == "" {
		t.Skip("requires scripts/segment-lab.py")
	}
	if _, err := os.Stat("/run/arca-sr-private"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	client := NewGovppClientWithOptions(GovppClientOptions{SocketPath: "/run/vpp/api.sock"})
	check(client.Connect(ctx))
	defer func() { check(client.Close()) }()
	s := client.(SegmentClient)
	index := func(name string) uint32 {
		ifaces, err := client.ListInterfaces(ctx)
		check(err)
		for _, iface := range ifaces {
			if iface.Name == name {
				return iface.SwIfIndex
			}
		}
		t.Fatalf("missing %s", name)
		return 0
	}
	addr := netip.MustParseAddr
	add := os.Getenv("ARCA_SR_DELETE") != "1"
	mid, end := addr("2001:db8:300::1"), addr("2001:db8:400::1")
	switch node {
	case "A":
		label := SegmentLabel{16003, index("host-toC"), 16003, addr("10.0.13.2")}
		p4 := SegmentPolicy{BindingLabel: 24001, Labels: []uint32{16003, 16004}}
		p6 := SegmentPolicy{BindingSID: addr("2001:db8:100::10"), Source: addr("2001:db8:13::1"), SIDs: []netip.Addr{mid, end}}
		if add {
			check(s.SetSegmentLabel(ctx, label, true))
			check(s.SetSegmentPolicy(ctx, p4, true))
			check(s.SetSegmentPolicy(ctx, p6, true))
		}
		check(s.SetSteering(ctx, netip.MustParsePrefix("10.0.46.130/32"), p4, add))
		check(s.SetSteering(ctx, netip.MustParsePrefix("2001:db8:46::130/128"), p6, add))
		if !add {
			check(s.SetSegmentPolicy(ctx, p6, false))
			check(s.SetSegmentPolicy(ctx, p4, false))
			check(s.SetSegmentLabel(ctx, label, false))
		}
	case "C":
		check(s.SetLocalSID(ctx, mid, "end", add))
		check(s.SetSegmentLabel(ctx, SegmentLabel{16003, index("host-toD"), 3, addr("10.0.34.2")}, add))
	case "D":
		check(s.SetLocalSID(ctx, end, "end.dt6", add))
		check(s.SetSegmentLabel(ctx, SegmentLabel{Label: 16004}, add))
	default:
		t.Fatalf("unexpected node %s", node)
	}
}
