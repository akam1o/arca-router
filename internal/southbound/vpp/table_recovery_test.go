package vpp

import (
	"context"
	"errors"
	"testing"

	"github.com/akam1o/arca-router/internal/engine"
	"github.com/akam1o/arca-router/internal/model"
	v "github.com/akam1o/arca-router/pkg/vpp"
)

type vrfFault struct {
	*v.MockClient
	fail string
}

var errVRFChange = errors.New("VRF operation failed")

func (c *vrfFault) EnsureLinuxVRFTracked(ctx context.Context, name string, id uint32) (bool, error) {
	created, err := c.MockClient.EnsureLinuxVRFTracked(ctx, name, id)
	if c.fail == "up" && created {
		return true, errVRFChange
	}
	return created, err
}

func (c *vrfFault) SetLinuxVRFMaster(ctx context.Context, port, name string) error {
	if c.fail == "master" && name == "red" {
		return errVRFChange
	}
	return c.MockClient.SetLinuxVRFMaster(ctx, port, name)
}
func (c *vrfFault) DeleteLinuxVRF(ctx context.Context, name string) error {
	if c.fail == "delete" && name == "blue" {
		return errVRFChange
	}
	return c.MockClient.DeleteLinuxVRF(ctx, name)
}
func (c *vrfFault) AddIPTable(ctx context.Context, table v.IPTable) error {
	if c.fail == "create6" && table.ID == 20 && table.IsIPv6 {
		return errVRFChange
	}
	return c.MockClient.AddIPTable(ctx, table)
}
func (c *vrfFault) DeleteIPTable(ctx context.Context, table v.IPTable) error {
	if table.ID == 10 && (c.fail == "delete6" && table.IsIPv6 || c.fail == "delete4" && !table.IsIPv6) {
		return errVRFChange
	}
	return c.MockClient.DeleteIPTable(ctx, table)
}
func (c *vrfFault) SetInterfaceTable(ctx context.Context, idx, table uint32, v6 bool) error {
	if c.fail == "bind6" && table == 20 && v6 {
		return errVRFChange
	}
	return c.MockClient.SetInterfaceTable(ctx, idx, table, v6)
}

func TestVRFMoveRollback(t *testing.T) {
	const port = "ge-0/0/0"
	snapshot := func(name, rd, ip string) *model.RouterConfig {
		cfg := model.NewRouterConfig()
		cfg.Interfaces[port] = &model.InterfaceConfig{Units: map[int]*model.Unit{0: {Family: map[string]*model.AddressFamily{
			"inet": {Addresses: []string{ip}}, "inet6": {Addresses: []string{"2001:db8::1/64"}},
		}}}}
		cfg.RoutingInstances = map[string]*model.RoutingInstance{name: {InstanceType: "vrf", RouteDistinguisher: rd, Interfaces: []string{port}}}
		return cfg
	}
	old, next := snapshot("blue", "65000:10", "192.0.2.1/24"), snapshot("red", "65000:20", "198.51.100.1/24")
	for _, failure := range []string{"create6", "up", "bind6", "master", "delete", "delete6", "delete4", "later", "renumber", "adopt", "downstream"} {
		t.Run(failure, func(t *testing.T) {
			ctx := t.Context()
			c := &vrfFault{MockClient: v.NewMockClient()}
			if err := c.Connect(ctx); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = c.Close() })
			iface, err := c.CreateInterface(ctx, &v.CreateInterfaceRequest{Type: v.InterfaceTypeAVF, Name: port})
			if err != nil {
				t.Fatal(err)
			}
			idx := iface.SwIfIndex
			p := NewVPPPlugin(c, nil, testLogger())
			p.ifaceIndex[port] = idx
			if _, err := p.applyRoutingInstanceChanges(ctx, engine.ComputeDiff(model.NewRouterConfig(), old), nil, true); err != nil {
				t.Fatal(err)
			}
			c.fail = failure
			adopted := failure == "adopt" || failure == "downstream"
			if adopted {
				if err := c.EnsureLinuxVRF(ctx, "red", 20); err != nil {
					t.Fatal(err)
				}
			}
			var undo []func(context.Context) error
			target, name := next, "red"
			if failure == "renumber" {
				target, name = snapshot("blue", "65000:20", "198.51.100.1/24"), "blue"
			}
			diff := engine.ComputeDiff(old, target)
			if failure == "downstream" {
				err = p.ApplyChanges(ctx, diff)
			} else {
				_, err = p.applyRoutingInstanceChanges(ctx, diff, &undo, true)
			}
			if failure == "later" || failure == "renumber" || adopted {
				if err != nil || !p.interfaceInTable(ctx, port, 20) || c.LinuxVRFMasters["ge0-0-0"] != name || c.LinuxVRFs[name] != 20 {
					t.Errorf("move: %v %v", err, c.LinuxVRFs)
				}
			} else if !errors.Is(err, errVRFChange) {
				t.Fatalf("expected %s error, got %v", failure, err)
			}
			if failure == "downstream" {
				err = p.RollbackChanges(ctx, diff)
			} else {
				err = p.executeRollback(ctx, undo)
			}
			if err != nil {
				t.Errorf("restore: %v", err)
			}
			for _, v6 := range []bool{false, true} {
				if !c.IPTableExists(10, v6) || c.IPTableExists(20, v6) || c.InterfaceTableID(idx, v6) != 10 {
					t.Errorf("IPv6=%t: old table present=%t current=%d", v6, c.IPTableExists(10, v6), c.InterfaceTableID(idx, v6))
				}
			}
			if c.LinuxVRFs["blue"] != 10 || c.LinuxVRFMasters["ge0-0-0"] != "blue" {
				t.Errorf("lost Linux VRF: %v %v", c.LinuxVRFs, c.LinuxVRFMasters)
			}
			if id, exists := c.LinuxVRFs["red"]; exists != adopted || exists && id != 20 {
				t.Errorf("changed initial Linux VRF inventory: %v", c.LinuxVRFs)
			}
			addrs := p.existingInterfaceAddresses(ctx, idx)
			if len(addrs) != 2 || !addrs["192.0.2.1/24"] || !addrs["2001:db8::1/64"] {
				t.Errorf("restored addresses: %v", addrs)
			}
		})
	}
}
