package vpp

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/akam1o/arca-router/internal/engine"
	"github.com/akam1o/arca-router/internal/model"
	pkgvpp "github.com/akam1o/arca-router/pkg/vpp"
)

type bondMigration struct {
	*pkgvpp.MockClient
	rollingBond
	drift bool
}

func (c *bondMigration) CheckLACP(_ context.Context, id uint32, ports []uint32, passive bool) (uint32, error) {
	c.actions = append(c.actions, fmt.Sprintf("check %d %v passive=%t", id, ports, passive))
	if c.drift && id == 2 {
		return 99, nil
	}
	return id + 10, nil
}

func TestLACPMemberMigration(t *testing.T) {
	old := &model.RouterConfig{Interfaces: map[string]*model.InterfaceConfig{
		"ae1": {LACP: true}, "ae2": {LACP: true, LACPPassive: true},
		"eth1": {Aggregate: "ae1"}, "eth2": {Aggregate: "ae2"}, "eth3": {Aggregate: "ae2"},
	}}
	next := old.Clone()
	next.Interfaces["eth3"].Aggregate = "ae1"
	c := &bondMigration{MockClient: pkgvpp.NewMockClient(), drift: true}
	p := NewVPPPlugin(c, nil, nil)
	p.ifaceIndex = map[string]uint32{"ae1": 11, "ae2": 12, "eth1": 1, "eth2": 2, "eth3": 3}
	p.bonds["ae1"], p.bonds["ae2"] = members(old, "ae1"), members(old, "ae2")
	var undo []func(context.Context) error
	ctx := t.Context()
	checks := []string{"check 1 [1] passive=false", "check 2 [2 3] passive=true"}
	if err := p.changeMembers(ctx, old, next, &undo); err == nil || len(undo) != 0 || !slices.Equal(c.actions, checks) {
		t.Fatalf("mutated before verifying both bonds: %v %v", c.actions, err)
	}
	c.drift = false
	c.actions = nil
	if err := p.changeMembers(ctx, old, next, &undo); err != nil {
		t.Fatal(err)
	}
	want := append(checks, "detach 3", "attach 11/3 passive=false")
	if !slices.Equal(c.actions, want) || !slices.Equal(p.bonds["ae1"], members(next, "ae1")) || !slices.Equal(p.bonds["ae2"], members(next, "ae2")) {
		t.Fatalf("migration: %v %+v", c.actions, p.bonds)
	}
	for _, reverse := range slices.Backward(undo) {
		if err := reverse(ctx); err != nil {
			t.Fatal(err)
		}
	}
	want = append(want, "detach 3", "attach 12/3 passive=true")
	if !slices.Equal(c.actions, want) || !slices.Equal(p.bonds["ae1"], members(old, "ae1")) || !slices.Equal(p.bonds["ae2"], members(old, "ae2")) {
		t.Fatalf("undo: %v %+v", c.actions, p.bonds)
	}
}

type vlanMigration struct {
	*pkgvpp.MockClient
	pkgvpp.VLANClient
	actions []string
	ports   map[pkgvpp.AccessVLAN]uint32
	next    uint32
}

func (c *vlanMigration) FindRoutedVLAN(_ context.Context, v pkgvpp.AccessVLAN, owner string) (uint32, error) {
	if owner != "arca:l3:eth0.1" {
		return 0, fmt.Errorf("wrong owner: %s", owner)
	}
	return c.ports[v], nil
}
func (c *vlanMigration) CreateAccessVLAN(_ context.Context, v pkgvpp.AccessVLAN, owner string) (uint32, error) {
	if c.ports[v] != 0 {
		return 0, errors.New("tag already in use")
	}
	c.next++
	c.ports[v] = c.next
	c.actions = append(c.actions, fmt.Sprintf("create %s %d/%d index %d", owner, v.Parent, v.Outer, c.next))
	return c.next, nil
}
func (c *vlanMigration) DeleteAccessVLAN(_ context.Context, idx uint32) error {
	for v, id := range c.ports {
		if id == idx {
			delete(c.ports, v)
			c.actions = append(c.actions, fmt.Sprintf("delete %d", idx))
			return nil
		}
	}
	return fmt.Errorf("unknown index %d", idx)
}
func (c *vlanMigration) SetInterfaceDown(_ context.Context, idx uint32) error {
	c.actions = append(c.actions, fmt.Sprintf("down %d", idx))
	return nil
}
func (c *vlanMigration) SetInterfaceUp(_ context.Context, idx uint32) error {
	c.actions = append(c.actions, fmt.Sprintf("up %d", idx))
	return nil
}
func (c *vlanMigration) SetInterfaceAddress(_ context.Context, idx uint32, addr *net.IPNet) error {
	c.actions = append(c.actions, fmt.Sprintf("address %d %s", idx, addr))
	return nil
}

func TestVLANMigrationRollbackUsesRecreatedIndex(t *testing.T) {
	ctx := t.Context()
	old := expandUnits(&model.RouterConfig{Interfaces: map[string]*model.InterfaceConfig{
		"eth0": {Units: map[int]*model.Unit{
			1: {VLANID: 100, Family: map[string]*model.AddressFamily{"inet": {Addresses: []string{"192.0.2.5/24"}}}},
			2: {VLANID: 200},
		}},
	}})
	next := old.Clone()
	next.Interfaces["eth0.1"].Units[1].VLANID = 200
	next.Interfaces["eth0.2"].Units[2].VLANID = 100
	v := pkgvpp.AccessVLAN{Parent: 7, Outer: 100}
	c := &vlanMigration{MockClient: pkgvpp.NewMockClient(), next: 20, ports: map[pkgvpp.AccessVLAN]uint32{v: 10}}
	if err := c.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	p := NewVPPPlugin(c, nil, nil)
	p.ifaceIndex = map[string]uint32{"eth0": 7, "eth0.1": 10, "eth0.2": 11}
	var undo []func(context.Context) error
	if staged, err := p.stageTags(ctx, old, next, &undo); err != nil || len(staged) != 0 || len(undo) != 0 {
		t.Fatalf("staged busy VLANs: %v %v", staged, err)
	}
	next.Interfaces["eth0.1"].Units[1].VLANID = 300
	next.Interfaces["eth0.2"].Units[2].VLANID = 200
	staged, err := p.stageTags(ctx, old, next, &undo)
	if err != nil || staged["eth0.1"] != 21 || c.ports[v] != 10 || p.ifaceIndex["eth0.1"] != 10 {
		t.Fatalf("stage disrupted active VLAN: %v %v", staged, err)
	}
	interim, err := p.retireUnits(ctx, old, next, &undo, filterSnapshots{})
	if err != nil || interim.Interfaces["eth0.1"] != nil || interim.Interfaces["eth0.2"] == nil || old.Interfaces["eth0.1"] == nil {
		t.Fatalf("retirement: %v", err)
	}
	for _, reverse := range slices.Backward(undo) {
		if err := reverse(ctx); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{"create arca:l3:eth0.1 7/300 index 21", "down 10", "delete 10", "create arca:l3:eth0.1 7/100 index 22", "address 22 192.0.2.5/24", "up 22", "delete 21"}
	if !slices.Equal(c.actions, want) || len(c.ports) != 1 || c.ports[v] != 22 || p.ifaceIndex["eth0.1"] != 22 {
		t.Fatalf("VLAN recovery: %v %+v", c.actions, p.ifaceIndex)
	}
}

type rollingBond struct {
	pkgvpp.LACPClient
	actions    []string
	samples    int
	failMember uint32
}

type filterMigration struct {
	*pkgvpp.MockClient
	calls []pkgvpp.Filters
	fail  error
}

func (c *filterMigration) FilterCounters(current []pkgvpp.AppliedFilter) (map[string]uint64, error) {
	out := map[string]uint64{}
	for _, f := range current {
		for _, label := range f.Labels {
			out[label] = f.Offset[label] + 10
		}
	}
	return out, nil
}

func (c *filterMigration) SetFilters(_ context.Context, idx uint32, name string, _, next pkgvpp.Filters) ([]pkgvpp.AppliedFilter, error) {
	if idx != 7 || name != "eth0" {
		return nil, fmt.Errorf("unexpected filter target %s/%d", name, idx)
	}
	c.calls = append(c.calls, next)
	// Ingress was inherited from the previous daemon. Only egress changes.
	result := []pkgvpp.AppliedFilter{{Index: 11, Direction: 0, Adopted: true, Labels: []string{"in"}}}
	if next[1][1].Name != "" {
		result = append(result, pkgvpp.AppliedFilter{Index: 12, Direction: 1, Labels: []string{"shared", "new"}})
		return result, c.fail
	}
	return result, nil
}

func TestFilterRollbackRetainsAdoptedDirection(t *testing.T) {
	ctx := t.Context()
	c := &filterMigration{MockClient: pkgvpp.NewMockClient(), fail: errors.New("partial install")}
	p := NewVPPPlugin(c, nil, nil)
	p.ifaceIndex["eth0"] = 7
	p.filters["eth0"] = []pkgvpp.AppliedFilter{
		{Index: 11, Direction: 0, Labels: []string{"in"}, Offset: map[string]uint64{"in": 3}},
		{Index: 9, Direction: 1, Labels: []string{"shared"}, Offset: map[string]uint64{"shared": 5}},
	}
	old := &model.RouterConfig{Interfaces: map[string]*model.InterfaceConfig{"eth0": {}}}
	next := old.Clone()
	next.Interfaces["eth0"].Units = map[int]*model.Unit{0: {Family: map[string]*model.AddressFamily{
		"inet": {Input: "ingress"}, "inet6": {Output: "egress6"},
	}}}
	var undo []func(context.Context) error
	snapshots := filterSnapshots{}
	err := p.updateFilters(ctx, engine.ComputeDiff(old, next), &undo, false, snapshots)
	if !errors.Is(err, c.fail) || len(undo) != 1 {
		t.Fatalf("missing partial undo: %v (%d actions)", err, len(undo))
	}
	got := p.filters["eth0"]
	if len(got) != 2 || got[0].Offset["in"] != 3 || got[1].Offset["shared"] != 15 || got[1].Offset["new"] != 0 || snapshots["eth0"]["in"] != 13 {
		t.Fatalf("counter offsets: %+v snapshots: %+v", got, snapshots)
	}
	if err := undo[0](ctx); err != nil {
		t.Fatal(err)
	}
	if len(c.calls) != 2 || c.calls[0][1][1].Name != "egress6" || c.calls[1][1][1].Name != "" || c.calls[1][0][0].Name != "ingress" {
		t.Fatalf("unexpected filter changes: %+v", c.calls)
	}
	if kept := p.filters["eth0"]; len(kept) != 1 || kept[0].Index != 11 || kept[0].Offset["in"] != 3 {
		t.Fatalf("inherited filter lost: %+v", kept)
	}
}

func (b *rollingBond) DetachLACP(_ context.Context, member uint32) error {
	b.actions = append(b.actions, fmt.Sprintf("detach %d", member))
	return nil
}

func (b *rollingBond) AttachLACP(_ context.Context, bond, member uint32, passive bool) error {
	b.actions = append(b.actions, fmt.Sprintf("attach %d/%d passive=%t", bond, member, passive))
	if passive && b.failMember == member {
		return errors.New("attach failed")
	}
	return nil
}

func (b *rollingBond) LACPState(context.Context) (map[uint32]string, error) {
	b.samples++
	state := map[uint32]string{1: "distributing", 2: "down"}
	if b.samples == 4 {
		state[1] = "collecting"
	}
	return state, nil
}

func TestRollingLACPRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client := &rollingBond{}
		var undo []func(context.Context) error
		ctx := t.Context()
		if err := rollLACP(ctx, client, 7, []uint32{1, 2}, true, &undo); err != nil {
			t.Fatal(err)
		}
		// One initial read, two good samples, a flap, then four stable samples.
		if client.samples != 8 {
			t.Fatalf("accepted unstable link after %d reads", client.samples)
		}
		want := []string{"detach 2", "attach 7/2 passive=true", "detach 1", "attach 7/1 passive=true"}
		if !slices.Equal(client.actions, want) {
			t.Fatalf("expected down member first: %v", client.actions)
		}
		ctx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
		defer cancel()
		if err := waitLACP(ctx, client, 2); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("down member: %v", err)
		}
	})
}

func TestRollingLACPPartialFailureUndo(t *testing.T) {
	client := &rollingBond{failMember: 1}
	var undo []func(context.Context) error
	if err := rollLACP(t.Context(), client, 7, []uint32{1, 2}, true, &undo); err == nil {
		t.Fatal("failed attach accepted")
	}
	for _, revert := range slices.Backward(undo) {
		if err := revert(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{
		"detach 2", "attach 7/2 passive=true", "detach 1", "attach 7/1 passive=true",
		"attach 7/1 passive=false", "detach 2", "attach 7/2 passive=false",
	}
	if !slices.Equal(client.actions, want) {
		t.Fatalf("unexpected recovery order: %v", client.actions)
	}
}

func TestTaggedBondDependencyOrder(t *testing.T) {
	cfg := &model.RouterConfig{Interfaces: map[string]*model.InterfaceConfig{
		"ge-0/0/1": {Aggregate: "ae0"},
		"ge-0/0/0": {Aggregate: "ae0"},
		"ae0": {LACP: true, Units: map[int]*model.Unit{
			0: {}, 10: {VLANID: 100}, 20: {VLANID: 200},
		}},
	}}
	if got := members(cfg, "ae0"); !slices.Equal(got, []string{"ge-0/0/0", "ge-0/0/1"}) {
		t.Fatalf("bond members: %v", got)
	}
	expanded := expandUnits(cfg)
	if len(expanded.Interfaces["ae0"].Units) != 1 || expanded.Interfaces["ae0"].Units[0] == nil {
		t.Fatal("only the untagged unit should stay on the parent")
	}
	want := []string{"ge-0/0/0", "ge-0/0/1", "ae0", "ae0.10", "ae0.20"}
	if got := portOrder(expanded.Interfaces, false); !slices.Equal(got, want) {
		t.Fatalf("creation order: %v", got)
	}
	diff := &engine.ConfigDiff{OldConfig: expanded, InterfacesRemoved: []string{"ae0", "ge-0/0/1", "ae0.20", "ae0.10"}}
	if got := removedPortOrder(diff); !slices.Equal(got, []string{"ae0.20", "ae0.10", "ae0", "ge-0/0/1"}) {
		t.Fatalf("removal order: %v", got)
	}
	expanded.Interfaces["ae0.10"].Units[10].VLANID = 101
	if cfg.Interfaces["ae0"].Units[10].VLANID != 100 || len(cfg.Interfaces) != 3 {
		t.Fatal("expansion modified the input snapshot")
	}
}

func TestBondIdentityOnlySharedForAllActive(t *testing.T) {
	vni := &model.EVPNVNI{AccessInterface: "ae0", ESI: "00:01:02:03:04:05:06:07:08:09", RedundancyMode: "single-active"}
	cfg := &model.RouterConfig{Protocols: &model.ProtocolsConfig{EVPN: &model.EVPNConfig{VNIs: map[int]*model.EVPNVNI{10: vni}}}}
	if got := bondESI(cfg, "ae0"); got != "" {
		t.Fatalf("single-active bond shares actor identity %q", got)
	}
	vni.RedundancyMode = "all-active"
	if bondESI(cfg, "ae0") != vni.ESI || bondESI(cfg, "ae1") != "" {
		t.Fatal("shared identity must be scoped to the all-active access interface")
	}
}
