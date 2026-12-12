package vpp

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"testing"

	"github.com/akam1o/arca-router/internal/engine"
	"github.com/akam1o/arca-router/internal/model"
	"github.com/akam1o/arca-router/pkg/frr"
	pkgvpp "github.com/akam1o/arca-router/pkg/vpp"
)

type irbClientStub struct {
	*pkgvpp.MockClient
	ops       []string
	failRoute bool
}

func (c *irbClientStub) CreateIRB(context.Context, uint32, uint32, [6]byte, bool) (uint32, error) {
	c.ops = append(c.ops, "create")
	return 42, nil
}
func (c *irbClientStub) DeleteIRB(context.Context, uint32, uint32, bool) error {
	c.ops = append(c.ops, "delete")
	return nil
}
func (c *irbClientStub) SetIRBNeighbor(_ context.Context, _ uint32, _ netip.Addr, _ [6]byte, add bool) error {
	c.ops = append(c.ops, map[bool]string{true: "+neighbor", false: "-neighbor"}[add])
	return nil
}
func (c *irbClientStub) SetIRBRoute(_ context.Context, table, idx uint32, _ netip.Prefix, _ netip.Addr, add bool) error {
	if table != 200 || idx != 42 || c.failRoute {
		return errors.New("route unavailable")
	}
	c.ops = append(c.ops, map[bool]string{true: "+route", false: "-route"}[add])
	return nil
}

func TestIRBRetryAndTableMigration(t *testing.T) {
	ctx := t.Context()
	c := &irbClientStub{MockClient: pkgvpp.NewMockClient(), failRoute: true}
	p := NewVPPPlugin(c, nil, testLogger())
	if err := p.Init(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	p.ifaceIndex["uplink"] = 1
	base := model.NewRouterConfig()
	base.Interfaces["uplink"] = &model.InterfaceConfig{}
	cfg := base.Clone()
	cfg.RoutingInstances = map[string]*model.RoutingInstance{"BLUE": {InstanceType: "vrf", RouteDistinguisher: "65000:200"}}
	cfg.Protocols = &model.ProtocolsConfig{EVPN: &model.EVPNConfig{VNIs: map[int]*model.EVPNVNI{
		20010: {VNI: 20010, Type: "l3", RoutingInstance: "BLUE", SourceInterface: "uplink", SourceAddress: "192.0.2.1"},
	}}}
	if err := p.ApplyChanges(ctx, engine.ComputeDiff(base, cfg)); err != nil {
		t.Fatal(err)
	}
	v := p.evpnSync[20010]
	peer := netip.MustParseAddr("192.0.2.2")
	want := frr.L3VNIState{RouterMAC: [6]byte{2, 0, 0, 0, 0, 1}, Peers: map[netip.Addr][6]byte{peer: {2, 0, 0, 0, 0, 2}}, Routes: map[netip.Prefix]map[netip.Addr]bool{netip.MustParsePrefix("172.23.2.0/24"): {peer: true}}}
	if err := p.syncIRB(ctx, v, want); err == nil || len(v.irb.routes) != 0 {
		t.Fatal("failed route was recorded")
	}
	c.failRoute = false
	for range 2 {
		if err := p.syncIRB(ctx, v, want); err != nil {
			t.Fatal(err)
		}
	}
	next := cfg.Clone()
	next.RoutingInstances["BLUE"].RouteDistinguisher = "65000:201"
	// A managed Linux VNI must stay in place until zebra has drained it.
	v.plan.managedL3 = true
	if err := p.ApplyChanges(ctx, engine.ComputeDiff(cfg, next)); err == nil || len(v.irb.routes) != 1 {
		t.Fatal("live managed VNI was reconfigured before withdrawal")
	}
	v.plan.managedL3 = false
	if err := p.ApplyChanges(ctx, engine.ComputeDiff(cfg, next)); err != nil {
		t.Fatal(err)
	}
	if p.evpnSync[20010].plan.routingTableID != 201 || !slices.Equal(c.ops, []string{"create", "+neighbor", "+route", "-route", "-neighbor", "delete"}) {
		t.Fatalf("stale table or unexpected operations: %v", c.ops)
	}
}
