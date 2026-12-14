package vpp

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/akam1o/arca-router/pkg/frr"
	pkgvpp "github.com/akam1o/arca-router/pkg/vpp"
)

type segmentClient struct {
	*accessClient
	pkgvpp.LACPClient
	pkgvpp.MultihomingClient
	status string
	flood  map[uint32]bool
}

func (c *segmentClient) LACPState(context.Context) (map[uint32]string, error) {
	return map[uint32]string{7: c.status}, nil
}

func (c *segmentClient) SetEVPNFlood(_ context.Context, idx uint32, enabled bool) error {
	c.flood[idx] = enabled
	return nil
}

func TestEVPNSegmentReconciliation(t *testing.T) {
	ctx := t.Context()
	c := &segmentClient{accessClient: &accessClient{MockClient: pkgvpp.NewMockClient()}, status: "distributing", flood: map[uint32]bool{}}
	p := NewVPPPlugin(c, nil, testLogger())
	if err := p.Init(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := p.Close(); err != nil {
			t.Error(err)
		}
	})
	port, err := c.CreateInterface(ctx, &pkgvpp.CreateInterfaceRequest{Type: pkgvpp.InterfaceTypeTap, Name: "ae0"})
	if err != nil {
		t.Fatal(err)
	}
	p.bonds["ae0"] = []string{"member"}
	p.ifaceIndex["member"] = 7
	var ops []string
	p.evpnCommand = func(_ context.Context, name string, args ...string) ([]byte, error) {
		ops = append(ops, name+" "+strings.Join(args, " "))
		return nil, nil
	}
	plan := evpnVXLANPlan{
		vni: 10100, bridgeID: 10100, dynamic: true, access: "ae0", accessIndex: port.SwIfIndex,
		esi: "03:02:00:00:00:00:01:00:00:64", mode: "all-active", preference: 500,
		request: pkgvpp.VXLANRequest{VNI: 10100, SourceAddress: net.ParseIP("192.0.2.1")},
	}
	if err := p.addDynamicVNI(ctx, plan, nil); err != nil {
		t.Fatal(err)
	}
	v := p.evpnSync[10100]
	partner, remote := netip.MustParseAddr("192.0.2.2"), netip.MustParseAddr("192.0.2.3")
	mac := [6]byte{2, 1, 2, 3, 4, 5}
	state := frr.EVPNState{Peers: map[netip.Addr]bool{partner: true, remote: true}, MACs: map[[6]byte]netip.Addr{mac: remote}}
	seg := frr.LocalSegment{Peers: []netip.Addr{partner}}
	sync := func() {
		t.Helper()
		if err := p.syncSegment(ctx, v, state, seg, nil); err != nil {
			t.Fatal(err)
		}
	}
	sync()
	if !slices.Contains(ops, "ip link set ara10100 up") || len(v.tunnels) != 0 {
		t.Fatal("must wait for zebra to acknowledge link up", ops)
	}
	seg.Up, seg.DF = true, true
	c.learned = map[[6]byte]bool{{2, 0, 0, 0, 0, 9}: true}
	sync()
	if !slices.Contains(ops, "bridge fdb replace 02:00:00:00:00:09 dev ara10100 master static vlan 100") {
		t.Fatal("did not promote synchronized MAC to local", ops)
	}
	if len(v.tunnels) != 1 || v.tunnels[remote] == nil || !c.flood[v.tunnels[remote].index] || !state.Peers[partner] {
		t.Fatal("incorrect split horizon or DF flood state")
	}
	seg.DF = false
	sync()
	if c.flood[v.tunnels[remote].index] || v.macs[mac] != remote {
		t.Fatal("non-DF must suppress BUM but retain known unicast")
	}
	alias := [6]byte{2, 0, 0, 0, 0, 61}
	state.Aliases = map[[6]byte]bool{alias: true, {2, 0, 0, 0, 0, 9}: true}
	sync()
	if idx, ok := c.EVPNMAC(10100, alias); !ok || idx != port.SwIfIndex || len(v.aliases) != 1 || v.access.advertised[alias] {
		t.Fatal("peer-only MAC must be delivered locally but never advertised back", v.aliases)
	}
	state.Aliases = nil
	sync()
	if _, ok := c.EVPNMAC(10100, alias); ok {
		t.Fatal("peer withdrawal left a static alias")
	}
	v.plan.mode = "single-active"
	sync()
	if len(v.tunnels) != 0 || len(v.macs) != 0 {
		t.Fatal("standby retained forwarding state")
	}
	seg.DF = true
	sync()
	failure := errors.New("zebra unavailable")
	if err := p.syncSegment(ctx, v, state, seg, failure); !errors.Is(err, failure) || v.df || c.flood[v.tunnels[remote].index] {
		t.Fatal("stale election retained flood permission", err)
	}
	c.status = "negotiating"
	sync()
	if len(v.tunnels) != 0 || !slices.Contains(ops, "ip link set ara10100 down") {
		t.Fatal("lost CE link did not withdraw", ops)
	}
	if err := p.removeDynamicVNI(ctx, v); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(ops[len(ops)-4:], []string{"ip link del arm10100", "ip link del ara10100", "ip link del arv10100", "ip link del arb10100"}) {
		t.Fatal("unexpected cleanup order", ops)
	}
}
