package vpp

import (
	"context"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/akam1o/arca-router/internal/engine"
	"github.com/akam1o/arca-router/internal/model"
	pkgvpp "github.com/akam1o/arca-router/pkg/vpp"
)

func hasEthernet(cfg *model.RouterConfig) bool {
	if cfg == nil {
		return false
	}
	if len(cfg.Firewall) > 0 {
		return true
	}
	for _, i := range cfg.Interfaces {
		if i == nil {
			continue
		}
		if i.LACP || i.Aggregate != "" {
			return true
		}
		for _, u := range i.Units {
			if u != nil && u.VLANID != 0 {
				return true
			}
		}
	}
	return false
}

func members(cfg *model.RouterConfig, name string) []string {
	var names []string
	for n, i := range cfg.Interfaces {
		if i.Aggregate == name {
			names = append(names, n)
		}
	}
	slices.Sort(names)
	return names
}

func checkEthernetChange(diff *engine.ConfigDiff) error {
	old, next := diff.OldConfig, diff.NewConfig
	if old == nil || next == nil {
		return fmt.Errorf("both configuration snapshots are required for Ethernet changes")
	}
	if err := next.ToLegacyConfig().ValidateEthernet(); err != nil {
		return err
	}
	for name, i := range next.Interfaces {
		prev := old.Interfaces[name]
		if prev != nil && (prev.LACP != i.LACP || i.LACP && !slices.Equal(members(old, name), members(next, name))) {
			return fmt.Errorf("%s: remove the aggregate before changing its member set", name)
		}
		for n, u := range i.Units {
			if prev != nil && prev.Units[n] != nil && prev.Units[n].VLANID != u.VLANID {
				return fmt.Errorf("%s unit %d: remove the unit before changing vlan-id", name, n)
			}
		}
	}
	return nil
}

// Expand only the VPP view. Each tagged unit becomes its own address and
// policy target; the original commit and the other plugins see Junos units.
func expandUnits(cfg *model.RouterConfig) *model.RouterConfig {
	out := cfg.Clone()
	for name, i := range cfg.Interfaces {
		for n, u := range i.Units {
			if u.VLANID == 0 {
				continue
			}
			delete(out.Interfaces[name].Units, n)
			out.Interfaces[fmt.Sprintf("%s.%d", name, n)] = &model.InterfaceConfig{Units: map[int]*model.Unit{n: u.Clone()}}
		}
	}
	return out
}

func portKind(name string, i *model.InterfaceConfig) int {
	if strings.Contains(name, ".") {
		return 2
	}
	if i != nil && i.LACP {
		return 1
	}
	return 0
}

func portOrder(ports map[string]*model.InterfaceConfig, reverse bool) []string {
	names := slices.Sorted(maps.Keys(ports))
	slices.SortStableFunc(names, func(a, b string) int { return portKind(a, ports[a]) - portKind(b, ports[b]) })
	if reverse {
		slices.Reverse(names)
	}
	return names
}

func removedPortOrder(diff *engine.ConfigDiff) []string {
	if diff.OldConfig == nil {
		return diff.InterfacesRemoved
	}
	removed := map[string]*model.InterfaceConfig{}
	for _, name := range diff.InterfacesRemoved {
		removed[name] = diff.OldConfig.Interfaces[name]
	}
	return portOrder(removed, true)
}

type routedClient interface {
	pkgvpp.VLANClient
	FindRoutedVLAN(context.Context, pkgvpp.AccessVLAN, string) (uint32, error)
}

func (p *VPPPlugin) createPort(ctx context.Context, name string, i *model.InterfaceConfig, cfg *model.RouterConfig, undo *[]func(context.Context) error) error {
	kind := portKind(name, i)
	if kind == 0 {
		return p.createInterface(ctx, name, i, undo)
	}
	var idx uint32
	var created bool
	var err error
	if kind == 1 {
		c, ok := p.client.(pkgvpp.LACPClient)
		if !ok {
			return fmt.Errorf("LACP unavailable")
		}
		ports := members(cfg, name)
		var indices []uint32
		for _, port := range ports {
			id := p.ifaceIndex[port]
			if id == 0 {
				return fmt.Errorf("missing member %s", port)
			}
			indices = append(indices, id)
		}
		slices.Sort(indices)
		id, err := strconv.ParseUint(strings.TrimPrefix(name, "ae"), 10, 32)
		if err != nil {
			return err
		}
		idx, created, err = c.EnsureLACP(ctx, uint32(id), indices)
		if err != nil {
			return err
		}
		p.bonds[name] = ports
	} else {
		c, ok := p.client.(routedClient)
		if !ok {
			return fmt.Errorf("routed VLANs unavailable")
		}
		parent, number, _ := strings.Cut(name, ".")
		n, err := strconv.Atoi(number)
		if err != nil || i.Units[n] == nil || p.ifaceIndex[parent] == 0 {
			return fmt.Errorf("invalid VLAN parent or unit %s", name)
		}
		v := pkgvpp.AccessVLAN{Parent: p.ifaceIndex[parent], Outer: uint16(i.Units[n].VLANID)}
		owner := "arca:l3:" + name
		idx, err = c.FindRoutedVLAN(ctx, v, owner)
		if err != nil {
			return err
		}
		if idx == 0 {
			idx, err = c.CreateAccessVLAN(ctx, v, owner)
			if err != nil {
				return err
			}
			created = true
		}
	}
	p.ifaceIndex[name] = idx
	*undo = append(*undo, func(ctx context.Context) error {
		if created {
			return p.deleteVirtual(ctx, name, kind)
		}
		delete(p.ifaceIndex, name)
		delete(p.bonds, name)
		return nil
	})
	if kind == 2 && created {
		err = p.client.SetInterfaceUp(ctx, idx)
	}
	return err
}

func (p *VPPPlugin) deleteVirtual(ctx context.Context, name string, kind int) error {
	idx := p.ifaceIndex[name]
	var err error
	if kind == 1 {
		err = p.client.(pkgvpp.LACPClient).DeleteLACP(ctx, idx)
	} else {
		err = p.client.(routedClient).DeleteAccessVLAN(ctx, idx)
	}
	if err != nil {
		return err
	}
	delete(p.ifaceIndex, name)
	delete(p.bonds, name)
	return nil
}

func (p *VPPPlugin) removePort(ctx context.Context, name string, cfg *model.RouterConfig, undo *[]func(context.Context) error) error {
	if cfg == nil || portKind(name, cfg.Interfaces[name]) == 0 {
		return p.removeInterface(ctx, name, undo)
	}
	i := cfg.Interfaces[name]
	if err := p.deleteVirtual(ctx, name, portKind(name, i)); err != nil {
		return err
	}
	*undo = append(*undo, func(ctx context.Context) error {
		var ops []func(context.Context) error
		if err := p.createPort(ctx, name, i, cfg, &ops); err != nil {
			return err
		}
		return p.applyAddresses(ctx, p.ifaceIndex[name], i, &ops)
	})
	return nil
}

func portFilters(cfg *model.RouterConfig, name string) (out pkgvpp.Filters) {
	i := cfg.Interfaces[name]
	if i == nil {
		return out
	}
	for _, unit := range i.Units {
		for f, family := range []string{"inet", "inet6"} {
			af := unit.Family[family]
			if af == nil {
				continue
			}
			for d, n := range []string{af.Input, af.Output} {
				if n != "" {
					out[d][f] = pkgvpp.FilterPolicy{Name: n, Terms: cfg.Firewall[family+"/"+n]}
				}
			}
		}
	}
	return out
}

func (p *VPPPlugin) updateFilters(ctx context.Context, diff *engine.ConfigDiff, undo *[]func(context.Context) error, removed bool) error {
	names := slices.Sorted(maps.Keys(diff.NewConfig.Interfaces))
	if removed {
		names = diff.InterfacesRemoved
	}
	for _, name := range names {
		before, after := portFilters(diff.OldConfig, name), portFilters(diff.NewConfig, name)
		if reflect.DeepEqual(before, after) {
			continue
		}
		c, ok := p.client.(pkgvpp.FirewallClient)
		if !ok {
			return fmt.Errorf("firewall unavailable")
		}
		set := func(ctx context.Context, old, next pkgvpp.Filters) ([]pkgvpp.AppliedFilter, error) {
			idx := p.ifaceIndex[name]
			if idx == 0 {
				return nil, fmt.Errorf("missing firewall interface %s", name)
			}
			filters, err := c.SetFilters(ctx, idx, name, old, next)
			if filters != nil {
				if len(filters) == 0 {
					delete(p.filters, name)
				} else {
					p.filters[name] = filters
				}
			}
			if err != nil {
				return filters, fmt.Errorf("apply filters on %s: %w", name, err)
			}
			return filters, nil
		}
		installed, err := set(ctx, before, after)
		if installed != nil {
			// A failed startup must not detach ACLs inherited from the
			// previous daemon, including a partially adopted direction.
			for _, f := range installed {
				if f.Adopted {
					before[f.Direction] = after[f.Direction]
				}
			}
			if !reflect.DeepEqual(before, after) {
				*undo = append(*undo, func(ctx context.Context) error { _, err := set(ctx, after, before); return err })
			}
		}
		if err != nil {
			return err
		}
	}
	return nil
}
