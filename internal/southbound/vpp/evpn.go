package vpp

import (
	"context"
	"fmt"
	"net"
	"sort"

	"github.com/akam1o/arca-router/internal/engine"
	"github.com/akam1o/arca-router/internal/model"
	"github.com/akam1o/arca-router/pkg/config"
	pkgvpp "github.com/akam1o/arca-router/pkg/vpp"
)

type evpnVXLANPlan struct {
	esi             string
	mode            string
	preference      int
	gateway         string
	gateway6        string
	dual            bool
	managedL3       bool
	vni             int
	bridgeID        uint32
	bridgeDomain    string
	routingInstance string
	routingTableID  uint32
	sourceInterface string
	request         pkgvpp.VXLANRequest
	dynamic         bool
	access          string
	accessIndex     uint32
	vlan            pkgvpp.AccessVLAN
}

// A route distinguisher change can move the BVI to another table without
// changing the VNI configuration itself. Compare plans before table teardown.
func evpnPlansChanged(diff *engine.ConfigDiff) bool {
	return diff != nil && (diff.EVPNChanged || diff.RoutingInstancesChanged &&
		diff.NewConfig != nil && diff.NewConfig.Protocols != nil && diff.NewConfig.Protocols.EVPN != nil)
}

func (p *VPPPlugin) validateEVPNChanges(diff *engine.ConfigDiff) error {
	if !evpnPlansChanged(diff) {
		return nil
	}
	_, err := p.evpnVXLANPlanMap(diff.NewConfig, nil, false)
	return err
}

// FRR 10.3 can lose its L3 VNI during EVPN route deletion if the Linux
// bridge disappears first. Check before touching the VRF or access VNIs.
func (p *VPPPlugin) checkIRBDrain(diff *engine.ConfigDiff) error {
	if !evpnPlansChanged(diff) || len(p.evpnSync) == 0 {
		return nil
	}
	for id, v := range p.evpnSync {
		if !v.plan.managedL3 || len(v.irb.routes) == 0 {
			continue
		}
		plans, err := p.evpnVXLANPlanMap(diff.NewConfig, p.ifaceIndex, false)
		if err != nil {
			return err
		}
		if !evpnPlansEqual(v.plan, plans[id]) {
			return fmt.Errorf("EVPN VNI %d: withdraw imported routes for %s before changing or removing the managed L3 VNI", id, v.plan.routingInstance)
		}
	}
	return nil
}

func (p *VPPPlugin) applyEVPNChanges(ctx context.Context, diff *engine.ConfigDiff, rollback *[]func(context.Context) error) error {
	oldPlans, err := p.evpnVXLANPlanMap(diff.OldConfig, p.ifaceIndex, true)
	if err != nil {
		return err
	}
	newPlans, err := p.evpnVXLANPlanMap(diff.NewConfig, p.ifaceIndex, true)
	if err != nil {
		return err
	}

	for _, plan := range evpnPlansToDelete(oldPlans, newPlans) {
		if err := p.deleteEVPNVXLAN(ctx, plan, rollback); err != nil {
			return err
		}
	}
	for _, plan := range evpnPlansToCreate(oldPlans, newPlans) {
		if err := p.createEVPNVXLAN(ctx, plan, rollback); err != nil {
			return err
		}
	}
	return nil
}

func (p *VPPPlugin) evpnVXLANPlanMap(cfg *model.RouterConfig, ifaceIndex map[string]uint32, requireIfIndex bool) (map[int]evpnVXLANPlan, error) {
	if cfg == nil || cfg.Protocols == nil || cfg.Protocols.EVPN == nil || len(cfg.Protocols.EVPN.VNIs) == 0 {
		return nil, nil
	}
	routingPlans, err := routingInstancePlanMap(cfg.RoutingInstances)
	if err != nil {
		return nil, err
	}

	ids := make([]int, 0, len(cfg.Protocols.EVPN.VNIs))
	for id := range cfg.Protocols.EVPN.VNIs {
		ids = append(ids, id)
	}
	sort.Ints(ids)

	plans := make(map[int]evpnVXLANPlan, len(ids))
	accessPorts := make(config.EVPNAccessPorts)
	managed := make(map[string]bool)
	dual := make(map[string]bool)
	for _, id := range ids {
		v := cfg.Protocols.EVPN.VNIs[id]
		if v != nil && v.GatewayAddress != "" {
			managed[v.RoutingInstance] = true
			if v.GatewayAddressV6 != "" {
				dual[v.RoutingInstance] = true
			}
		}
		if v == nil {
			continue
		}
		if err := accessPorts.Reserve(id, v.AccessInterface, v.VLANID, v.InnerVLANID); err != nil {
			return nil, err
		}
		if v.AccessInterface == "" {
			continue
		}
		name := v.AccessInterface
		if v.Type != "l2" || v.RemoteVTEP != "" || v.MulticastGroup != "" ||
			cfg.Interfaces[name] == nil || len(cfg.Interfaces[name].Units) != 0 {
			return nil, fmt.Errorf("EVPN VNI %d: access-interface %s requires a port without units on a dynamic L2 VNI", id, name)
		}
		if _, ok := ifaceIndex[name]; requireIfIndex && !ok {
			return nil, fmt.Errorf("EVPN VNI %d: access-interface %s missing in VPP", id, name)
		}
	}
	for _, id := range ids {
		vni := cfg.Protocols.EVPN.VNIs[id]
		if vni == nil {
			return nil, fmt.Errorf("EVPN VNI %d is nil", id)
		}
		if id <= 0 || id > 16777215 {
			return nil, fmt.Errorf("EVPN VNI %d: VXLAN VNI must be between 1 and 16777215", id)
		}
		if vni.Type != "l2" && vni.Type != "l3" {
			return nil, fmt.Errorf("EVPN VNI %d: VPP VXLAN dataplane supports only L2 or L3 VNIs", id)
		}
		if vni.Type == "l2" && vni.BridgeDomain == "" {
			return nil, fmt.Errorf("EVPN VNI %d: bridge-domain is required for VPP VXLAN L2 dataplane", id)
		}
		var routingTableID uint32
		if vni.Type == "l3" || vni.GatewayAddress != "" {
			plan, ok := routingPlans[vni.RoutingInstance]
			if !ok {
				return nil, fmt.Errorf("EVPN VNI %d: routing-instance %s is not configured for VPP VXLAN L3 dataplane", id, vni.RoutingInstance)
			}
			routingTableID = plan.tableID
		}
		dynamic := vni.MulticastGroup == "" && vni.RemoteVTEP == ""
		if vni.MulticastGroup != "" && vni.RemoteVTEP != "" {
			return nil, fmt.Errorf("EVPN VNI %d: multicast-group and remote-vtep are mutually exclusive for VPP VXLAN dataplane", id)
		}
		if vni.SourceInterface == "" {
			return nil, fmt.Errorf("EVPN VNI %d: source-interface is required for VPP VXLAN dataplane", id)
		}
		if accessPorts[vni.SourceInterface] != nil {
			return nil, fmt.Errorf("EVPN VNI %d: source-interface cannot be an access-interface", id)
		}
		if cfg.Interfaces == nil || cfg.Interfaces[vni.SourceInterface] == nil {
			return nil, fmt.Errorf("EVPN VNI %d: source-interface %s is not configured", id, vni.SourceInterface)
		}
		if dynamic {
			if vni.ESI != "" {
				if _, ok := p.client.(pkgvpp.MultihomingClient); !ok {
					return nil, fmt.Errorf("EVPN VNI %d: missing multihoming client", id)
				}
			}
			src := net.ParseIP(vni.SourceAddress).To4()
			if src == nil || !src.IsGlobalUnicast() {
				return nil, fmt.Errorf("EVPN VNI %d: dynamic %s requires an IPv4 source-address", id, vni.Type)
			}
			if _, ok := ifaceIndex[vni.SourceInterface]; requireIfIndex && !ok {
				return nil, fmt.Errorf("EVPN VNI %d: source-interface %s is not present in VPP", id, vni.SourceInterface)
			}
			if vni.Type == "l3" || vni.GatewayAddress != "" {
				if _, ok := p.client.(pkgvpp.IRBClient); !ok || routingTableID == 0 {
					return nil, fmt.Errorf("EVPN VNI %d: missing IRB client or tenant table", id)
				}
			}
			var vlan pkgvpp.AccessVLAN
			if vni.AccessInterface != "" && vni.VLANID != 0 {
				vlan = pkgvpp.AccessVLAN{Parent: ifaceIndex[vni.AccessInterface], Outer: uint16(vni.VLANID), Inner: uint16(vni.InnerVLANID)}
			}
			plans[id] = evpnVXLANPlan{
				esi: vni.ESI, mode: vni.RedundancyMode, preference: vni.DFPreference,
				vlan: vlan,
				vni:  id, bridgeID: uint32(id), bridgeDomain: vni.BridgeDomain,
				routingInstance: vni.RoutingInstance, routingTableID: routingTableID,
				gateway: vni.GatewayAddress, managedL3: vni.Type == "l3" && managed[vni.RoutingInstance],
				gateway6: vni.GatewayAddressV6, dual: vni.GatewayAddressV6 != "" || (vni.Type == "l3" && dual[vni.RoutingInstance]),
				dynamic: true, sourceInterface: vni.SourceInterface,
				access: vni.AccessInterface, accessIndex: ifaceIndex[vni.AccessInterface],
				request: pkgvpp.VXLANRequest{VNI: uint32(id), SourceAddress: src},
			}
			continue
		}

		dstValue := vni.MulticastGroup
		if dstValue == "" {
			dstValue = vni.RemoteVTEP
		}
		dst := net.ParseIP(dstValue)
		switch {
		case dst == nil:
			return nil, fmt.Errorf("EVPN VNI %d: VXLAN destination %s is invalid", id, dstValue)
		case vni.MulticastGroup != "" && !dst.IsMulticast():
			return nil, fmt.Errorf("EVPN VNI %d: multicast-group %s is invalid", id, vni.MulticastGroup)
		case vni.RemoteVTEP != "" && dst.IsMulticast():
			return nil, fmt.Errorf("EVPN VNI %d: remote-vtep %s must be a unicast address", id, vni.RemoteVTEP)
		}
		dst = normalizeIP(dst)
		src, err := evpnSourceAddress(cfg, vni, dst.To4() == nil)
		if err != nil {
			return nil, fmt.Errorf("EVPN VNI %d: %w", id, err)
		}
		if (src.To4() == nil) != (dst.To4() == nil) {
			return nil, fmt.Errorf("EVPN VNI %d: source-address and multicast-group address families must match", id)
		}

		var sourceIfIndex uint32
		if requireIfIndex {
			idx, ok := ifaceIndex[vni.SourceInterface]
			if !ok {
				return nil, fmt.Errorf("EVPN VNI %d: source-interface %s is not present in VPP", id, vni.SourceInterface)
			}
			if dst.IsMulticast() {
				sourceIfIndex = idx
			}
		}

		plans[id] = evpnVXLANPlan{
			vni:             id,
			bridgeID:        uint32(id),
			bridgeDomain:    vni.BridgeDomain,
			routingInstance: vni.RoutingInstance,
			routingTableID:  routingTableID,
			sourceInterface: vni.SourceInterface,
			request: pkgvpp.VXLANRequest{
				VNI:                     uint32(id),
				SourceAddress:           src,
				DestinationAddress:      dst,
				MulticastInterfaceIndex: sourceIfIndex,
				EncapsulationTable:      routingTableID,
				L3:                      vni.Type == "l3",
			},
		}
	}
	return plans, nil
}

func evpnSourceAddress(cfg *model.RouterConfig, vni *model.EVPNVNI, wantIPv6 bool) (net.IP, error) {
	if vni.SourceAddress != "" {
		src := net.ParseIP(vni.SourceAddress)
		if src == nil {
			return nil, fmt.Errorf("source-address %s is invalid", vni.SourceAddress)
		}
		return normalizeIP(src), nil
	}
	addresses, err := configuredInterfaceAddresses(cfg, vni.SourceInterface)
	if err != nil {
		return nil, err
	}
	for _, address := range addresses {
		if address == nil {
			continue
		}
		ip := normalizeIP(address.IP)
		if (ip.To4() == nil) == wantIPv6 {
			return ip, nil
		}
	}
	return nil, fmt.Errorf("source-address is required because source-interface %s has no configured address matching multicast-group family", vni.SourceInterface)
}

func normalizeIP(ip net.IP) net.IP {
	if ip4 := ip.To4(); ip4 != nil {
		return append(net.IP(nil), ip4...)
	}
	return append(net.IP(nil), ip.To16()...)
}

func evpnPlansToDelete(oldPlans, newPlans map[int]evpnVXLANPlan) []evpnVXLANPlan {
	var plans []evpnVXLANPlan
	for vni, oldPlan := range oldPlans {
		newPlan, exists := newPlans[vni]
		if !exists || !evpnPlansEqual(oldPlan, newPlan) {
			plans = append(plans, oldPlan)
		}
	}
	sort.Slice(plans, func(i, j int) bool { return plans[i].vni < plans[j].vni })
	return plans
}

func evpnPlansToCreate(oldPlans, newPlans map[int]evpnVXLANPlan) []evpnVXLANPlan {
	var plans []evpnVXLANPlan
	for vni, newPlan := range newPlans {
		oldPlan, exists := oldPlans[vni]
		if !exists || !evpnPlansEqual(oldPlan, newPlan) {
			plans = append(plans, newPlan)
		}
	}
	sort.Slice(plans, func(i, j int) bool { return plans[i].vni < plans[j].vni })
	return plans
}

func evpnPlansEqual(a, b evpnVXLANPlan) bool {
	return a.vni == b.vni &&
		a.dynamic == b.dynamic &&
		a.gateway == b.gateway && a.managedL3 == b.managedL3 &&
		a.gateway6 == b.gateway6 && a.dual == b.dual &&
		a.access == b.access && a.accessIndex == b.accessIndex && a.vlan == b.vlan &&
		a.esi == b.esi && a.mode == b.mode && a.preference == b.preference &&
		a.bridgeID == b.bridgeID &&
		a.bridgeDomain == b.bridgeDomain &&
		a.routingInstance == b.routingInstance &&
		a.routingTableID == b.routingTableID &&
		a.sourceInterface == b.sourceInterface &&
		a.request.VNI == b.request.VNI &&
		a.request.SourceAddress.Equal(b.request.SourceAddress) &&
		a.request.DestinationAddress.Equal(b.request.DestinationAddress) &&
		a.request.MulticastInterfaceIndex == b.request.MulticastInterfaceIndex &&
		a.request.EncapsulationTable == b.request.EncapsulationTable &&
		a.request.L3 == b.request.L3
}

func evpnBridgeDomain(plan evpnVXLANPlan) pkgvpp.BridgeDomain {
	return pkgvpp.BridgeDomain{
		SegmentAliases: plan.mode == "all-active",
		ID:             plan.bridgeID,
		Tag:            plan.bridgeDomain,
		Flood:          true,
		UUFlood:        true,
		Forward:        true,
		Learn:          true,
	}
}

func (p *VPPPlugin) createEVPNVXLAN(ctx context.Context, plan evpnVXLANPlan, rollback *[]func(context.Context) error) error {
	if plan.dynamic {
		return p.addDynamicVNI(ctx, plan, rollback)
	}
	if !plan.request.L3 {
		bridge := evpnBridgeDomain(plan)
		if err := p.client.AddBridgeDomain(ctx, bridge); err != nil {
			return fmt.Errorf("create bridge-domain %s/%d: %w", plan.bridgeDomain, plan.bridgeID, err)
		}
		if rollback != nil {
			bridgeID := plan.bridgeID
			*rollback = append(*rollback, func(ctx context.Context) error {
				return p.client.DeleteBridgeDomain(ctx, bridgeID)
			})
		}
	}

	vxlanIface, err := p.client.CreateVXLAN(ctx, plan.request)
	if err != nil {
		return fmt.Errorf("create VXLAN VNI %d: %w", plan.vni, err)
	}
	p.vxlanIfIndex[plan.vni] = vxlanIface.SwIfIndex
	if rollback != nil {
		planCopy := plan
		*rollback = append(*rollback, func(ctx context.Context) error {
			delete(p.vxlanIfIndex, planCopy.vni)
			return p.client.DeleteVXLAN(ctx, planCopy.request)
		})
	}

	if plan.request.L3 {
		if err := p.setEVPNVXLANL3Tables(ctx, vxlanIface.SwIfIndex, plan.routingTableID, 0); err != nil {
			return fmt.Errorf("bind VXLAN VNI %d to routing-instance %s table %d: %w", plan.vni, plan.routingInstance, plan.routingTableID, err)
		}
		if rollback != nil {
			ifIndex := vxlanIface.SwIfIndex
			tableID := plan.routingTableID
			*rollback = append(*rollback, func(ctx context.Context) error {
				return p.setEVPNVXLANL3Tables(ctx, ifIndex, 0, tableID)
			})
		}
	}

	if err := p.client.SetInterfaceUp(ctx, vxlanIface.SwIfIndex); err != nil {
		return fmt.Errorf("set VXLAN VNI %d interface up: %w", plan.vni, err)
	}
	if rollback != nil {
		ifIndex := vxlanIface.SwIfIndex
		*rollback = append(*rollback, func(ctx context.Context) error {
			return p.client.SetInterfaceDown(ctx, ifIndex)
		})
	}

	if !plan.request.L3 {
		if err := p.client.SetInterfaceL2Bridge(ctx, vxlanIface.SwIfIndex, plan.bridgeID, true); err != nil {
			return fmt.Errorf("attach VXLAN VNI %d to bridge-domain %d: %w", plan.vni, plan.bridgeID, err)
		}
		if rollback != nil {
			ifIndex := vxlanIface.SwIfIndex
			bridgeID := plan.bridgeID
			*rollback = append(*rollback, func(ctx context.Context) error {
				return p.client.SetInterfaceL2Bridge(ctx, ifIndex, bridgeID, false)
			})
		}
	}
	return nil
}

func (p *VPPPlugin) setEVPNVXLANL3Tables(ctx context.Context, ifIndex uint32, tableID uint32, rollbackTableID uint32) error {
	if err := p.client.SetInterfaceTable(ctx, ifIndex, tableID, false); err != nil {
		return fmt.Errorf("set IPv4 table: %w", err)
	}
	if err := p.client.SetInterfaceTable(ctx, ifIndex, tableID, true); err != nil {
		_ = p.client.SetInterfaceTable(ctx, ifIndex, rollbackTableID, false)
		return fmt.Errorf("set IPv6 table: %w", err)
	}
	return nil
}

func (p *VPPPlugin) deleteEVPNVXLAN(ctx context.Context, plan evpnVXLANPlan, rollback *[]func(context.Context) error) error {
	if plan.dynamic {
		v := p.evpnSync[plan.vni]
		if v == nil {
			return fmt.Errorf("dynamic VNI %d is not managed", plan.vni)
		}
		if err := p.removeDynamicVNI(ctx, v); err != nil {
			return err
		}
		if rollback != nil {
			*rollback = append(*rollback, func(ctx context.Context) error {
				return p.addDynamicVNI(ctx, plan, nil)
			})
		}
		return nil
	}
	var (
		ifIndex       uint32
		hadIfIndex    bool
		detached      bool
		downed        bool
		tunnelDeleted bool
		bridgeDeleted bool
	)
	if rollback != nil {
		planCopy := plan
		*rollback = append(*rollback, func(ctx context.Context) error {
			return p.restoreDeletedEVPNVXLAN(ctx, planCopy, ifIndex, hadIfIndex, detached, downed, tunnelDeleted, bridgeDeleted)
		})
	}

	if idx, ok := p.vxlanIfIndex[plan.vni]; ok {
		ifIndex = idx
		hadIfIndex = true
		if !plan.request.L3 {
			if err := p.client.SetInterfaceL2Bridge(ctx, ifIndex, plan.bridgeID, false); err != nil {
				return fmt.Errorf("detach VXLAN VNI %d from bridge-domain %d: %w", plan.vni, plan.bridgeID, err)
			}
			detached = true
		}
		if err := p.client.SetInterfaceDown(ctx, ifIndex); err != nil {
			return fmt.Errorf("set VXLAN VNI %d interface down: %w", plan.vni, err)
		}
		downed = true
	}
	if err := p.client.DeleteVXLAN(ctx, plan.request); err != nil {
		return fmt.Errorf("delete VXLAN VNI %d: %w", plan.vni, err)
	}
	tunnelDeleted = true
	delete(p.vxlanIfIndex, plan.vni)
	if !plan.request.L3 {
		if err := p.client.DeleteBridgeDomain(ctx, plan.bridgeID); err != nil {
			return fmt.Errorf("delete bridge-domain %s/%d: %w", plan.bridgeDomain, plan.bridgeID, err)
		}
		bridgeDeleted = true
	}
	return nil
}

func (p *VPPPlugin) restoreDeletedEVPNVXLAN(ctx context.Context, plan evpnVXLANPlan, ifIndex uint32, hadIfIndex bool, detached bool, downed bool, tunnelDeleted bool, bridgeDeleted bool) error {
	if tunnelDeleted {
		if !plan.request.L3 && bridgeDeleted {
			if err := p.client.AddBridgeDomain(ctx, evpnBridgeDomain(plan)); err != nil {
				return fmt.Errorf("restore bridge-domain %s/%d: %w", plan.bridgeDomain, plan.bridgeID, err)
			}
		}
		vxlanIface, err := p.client.CreateVXLAN(ctx, plan.request)
		if err != nil {
			return fmt.Errorf("restore VXLAN VNI %d: %w", plan.vni, err)
		}
		p.vxlanIfIndex[plan.vni] = vxlanIface.SwIfIndex
		if plan.request.L3 {
			if err := p.setEVPNVXLANL3Tables(ctx, vxlanIface.SwIfIndex, plan.routingTableID, 0); err != nil {
				return fmt.Errorf("restore VXLAN VNI %d routing table: %w", plan.vni, err)
			}
		}
		if err := p.client.SetInterfaceUp(ctx, vxlanIface.SwIfIndex); err != nil {
			return fmt.Errorf("restore VXLAN VNI %d interface up: %w", plan.vni, err)
		}
		if !plan.request.L3 {
			if err := p.client.SetInterfaceL2Bridge(ctx, vxlanIface.SwIfIndex, plan.bridgeID, true); err != nil {
				return fmt.Errorf("restore VXLAN VNI %d bridge membership: %w", plan.vni, err)
			}
		}
		return nil
	}
	if hadIfIndex && downed {
		if err := p.client.SetInterfaceUp(ctx, ifIndex); err != nil {
			return fmt.Errorf("restore VXLAN VNI %d interface up: %w", plan.vni, err)
		}
	}
	if !plan.request.L3 && hadIfIndex && detached {
		if err := p.client.SetInterfaceL2Bridge(ctx, ifIndex, plan.bridgeID, true); err != nil {
			return fmt.Errorf("restore VXLAN VNI %d bridge membership: %w", plan.vni, err)
		}
	}
	return nil
}

func reverseEVPNDiff(diff *engine.ConfigDiff) *engine.ConfigDiff {
	return &engine.ConfigDiff{
		OldConfig:   diff.NewConfig,
		NewConfig:   diff.OldConfig,
		OldEVPN:     diff.NewEVPN,
		NewEVPN:     diff.OldEVPN,
		EVPNChanged: diff.EVPNChanged,
	}
}
