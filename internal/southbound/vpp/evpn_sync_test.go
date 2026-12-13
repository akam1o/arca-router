package vpp

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/akam1o/arca-router/internal/engine"
	"github.com/akam1o/arca-router/internal/model"
	"github.com/akam1o/arca-router/pkg/frr"
	pkgvpp "github.com/akam1o/arca-router/pkg/vpp"
)

type accessClient struct {
	*pkgvpp.MockClient
	learned map[[6]byte]bool
	err     error
}

type trunkClient struct {
	*pkgvpp.MockClient
	ports       map[pkgvpp.AccessVLAN]uint32
	failRewrite bool
	flushed     uint32
}

func (c *trunkClient) FlushAccessVLAN(_ context.Context, idx uint32) error {
	c.flushed = idx
	return nil
}

func (c *trunkClient) LearnedMACs(context.Context, uint32, uint32) (map[[6]byte]bool, error) {
	return map[[6]byte]bool{{2, 0, 0, 0, 0, 1}: true}, nil
}

func (c *trunkClient) FindAccessVLAN(_ context.Context, v pkgvpp.AccessVLAN, _ string) (uint32, error) {
	return c.ports[v], nil
}

func (c *trunkClient) CreateAccessVLAN(ctx context.Context, v pkgvpp.AccessVLAN, owner string) (uint32, error) {
	port, err := c.CreateInterface(ctx, &pkgvpp.CreateInterfaceRequest{Type: pkgvpp.InterfaceTypeTap, Name: owner})
	if err != nil {
		return 0, err
	}
	c.ports[v] = port.SwIfIndex
	return port.SwIfIndex, nil
}

func (c *trunkClient) EnableAccessVLAN(ctx context.Context, idx uint32, _ pkgvpp.AccessVLAN) error {
	if c.failRewrite {
		return errors.New("tag rewrite failed")
	}
	return c.SetInterfaceUp(ctx, idx)
}

func (c *trunkClient) DeleteAccessVLAN(_ context.Context, idx uint32) error {
	if _, attached := c.L2BridgeDomain(idx); attached {
		return errors.New("VLAN still attached")
	}
	for v, port := range c.ports {
		if port == idx {
			delete(c.ports, v)
			return nil
		}
	}
	return errors.New("unknown VLAN")
}

func TestEVPNTrunkRollback(t *testing.T) {
	ctx := t.Context()
	c := &trunkClient{MockClient: pkgvpp.NewMockClient(), ports: make(map[pkgvpp.AccessVLAN]uint32)}
	p := NewVPPPlugin(c, nil, testLogger())
	if err := p.Init(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := p.Close(); err != nil {
			t.Error(err)
		}
	})
	p.evpnCommand = func(context.Context, string, ...string) ([]byte, error) { return nil, nil }
	const trunk, src = "ge-0/0/1", "ge-0/0/0"
	initial := model.NewRouterConfig()
	for _, name := range []string{trunk, src} {
		port, err := c.CreateInterface(ctx, &pkgvpp.CreateInterfaceRequest{Type: pkgvpp.InterfaceTypeTap, Name: name})
		if err != nil {
			t.Fatal(err)
		}
		p.ifaceIndex[name] = port.SwIfIndex
		initial.Interfaces[name] = &model.InterfaceConfig{}
	}
	one := initial.Clone()
	one.Protocols = &model.ProtocolsConfig{EVPN: &model.EVPNConfig{VNIs: map[int]*model.EVPNVNI{
		10020: {VNI: 10020, Type: "l2", BridgeDomain: "blue", SourceInterface: src, SourceAddress: "192.0.2.1", AccessInterface: trunk, VLANID: 20},
	}}}
	if err := p.ApplyChanges(ctx, engine.ComputeDiff(initial, one)); err != nil {
		t.Fatal(err)
	}
	first := p.evpnSync[10020].accessPort()
	two := one.Clone()
	two.Protocols.EVPN.VNIs[11020] = &model.EVPNVNI{VNI: 11020, Type: "l2", BridgeDomain: "red", SourceInterface: src, SourceAddress: "192.0.2.1", AccessInterface: trunk, VLANID: 300, InnerVLANID: 20}
	diff := engine.ComputeDiff(one, two)
	c.failRewrite = true
	if err := p.ApplyChanges(ctx, diff); err == nil || !strings.Contains(err.Error(), "tag rewrite failed") {
		t.Fatalf("expected rewrite failure: %v", err)
	}
	if len(c.ports) != 1 || c.BridgeDomainExists(11020) || p.evpnSync[11020] != nil {
		t.Fatal("partial QinQ circuit leaked")
	}
	c.failRewrite = false
	if err := p.ApplyChanges(ctx, diff); err != nil {
		t.Fatal(err)
	}
	if len(c.ports) != 2 || p.evpnSync[11020].accessPort() == first {
		t.Fatal("trunk circuits not independent")
	}
	if err := p.ApplyChanges(ctx, engine.ComputeDiff(two, one)); err != nil {
		t.Fatal(err)
	}
	if bd, ok := c.L2BridgeDomain(first); !ok || bd != 10020 || len(c.ports) != 1 {
		t.Fatal("sibling VLAN disrupted")
	}
	if _, ok := c.L2BridgeDomain(p.ifaceIndex[trunk]); ok {
		t.Fatal("parent was bridged")
	}
	if err := c.SetInterfaceDown(ctx, p.ifaceIndex[trunk]); err != nil {
		t.Fatal(err)
	}
	v := p.evpnSync[10020]
	v.access.advertised[[6]byte{2, 0, 0, 0, 0, 1}] = true
	if err := p.syncVNI(ctx, v, frr.EVPNState{}); err != nil {
		t.Fatal(err)
	}
	if c.flushed != first || len(v.access.advertised) != 0 {
		t.Fatal("parent down retained stale VLAN MACs")
	}
}

func (c *accessClient) LearnedMACs(context.Context, uint32, uint32) (map[[6]byte]bool, error) {
	return c.learned, c.err
}

func TestEVPNAccessLifecycle(t *testing.T) {
	ctx := t.Context()
	client := &accessClient{MockClient: pkgvpp.NewMockClient()}
	p := NewVPPPlugin(client, nil, testLogger())
	if err := p.Init(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := p.Close(); err != nil {
			t.Error(err)
		}
	})
	port, err := client.CreateInterface(ctx, &pkgvpp.CreateInterfaceRequest{Type: pkgvpp.InterfaceTypeTap, Name: "tap1"})
	if err != nil {
		t.Fatal(err)
	}
	plan := evpnVXLANPlan{
		vni: 10020, bridgeID: 10020, dynamic: true, access: "tap1", accessIndex: port.SwIfIndex,
		request: pkgvpp.VXLANRequest{SourceAddress: net.ParseIP("10.0.13.1")},
	}
	var deleted, ops []string
	conflict := true
	p.evpnCommand = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if name == "bridge" {
			ops = append(ops, strings.Join(args, " "))
		} else if args[1] == "del" {
			deleted = append(deleted, args[2])
		} else if conflict && args[1] == "add" && args[2] == "arv10020" {
			return nil, errors.New("device exists")
		}
		return nil, nil
	}
	if err := p.addDynamicVNI(ctx, plan, nil); err == nil || client.BridgeDomainExists(10020) ||
		!slices.Equal(deleted, []string{"arb10020"}) {
		t.Fatalf("unsafe conflict cleanup: %v %v", deleted, err)
	}
	conflict = false
	if err := p.addDynamicVNI(ctx, plan, nil); err != nil {
		t.Fatal(err)
	}
	v := p.evpnSync[10020]
	local := [6]byte{2, 0, 0, 0, 0, 1}
	client.learned = map[[6]byte]bool{local: true}
	sync := func() error { return p.syncVNI(ctx, v, frr.EVPNState{}) }
	for range 2 {
		if err := sync(); err != nil {
			t.Fatal(err)
		}
	}
	client.learned = nil
	client.err = errors.New("truncated VPP dump")
	if err := sync(); err == nil || len(ops) != 1 {
		t.Fatalf("bad dump changed advertisements: %v %v", ops, err)
	}
	client.err = nil
	if err := sync(); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(ops, []string{
		"fdb add 02:00:00:00:00:01 dev ara10020 master static",
		"fdb del 02:00:00:00:00:01 dev ara10020 master static",
	}) {
		t.Fatalf("unexpected advertisements: %v", ops)
	}
	// A failed deletion is only idempotent if a complete dump confirms
	// that zebra has already removed the old local advertisement.
	v.access.advertised[local] = true
	command := p.evpnCommand
	dump := "null"
	p.evpnCommand = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if args[0] == "-j" {
			return []byte(dump), nil
		}
		return nil, errors.New("delete failed")
	}
	if err := sync(); err == nil || !v.access.advertised[local] {
		t.Fatal("incomplete read discarded an advertisement")
	}
	dump = "[]"
	if err := sync(); err != nil || v.access.advertised[local] {
		t.Fatal("did not reconcile an externally withdrawn MAC")
	}
	p.evpnCommand = command
	if err := p.removeDynamicVNI(ctx, v); err != nil || !slices.Equal(deleted[1:], []string{"ara10020", "arv10020", "arb10020"}) {
		t.Fatalf("cleanup: %v %v", deleted, err)
	}
}

func TestEVPNAccessMoveWhileRemoteAdvertised(t *testing.T) {
	ctx := t.Context()
	client := &accessClient{MockClient: pkgvpp.NewMockClient()}
	p := NewVPPPlugin(client, nil, testLogger())
	if err := p.Init(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	port, err := client.CreateInterface(ctx, &pkgvpp.CreateInterfaceRequest{Type: pkgvpp.InterfaceTypeTap, Name: "tap1"})
	if err != nil {
		t.Fatal(err)
	}
	var ops []string
	fail := true
	p.evpnCommand = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if name != "bridge" {
			return nil, nil
		}
		if args[0] == "-j" {
			return []byte("[]"), nil
		}
		ops = append(ops, args[1])
		if fail {
			return nil, errors.New("FDB busy")
		}
		return nil, nil
	}
	plan := evpnVXLANPlan{
		vni: 10020, bridgeID: 10020, dynamic: true, access: "tap1", accessIndex: port.SwIfIndex,
		request: pkgvpp.VXLANRequest{VNI: 10020, SourceAddress: net.ParseIP("192.0.2.1")},
	}
	if err := p.addDynamicVNI(ctx, plan, nil); err != nil {
		t.Fatal(err)
	}
	v := p.evpnSync[10020]
	peer := netip.MustParseAddr("192.0.2.2")
	mac := [6]byte{2, 0, 0, 0, 0, 2}
	remote := frr.EVPNState{Peers: map[netip.Addr]bool{peer: true}, MACs: map[[6]byte]netip.Addr{mac: peer}}
	if err := p.syncVNI(ctx, v, remote); err != nil || v.macs[mac] != peer {
		t.Fatalf("remote import: %v", err)
	}
	// VPP moved the entry before zebra observed the tenant frame.
	client.learned = map[[6]byte]bool{mac: true}
	if err := p.syncVNI(ctx, v, remote); err == nil || v.access.advertised[mac] || v.macs[mac].IsValid() {
		t.Fatal("failed FDB write lost the move or marked it complete")
	}
	fail = false
	if err := p.syncVNI(ctx, v, remote); err != nil || !v.access.advertised[mac] || remote.MACs[mac] != peer {
		t.Fatalf("move retry failed or modified FRR snapshot: %v", err)
	}
	if err := p.syncVNI(ctx, v, frr.EVPNState{Peers: remote.Peers}); err != nil {
		t.Fatal(err)
	}
	// A later remote win must supersede the old local learning without
	// waiting for the access port's five-minute aging timer.
	if err := p.syncVNI(ctx, v, remote); err != nil || v.macs[mac] != peer || v.access.advertised[mac] {
		t.Fatalf("move away failed: %v", err)
	}
	if !slices.Equal(ops, []string{"replace", "replace", "del"}) {
		t.Fatalf("unexpected FDB operations: %v", ops)
	}
	frozen := frr.EVPNState{Peers: remote.Peers, Duplicates: map[[6]byte]bool{mac: true}}
	for range 2 {
		if err := p.syncVNI(ctx, v, frozen); err != nil || v.macs[mac].IsValid() || v.access.advertised[mac] || len(ops) != 3 {
			t.Fatalf("duplicate originated a move: %v %v", err, ops)
		}
	}
	if err := p.syncVNI(ctx, v, frr.EVPNState{Peers: remote.Peers}); err != nil || !v.access.advertised[mac] || len(ops) != 4 {
		t.Fatalf("did not resume local learning: %v %v", err, ops)
	}
}

func TestDynamicEVPNReconcile(t *testing.T) {
	ctx := t.Context()
	client := pkgvpp.NewMockClient()
	p := NewVPPPlugin(client, nil, testLogger())
	if err := p.Init(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := p.Close(); err != nil {
			t.Error(err)
		}
	})
	const port = "ge-0/0/0"
	const id = 10020
	p.ifaceIndex[port] = 42
	before := model.NewRouterConfig()
	before.Interfaces[port] = &model.InterfaceConfig{}
	cfg := before.Clone()
	cfg.Protocols = &model.ProtocolsConfig{EVPN: &model.EVPNConfig{VNIs: map[int]*model.EVPNVNI{
		id: {VNI: id, Type: "l2", BridgeDomain: "lab", SourceInterface: port, SourceAddress: "10.0.13.1"},
	}}}
	diff := engine.ComputeDiff(before, cfg)
	if err := p.ValidateChanges(ctx, diff); err != nil {
		t.Fatal(err)
	}
	if err := p.ApplyChanges(ctx, diff); err != nil {
		t.Fatal(err)
	}
	a, b := netip.MustParseAddr("10.0.13.2"), netip.MustParseAddr("10.0.13.3")
	mac := [6]byte{2, 0, 0, 0, 0, 1}
	state := frr.EVPNState{
		Peers: map[netip.Addr]bool{a: true, b: true},
		MACs:  map[[6]byte]netip.Addr{mac: a},
	}
	reconcile := func() error { return p.reconcileEVPN(ctx, p.evpnSync[id], state) }
	client.SetInterfaceL2BridgeError = errors.New("attach failed")
	if err := reconcile(); err == nil {
		t.Fatal("missing attachment error")
	}
	client.SetInterfaceL2BridgeError = nil
	if err := reconcile(); err != nil {
		t.Fatal(err)
	}
	checkMAC := func(peer netip.Addr) {
		t.Helper()
		got, ok := client.EVPNMAC(id, mac)
		if !ok || got != p.evpnSync[id].tunnels[peer].index {
			t.Fatalf("MAC not installed on %s: %d", peer, got)
		}
	}
	checkMAC(a)
	p.syncEVPN(ctx, func(context.Context, int, netip.Addr) (frr.EVPNState, error) {
		return frr.EVPNState{}, errors.New("FRR unreachable")
	})
	checkMAC(a)
	state.MACs[mac] = b
	if err := reconcile(); err != nil {
		t.Fatal(err)
	}
	checkMAC(b)
	delete(state.Peers, b)
	client.DeleteVXLANError = errors.New("delete failed")
	if err := reconcile(); err == nil {
		t.Fatal("missing withdrawal error")
	}
	if _, ok := client.EVPNMAC(id, mac); ok {
		t.Fatal("MAC survived IMET withdrawal")
	}
	client.DeleteVXLANError = nil
	if err := reconcile(); err != nil {
		t.Fatal(err)
	}
	if len(p.evpnSync[id].tunnels) != 1 || p.evpnSync[id].tunnels[a] == nil {
		t.Fatal("unexpected remaining tunnels")
	}
	// Simulate a commit deleting and re-creating this VNI while vtysh runs.
	p.syncEVPN(ctx, func(context.Context, int, netip.Addr) (frr.EVPNState, error) {
		if err := p.RollbackChanges(ctx, diff); err != nil {
			t.Fatal(err)
		}
		if err := p.ApplyChanges(ctx, diff); err != nil {
			t.Fatal(err)
		}
		return state, nil
	})
	if len(p.evpnSync[id].tunnels) != 0 {
		t.Fatal("stale response programmed a replaced VNI")
	}
	if err := p.RollbackChanges(ctx, diff); err != nil {
		t.Fatal(err)
	}
	if client.BridgeDomainExists(id) || len(p.evpnSync) != 0 {
		t.Fatal("rollback left a dynamic VNI")
	}
}
