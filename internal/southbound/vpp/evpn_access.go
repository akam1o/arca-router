package vpp

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os/exec"
	"strconv"
	"time"

	pkgvpp "github.com/akam1o/arca-router/pkg/vpp"
)

// Linux supplies zebra's VNI and local FDB notifications. The tenant port
// belongs only to VPP; no tenant traffic is bridged through the dummy port.
type evpnAccess struct {
	bvi        uint32
	address    *net.IPNet
	address6   *net.IPNet
	links      []string
	attached   bool
	advertised map[[6]byte]bool
}

func (v *dynamicVNI) bridgeMAC() [6]byte {
	// Access gateways share an anycast MAC; transit router MACs are per VTEP.
	key := fmt.Sprintf("gateway/%d/%s", v.plan.vni, v.plan.gateway)
	if v.plan.managedL3 {
		key = fmt.Sprintf("router/%d/%s", v.plan.vni, v.local)
	}
	sum := sha256.Sum256([]byte(key))
	return [6]byte{2, sum[0], sum[1], sum[2], sum[3], sum[4]}
}

func (v *dynamicVNI) accessPort() uint32 {
	if v.plan.vlan.Outer != 0 {
		return v.subif
	}
	return v.plan.accessIndex
}

func (p *VPPPlugin) attachAccess(ctx context.Context, v *dynamicVNI) error {
	if v.plan.managedL3 {
		return nil
	}
	if v.plan.vlan.Outer != 0 {
		idx, err := p.client.(pkgvpp.VLANClient).CreateAccessVLAN(ctx, v.plan.vlan, v.tag)
		if err != nil {
			return fmt.Errorf("create VLAN on %s: %w", v.plan.access, err)
		}
		v.subif = idx
	}
	if err := p.client.SetInterfaceL2Bridge(ctx, v.accessPort(), v.plan.bridgeID, true); err != nil {
		return err
	}
	v.access.attached = true
	if v.subif != 0 {
		if err := p.client.(pkgvpp.VLANClient).EnableAccessVLAN(ctx, v.subif, v.plan.vlan); err != nil {
			return err
		}
	}
	if v.plan.gateway == "" {
		return nil
	}
	addr, err := pkgvpp.ParseCIDRAddress(v.plan.gateway)
	if err != nil {
		return err
	}
	idx, err := p.client.(pkgvpp.IRBClient).CreateIRB(ctx, v.plan.bridgeID, v.plan.routingTableID, v.bridgeMAC(), v.plan.dual)
	if err != nil {
		return err
	}
	v.access.bvi = idx
	if err := p.client.SetInterfaceAddress(ctx, idx, addr); err != nil {
		return err
	}
	v.access.address = addr
	if v.plan.gateway6 != "" {
		addr6, err := pkgvpp.ParseCIDRAddress(v.plan.gateway6)
		if err != nil {
			return err
		}
		if err := p.client.SetInterfaceAddress(ctx, idx, addr6); err != nil {
			return err
		}
		v.access.address6 = addr6
	}
	return nil
}

func (p *VPPPlugin) runEVPN(ctx context.Context, name string, args ...string) error {
	_, err := p.outputEVPN(ctx, name, args...)
	return err
}

func (p *VPPPlugin) outputEVPN(ctx context.Context, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if p.evpnCommand != nil {
		return p.evpnCommand(ctx, name, args...)
	}
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("%s %v: %w: %s", name, args, err, out)
	}
	return out, nil
}

func (p *VPPPlugin) provisionAccess(ctx context.Context, v *dynamicVNI) error {
	// Linux links survive a VPP restart. Rebind only the new VPP port,
	// retaining ownership and outstanding local advertisements.
	if existing := p.replayAccess[v.plan.vni]; existing != nil {
		v.access = &evpnAccess{links: existing.links, advertised: existing.advertised}
		return p.attachAccess(ctx, v)
	}
	id := strconv.Itoa(v.plan.vni)
	br, vx, port := "arb"+id, "arv"+id, "ara"+id
	a := &evpnAccess{advertised: make(map[[6]byte]bool)}
	v.access = a
	links := [][]string{
		{br, "type", "bridge"},
		{vx, "type", "vxlan", "id", id, "local", v.local.String(), "dstport", "4789", "nolearning"},
	}
	if v.plan.esi != "" {
		// Zebra associates an ES with its EVI through bridge VLAN membership.
		// Each VNI owns a distinct bridge, so this private VID can be reused.
		links[0] = append(links[0], "vlan_filtering", "1", "vlan_default_pvid", "100")
		links = append(links, []string{port, "type", "bond", "mode", "active-backup", "miimon", "100"},
			[]string{"arm" + id, "type", "dummy"})
	} else if !v.plan.managedL3 {
		links = append(links, []string{port, "type", "dummy"})
	}
	if v.plan.routingInstance != "" {
		mac := v.bridgeMAC()
		links[0] = []string{br, "address", net.HardwareAddr(mac[:]).String(), "type", "bridge"}
	}
	for _, args := range links {
		// Exclusive creation: never adopt or remove a pre-existing device.
		if err := p.runEVPN(ctx, "ip", append([]string{"link", "add"}, args...)...); err != nil {
			return err
		}
		a.links = append(a.links, args[0])
		set := []string{"link", "set", args[0], "alias", v.tag}
		if args[0] == "arm"+id {
			// Bonding brings slaves up itself and refuses an already-up link.
			set = append(set, "master", port)
		} else if args[0] == port && v.plan.esi != "" {
			// Wait for a distributing VPP LACP member before advertising.
			set = append(set, "down", "master", br)
		} else {
			set = append(set, "up")
			if args[0] != br {
				set = append(set, "master", br)
			} else if v.plan.routingInstance != "" {
				set = append(set, "master", v.plan.routingInstance)
			}
		}
		if err := p.runEVPN(ctx, "ip", set...); err != nil {
			return err
		}
	}
	if v.plan.gateway != "" {
		if err := p.runEVPN(ctx, "ip", "addr", "add", v.plan.gateway, "dev", br); err != nil {
			return err
		}
		if v.plan.gateway6 != "" {
			if err := p.runEVPN(ctx, "ip", "-6", "addr", "add", v.plan.gateway6, "dev", br, "nodad"); err != nil {
				return err
			}
		}
	}
	return p.attachAccess(ctx, v)
}

// SetEVPNStartupRecovery allows adoption only during persisted startup replay.
func (p *VPPPlugin) SetEVPNStartupRecovery(enabled bool) {
	p.resumeEVPN = enabled
}

func (p *VPPPlugin) resumeAccess(ctx context.Context, v *dynamicVNI) error {
	id := strconv.Itoa(v.plan.vni)
	br, vx, port := "arb"+id, "arv"+id, "ara"+id
	data, err := p.outputEVPN(ctx, "ip", "-j", "-d", "link", "show")
	if err != nil {
		return fmt.Errorf("inspect EVPN links: %w", err)
	}
	var links []struct {
		IfName, IfAlias, Master, Address string
		LinkInfo                         struct {
			Kind string          `json:"info_kind"`
			Data json.RawMessage `json:"info_data"`
		}
	}
	if err := json.Unmarshal(data, &links); err != nil {
		return err
	}
	want := map[string]string{br: "bridge", vx: "vxlan", port: "dummy"}
	if v.plan.esi != "" {
		want[port], want["arm"+id] = "bond", "dummy"
	}
	if v.plan.managedL3 {
		delete(want, port)
	}
	for _, link := range links {
		kind, ok := want[link.IfName]
		if !ok && link.Master != br && (v.plan.esi == "" || link.Master != port) {
			continue
		}
		master := br
		if link.IfName == "arm"+id {
			master = port
		}
		if !ok || link.IfAlias != v.tag || link.LinkInfo.Kind != kind ||
			(kind != "bridge" && link.Master != master) || (kind == "bridge" && link.Master != v.plan.routingInstance) {
			return fmt.Errorf("conflicting EVPN link %s", link.IfName)
		}
		if kind == "bridge" && v.plan.esi != "" {
			var attrs struct {
				Filtering int `json:"vlan_filtering"`
				PVID      int `json:"vlan_default_pvid"`
			}
			if json.Unmarshal(link.LinkInfo.Data, &attrs) != nil || attrs.Filtering != 1 || attrs.PVID != 100 {
				return fmt.Errorf("conflicting Ethernet segment VLAN on %s", br)
			}
		}
		if kind == "bond" {
			var attrs struct{ Mode string }
			if json.Unmarshal(link.LinkInfo.Data, &attrs) != nil || attrs.Mode != "active-backup" {
				return fmt.Errorf("conflicting Ethernet segment bond on %s", port)
			}
		}
		if kind == "bridge" && v.plan.routingInstance != "" {
			mac := v.bridgeMAC()
			if link.Address != net.HardwareAddr(mac[:]).String() {
				return fmt.Errorf("conflicting bridge MAC on %s", br)
			}
		}
		if kind == "vxlan" {
			var attrs struct {
				ID       int
				Local    string
				Port     int
				Learning *bool
			}
			if json.Unmarshal(link.LinkInfo.Data, &attrs) != nil || attrs.ID != v.plan.vni ||
				attrs.Local != v.local.String() || attrs.Port != 4789 || attrs.Learning == nil || *attrs.Learning {
				return fmt.Errorf("conflicting VXLAN parameters on %s: %s", vx, link.LinkInfo.Data)
			}
		}
		delete(want, link.IfName)
	}
	if len(want) != 0 {
		return fmt.Errorf("missing EVPN links: %v", want)
	}
	if v.plan.managedL3 {
		v.access = &evpnAccess{links: []string{br, vx}}
		return nil
	}
	for family, gateway := range map[string]string{"-4": v.plan.gateway, "-6": v.plan.gateway6} {
		if gateway == "" {
			continue
		}
		data, err := p.outputEVPN(ctx, "ip", "-j", family, "addr", "show", "dev", br)
		if err != nil {
			return err
		}
		var addresses []struct {
			Info []struct {
				Local     string
				Scope     string
				Prefixlen int
			} `json:"addr_info"`
		}
		if json.Unmarshal(data, &addresses) != nil || len(addresses) != 1 {
			return fmt.Errorf("invalid address dump on %s", br)
		}
		found := false
		for _, a := range addresses[0].Info {
			if family == "-6" && a.Scope == "link" {
				continue
			}
			if found || fmt.Sprintf("%s/%d", a.Local, a.Prefixlen) != gateway {
				return fmt.Errorf("conflicting Linux gateway on %s", br)
			}
			found = true
		}
		if !found {
			return fmt.Errorf("unexpected Linux gateway on %s", br)
		}
	}
	advertised, err := p.readAdvertisements(ctx, id)
	if err != nil {
		return err
	}
	v.access = &evpnAccess{links: []string{br, vx, port}, attached: true, advertised: advertised}
	if v.plan.esi != "" {
		v.access.links = append(v.access.links, "arm"+id)
	}
	return nil
}

func (p *VPPPlugin) readAdvertisements(ctx context.Context, id string) (map[[6]byte]bool, error) {
	data, err := p.outputEVPN(ctx, "bridge", "-j", "fdb", "show", "dev", "ara"+id)
	if err != nil {
		return nil, err
	}
	var entries []struct {
		MAC, Master, State string
	}
	if err := json.Unmarshal(data, &entries); err != nil || entries == nil {
		return nil, fmt.Errorf("invalid EVPN FDB dump for VNI %s", id)
	}
	advertised := make(map[[6]byte]bool)
	for _, entry := range entries {
		// Linux can retain extern_learn when a remote entry moves to
		// the dedicated dummy. The current port, not that flag, is decisive.
		if entry.Master != "arb"+id || entry.State != "static" {
			continue
		}
		mac, err := net.ParseMAC(entry.MAC)
		if err != nil || len(mac) != 6 || mac[0]&1 != 0 {
			return nil, fmt.Errorf("unexpected advertisement %q", entry.MAC)
		}
		advertised[[6]byte(mac)] = true
	}
	return advertised, nil
}

func (p *VPPPlugin) removeAccess(ctx context.Context, v *dynamicVNI) error {
	a := v.access
	if a == nil {
		return nil
	}
	if a.address6 != nil {
		if err := p.client.DeleteInterfaceAddress(ctx, a.bvi, a.address6); err != nil {
			return err
		}
		a.address6 = nil
	}
	if a.address != nil {
		if err := p.client.DeleteInterfaceAddress(ctx, a.bvi, a.address); err != nil {
			return err
		}
		a.address = nil
	}
	if a.bvi != 0 {
		if err := p.client.(pkgvpp.IRBClient).DeleteIRB(ctx, a.bvi, v.plan.bridgeID, v.plan.dual); err != nil {
			return err
		}
		a.bvi = 0
	}
	if a.attached {
		if err := p.client.SetInterfaceL2Bridge(ctx, v.accessPort(), v.plan.bridgeID, false); err != nil {
			return err
		}
		a.attached = false
	}
	if v.subif != 0 {
		if err := p.client.(pkgvpp.VLANClient).DeleteAccessVLAN(ctx, v.subif); err != nil {
			return err
		}
		v.subif = 0
	}
	if p.replayAccess[v.plan.vni] != nil {
		return nil // rollback of a staged replay must not delete live Linux links
	}
	for len(a.links) > 0 {
		last := len(a.links) - 1
		if err := p.runEVPN(ctx, "ip", "link", "del", a.links[last]); err != nil {
			return err
		}
		a.links = a.links[:last]
	}
	v.access = nil
	return nil
}

func (p *VPPPlugin) syncLocalMACs(ctx context.Context, v *dynamicVNI, want, moves map[[6]byte]bool) error {
	a := v.access
	id := strconv.Itoa(v.plan.vni)
	update := func(op string, mac [6]byte) error {
		args := []string{"fdb", op, net.HardwareAddr(mac[:]).String(), "dev", "ara" + id, "master", "static"}
		if v.plan.esi != "" {
			args = append(args, "vlan", "100")
		}
		err := p.runEVPN(ctx, "bridge", args...)
		if err != nil {
			// Zebra may already have moved the entry to the VXLAN port.
			// Only accept a failed update after verifying the dummy FDB.
			actual, readErr := p.readAdvertisements(ctx, id)
			if readErr != nil || actual[mac] != (op != "del") {
				return errors.Join(err, readErr)
			}
		}
		return nil
	}
	var result error
	for mac := range a.advertised {
		// Zebra owns the freeze timer. Don't delete its local evidence
		// or originate another move while it marks the MAC duplicate.
		if v.duplicates[mac] {
			continue
		}
		if _, remote := v.macs[mac]; !want[mac] || remote {
			if err := update("del", mac); err != nil {
				result = errors.Join(result, err)
				continue
			}
			delete(a.advertised, mac)
		}
	}
	for mac := range want {
		if _, remote := v.macs[mac]; remote || a.advertised[mac] || v.duplicates[mac] {
			continue
		}
		op := "add"
		// Zebra may have synchronized the other leaf's MAC onto this
		// segment already. Promote it to a local static entry atomically.
		if moves[mac] || v.plan.esi != "" {
			op = "replace"
		}
		if err := update(op, mac); err != nil {
			result = errors.Join(result, err)
			continue
		}
		a.advertised[mac] = true
	}
	return result
}
