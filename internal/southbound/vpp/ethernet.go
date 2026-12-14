package vpp

import (
	"context"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/akam1o/arca-router/internal/engine"
	"github.com/akam1o/arca-router/internal/model"
	"github.com/akam1o/arca-router/pkg/config"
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

func bondESI(cfg *model.RouterConfig, name string) string {
	if cfg.Protocols != nil && cfg.Protocols.EVPN != nil {
		for _, v := range cfg.Protocols.EVPN.VNIs {
			// Single-active uses distinct LACP systems so the CE selects
			// exactly one aggregator. Only all-active shares the actor MAC.
			if v != nil && v.AccessInterface == name && v.RedundancyMode == "all-active" {
				return v.ESI
			}
		}
	}
	return ""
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
		if prev != nil && prev.LACP != i.LACP {
			return fmt.Errorf("%s: cannot convert between physical and aggregate interfaces", name)
		}
		if prev != nil && i.LACP && bondESI(old, name) != bondESI(next, name) {
			return fmt.Errorf("%s: remove the aggregate and its VNI before changing the LACP segment identity", name)
		}
		for n, u := range i.Units {
			if prev != nil && prev.Units[n] != nil && (prev.Units[n].VLANID == 0) != (u.VLANID == 0) {
				return fmt.Errorf("%s unit %d: remove the unit before switching between tagged and untagged", name, n)
			}
		}
	}
	return nil
}

// Change members on the existing bond, preserving its index and child VLANs.
// Verify every affected bond before detaching anything, then release moved
// members before attaching them to their new aggregate.
func (p *VPPPlugin) changeMembers(ctx context.Context, old, next *model.RouterConfig, undo *[]func(context.Context) error) error {
	var rolling, detach, attach []func(context.Context) error
	for _, name := range slices.Sorted(maps.Keys(next.Interfaces)) {
		before, after := old.Interfaces[name], next.Interfaces[name]
		if before == nil || !before.LACP || !after.LACP {
			continue
		}
		prev, ports := members(old, name), members(next, name)
		modeChanged := before.LACPPassive != after.LACPPassive
		if !modeChanged && slices.Equal(prev, ports) {
			continue
		}
		c, ok := p.client.(pkgvpp.LACPClient)
		if !ok {
			return fmt.Errorf("LACP unavailable")
		}
		var indices []uint32
		for _, port := range prev {
			indices = append(indices, p.ifaceIndex[port])
		}
		slices.Sort(indices)
		id, err := strconv.ParseUint(strings.TrimPrefix(name, "ae"), 10, 32)
		if err != nil {
			return err
		}
		idx, err := c.CheckLACP(ctx, uint32(id), indices, before.LACPPassive)
		if err != nil {
			return err
		}
		if idx == 0 || idx != p.ifaceIndex[name] {
			return fmt.Errorf("bond %s changed outside arca", name)
		}
		// A pure mode change need not take all healthy links out at once.
		// Wait for each renegotiated link before touching the next one.
		if modeChanged && len(indices) > 1 && slices.Equal(prev, ports) {
			rolling = append(rolling, func(ctx context.Context) error {
				return rollLACP(ctx, c, idx, indices, after.LACPPassive, undo)
			})
			continue
		}
		for _, port := range prev {
			if !modeChanged && slices.Contains(ports, port) {
				continue
			}
			member := p.ifaceIndex[port]
			detach = append(detach, func(ctx context.Context) error {
				if err := c.DetachLACP(ctx, member); err != nil {
					return err
				}
				*undo = append(*undo, func(ctx context.Context) error {
					return c.AttachLACP(ctx, idx, member, before.LACPPassive)
				})
				return nil
			})
		}
		for _, port := range ports {
			if !modeChanged && slices.Contains(prev, port) {
				continue
			}
			member := p.ifaceIndex[port]
			if member == 0 {
				return fmt.Errorf("missing member %s", port)
			}
			attach = append(attach, func(ctx context.Context) error {
				if err := c.AttachLACP(ctx, idx, member, after.LACPPassive); err != nil {
					return err
				}
				*undo = append(*undo, func(ctx context.Context) error { return c.DetachLACP(ctx, member) })
				return nil
			})
		}
		attach = append(attach, func(context.Context) error {
			p.bonds[name] = ports
			*undo = append(*undo, func(context.Context) error { p.bonds[name] = prev; return nil })
			return nil
		})
	}
	for _, op := range slices.Concat(rolling, detach, attach) {
		if err := op(ctx); err != nil {
			return err
		}
	}
	return nil
}

func rollLACP(ctx context.Context, c pkgvpp.LACPClient, idx uint32, members []uint32, passive bool, undo *[]func(context.Context) error) error {
	state, err := c.LACPState(ctx)
	if err != nil {
		return err
	}
	// Try non-forwarding members first. Do not wait on a link that was
	// already down before the change.
	slices.SortStableFunc(members, func(a, b uint32) int {
		if (state[a] == "distributing") == (state[b] == "distributing") {
			return 0
		}
		if state[a] == "distributing" {
			return 1
		}
		return -1
	})
	for _, member := range members {
		if err := c.DetachLACP(ctx, member); err != nil {
			return err
		}
		*undo = append(*undo, func(ctx context.Context) error {
			return c.AttachLACP(ctx, idx, member, !passive)
		})
		if err := c.AttachLACP(ctx, idx, member, passive); err != nil {
			return err
		}
		*undo = append(*undo, func(ctx context.Context) error { return c.DetachLACP(ctx, member) })
		if state[member] == "distributing" {
			if err := waitLACP(ctx, c, member); err != nil {
				return err
			}
		}
	}
	return nil
}

func waitLACP(ctx context.Context, c pkgvpp.LACPClient, member uint32) error {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	// A partner can briefly report the previous collecting/distributing
	// state while its mux is still transitioning. Require stable samples.
	stable := 0
	for {
		state, err := c.LACPState(ctx)
		if err != nil {
			return err
		}
		if state[member] == "distributing" {
			stable++
			if stable >= 4 {
				return nil
			}
		} else {
			stable = 0
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("LACP member %d did not resume distributing; check peer activity: %w", member, ctx.Err())
		case <-ticker.C:
		}
	}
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

// Prepare unused target tags while the old units are still forwarding.
// Leave the new subinterfaces down until policy has been attached. Tags
// currently held by another unit (e.g. a swap) require the normal path.
func (p *VPPPlugin) stageTags(ctx context.Context, old, next *model.RouterConfig, undo *[]func(context.Context) error) (map[string]uint32, error) {
	staged := map[string]uint32{}
	for name, iface := range old.Interfaces {
		parent, suffix, tagged := strings.Cut(name, ".")
		if !tagged || next.Interfaces[name] == nil {
			continue
		}
		n, err := strconv.Atoi(suffix)
		if err != nil || iface.Units[n] == nil || next.Interfaces[name].Units[n] == nil {
			return nil, fmt.Errorf("invalid VLAN unit %s", name)
		}
		tag := next.Interfaces[name].Units[n].VLANID
		if tag == iface.Units[n].VLANID {
			continue
		}
		busy := false
		for other, port := range old.Interfaces {
			if strings.HasPrefix(other, parent+".") {
				for _, u := range port.Units {
					busy = busy || u.VLANID == tag
				}
			}
		}
		if busy {
			continue
		}
		c, ok := p.client.(routedClient)
		if !ok {
			return nil, fmt.Errorf("routed VLANs unavailable")
		}
		v := pkgvpp.AccessVLAN{Parent: p.ifaceIndex[parent], Outer: uint16(tag)}
		idx, err := c.CreateAccessVLAN(ctx, v, "arca:l3:"+name)
		if err != nil {
			return nil, fmt.Errorf("stage %s VLAN %d: %w", name, tag, err)
		}
		staged[name] = idx
		*undo = append(*undo, func(ctx context.Context) error { return c.DeleteAccessVLAN(ctx, idx) })
	}
	return staged, nil
}

// VPP cannot edit an exact-match VLAN in place. Retire old tags before
// activating replacements so two units can exchange tags in one transaction.
// Keep the tables themselves until the normal VRF cleanup phase.
func (p *VPPPlugin) retireUnits(ctx context.Context, old, next *model.RouterConfig, undo *[]func(context.Context) error, snapshots filterSnapshots) (*model.RouterConfig, error) {
	var interim *model.RouterConfig
	for name, iface := range old.Interfaces {
		parent, suffix, tagged := strings.Cut(name, ".")
		if !tagged {
			continue
		}
		n, err := strconv.Atoi(suffix)
		if err != nil || iface.Units[n] == nil {
			return nil, fmt.Errorf("invalid VLAN unit %s", name)
		}
		tag := iface.Units[n].VLANID
		if other := next.Interfaces[name]; other != nil && other.Units[n] != nil && other.Units[n].VLANID == tag {
			continue
		}
		c, ok := p.client.(routedClient)
		if !ok {
			return nil, fmt.Errorf("routed VLANs unavailable")
		}
		idx, err := c.FindRoutedVLAN(ctx, pkgvpp.AccessVLAN{Parent: p.ifaceIndex[parent], Outer: uint16(tag)}, "arca:l3:"+name)
		if err != nil {
			return nil, err
		}
		if idx == 0 || idx != p.ifaceIndex[name] {
			return nil, fmt.Errorf("VLAN %s changed outside arca", name)
		}
		if interim == nil {
			interim = old.Clone()
		}
		delete(interim.Interfaces, name)
		for _, ri := range interim.RoutingInstances {
			ri.Interfaces = slices.DeleteFunc(ri.Interfaces, func(s string) bool { return s == name })
		}
		if err := p.client.SetInterfaceDown(ctx, idx); err != nil {
			return nil, err
		}
		*undo = append(*undo, func(ctx context.Context) error { return p.client.SetInterfaceUp(ctx, p.ifaceIndex[name]) })
	}
	if interim == nil {
		return old, nil
	}
	retire := engine.ComputeDiff(old, interim)
	if err := p.updateFilters(ctx, retire, undo, true, snapshots); err != nil {
		return nil, err
	}
	plans, err := routingInstancePlanMap(old.RoutingInstances)
	if err != nil {
		return nil, err
	}
	tables := routingInterfaceBindings(plans)
	for _, name := range retire.InterfacesRemoved {
		if err := p.deleteVirtual(ctx, name, 2); err != nil {
			return nil, err
		}
		*undo = append(*undo, func(ctx context.Context) error {
			var ops []func(context.Context) error
			iface := old.Interfaces[name]
			if err := p.createPort(ctx, name, iface, old, &ops); err != nil {
				return err
			}
			if table := tables[name]; table != 0 {
				if err := p.setInterfaceTablePair(ctx, name, table, 0); err != nil {
					return err
				}
			}
			return p.applyAddresses(ctx, p.ifaceIndex[name], iface, &ops)
		})
	}
	return interim, nil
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
		if esi := bondESI(cfg, name); esi != "" {
			mh, ok := p.client.(pkgvpp.MultihomingClient)
			if !ok {
				return fmt.Errorf("%s: EVPN multihoming unavailable", name)
			}
			system, _, parseErr := config.ParseType3ESI(esi)
			if parseErr != nil {
				return parseErr
			}
			idx, created, err = mh.EnsureSegmentLACP(ctx, uint32(id), indices, i.LACPPassive, system)
		} else {
			idx, created, err = c.EnsureLACP(ctx, uint32(id), indices, i.LACPPassive)
		}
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

// Snapshots live for one transaction and its undo. Offsets for surviving
// terms move into the installed filter; adopted directions still have their
// live VPP counters, so only their previous offsets should be retained.
type filterSnapshots map[string]map[string]uint64

func (p *VPPPlugin) updateFilters(ctx context.Context, diff *engine.ConfigDiff, undo *[]func(context.Context) error, removed bool, snapshots filterSnapshots) error {
	return p.updateFilterSet(ctx, diff, undo, removed, snapshots, p.flow)
}

func (p *VPPPlugin) updateFilterSet(ctx context.Context, diff *engine.ConfigDiff, undo *[]func(context.Context) error, removed bool, snapshots filterSnapshots, next flowState) error {
	names := slices.Sorted(maps.Keys(diff.NewConfig.Interfaces))
	if removed {
		names = diff.InterfacesRemoved
	}
	for _, name := range names {
		before, after := portFilters(diff.OldConfig, name), portFilters(diff.NewConfig, name)
		p.flow.overlay(diff.OldConfig, name, &before)
		next.overlay(diff.NewConfig, name, &after)
		if reflect.DeepEqual(before, after) {
			continue
		}
		after[0][0].RecoverFlow = p.resumeEVPN && flowBindingFor(diff.NewConfig).input == name && before[0][0].Name == ""
		c, ok := p.client.(pkgvpp.FirewallClient)
		if !ok {
			return fmt.Errorf("firewall unavailable")
		}
		set := func(ctx context.Context, old, next pkgvpp.Filters) ([]pkgvpp.AppliedFilter, error) {
			idx := p.ifaceIndex[name]
			if idx == 0 {
				return nil, fmt.Errorf("missing firewall interface %s", name)
			}
			current := p.filters[name]
			if len(current) > 0 {
				counts, err := c.FilterCounters(current)
				if err != nil {
					p.log.Warn("cannot preserve ACL counters", "interface", name, "error", err)
				} else {
					if snapshots[name] == nil {
						snapshots[name] = map[string]uint64{}
					}
					maps.Copy(snapshots[name], counts)
				}
			}
			filters, err := c.SetFilters(ctx, idx, name, old, next)
			for k, f := range filters {
				if f.Adopted {
					for _, prev := range current {
						if prev.Index == f.Index {
							filters[k].Offset = prev.Offset
						}
					}
					continue
				}
				filters[k].Offset = make(map[string]uint64)
				for _, label := range f.Labels {
					filters[k].Offset[label] = snapshots[name][label]
				}
			}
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
