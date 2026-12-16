package vpp

import (
	"context"
	"fmt"
	"maps"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/akam1o/arca-router/internal/model"
	pkgvpp "github.com/akam1o/arca-router/pkg/vpp"
)

type secondaryMACClient interface {
	SetSecondaryMAC(context.Context, uint32, [6]byte, bool) error
}

// VPP Linux CP passes gratuitous ARP and replies to the tap, but not
// ordinary who-has requests. Mirror VIP ARP or IPv6 neighbor solicitations
// (multicast resolution and unicast reachability probes) to the LCP parent.
// Linux macvlan delivery then follows the FRR-managed protodown state.
type vrrpAccess struct {
	port  tcPort
	tap   string
	index uint32
	vrid  uint8
	vip   netip.Addr
}

type mirrorRule struct {
	protocol string
	pref     int
	handle   uint32
	match    string
	keys     map[string]any
}

func (a vrrpAccess) rules() []mirrorRule {
	if a.vip.Is6() {
		ip := a.vip.As16()
		group := netip.MustParseAddr("ff02::1:ff00:0").As16()
		copy(group[13:], ip[13:])
		var rules []mirrorRule
		for i, dst := range []string{netip.AddrFrom16(group).String(), a.vip.String()} {
			rules = append(rules, mirrorRule{"ipv6", 43000 + i*1000 + int(a.vrid), 0xa7cb0000 + uint32(i)<<16 + uint32(a.vrid),
				"ip_proto icmpv6 type 135 dst_ip " + dst,
				map[string]any{"eth_type": "ipv6", "ip_proto": "icmpv6", "icmp_type": "135", "dst_ip": dst}})
		}
		return rules
	}
	return []mirrorRule{{"arp", 42000 + int(a.vrid), 0xa7ca0000 + uint32(a.vrid),
		"arp_op request arp_tip " + a.vip.String(),
		map[string]any{"eth_type": "arp", "arp_tip": a.vip.String(), "arp_op": "request"}}}
}

type arpFilter struct {
	Protocol, Kind string
	Chain          int
	Options        *struct {
		Handle  uint32
		SkipHW  bool `json:"skip_hw"`
		Keys    map[string]any
		Actions []struct {
			Kind, Direction string
			Action          string                `json:"mirred_action"`
			Device          string                `json:"to_dev"`
			Control         struct{ Type string } `json:"control_action"`
		}
	}
}

func (a vrrpAccess) owns(rows []arpFilter, rule mirrorRule) bool {
	found := false
	for _, row := range rows {
		if row.Protocol != rule.protocol || row.Kind != "flower" || row.Chain != 0 {
			return false
		}
		o := row.Options
		if o == nil {
			continue
		}
		if found || !o.SkipHW || o.Handle != rule.handle || len(o.Actions) != 1 ||
			!maps.Equal(o.Keys, rule.keys) {
			return false
		}
		action := o.Actions[0]
		if action.Kind != "mirred" || action.Action != "mirror" || action.Direction != "ingress" || action.Device != a.tap || action.Control.Type != "pipe" {
			return false
		}
		found = true
	}
	return found
}

func (a vrrpAccess) mirror(ctx context.Context, r mirrorRule, add bool) (bool, error) {
	var qdiscs []struct{ Kind string }
	if err := a.port.run(ctx, &qdiscs, "qdisc", "show", ""); err != nil {
		return false, err
	}
	if !slices.ContainsFunc(qdiscs, func(q struct{ Kind string }) bool { return q.Kind == "clsact" || q.Kind == "ingress" }) {
		if !add {
			return false, nil
		}
		// clsact is shared with other classifiers; never delete the qdisc.
		if err := a.port.run(ctx, nil, "qdisc", "add", "clsact"); err != nil {
			return false, err
		}
	}
	var filters []arpFilter
	if err := a.port.run(ctx, &filters, "filter", "show", fmt.Sprintf("ingress pref %d", r.pref)); err != nil {
		return false, err
	}
	if len(filters) > 0 && !a.owns(filters, r) {
		return false, fmt.Errorf("refusing to change unrelated ingress filter on %s at preference %d", a.port, r.pref)
	}
	if add == (len(filters) > 0) {
		return false, nil
	}
	selector := fmt.Sprintf("ingress protocol %s pref %d handle 0x%x flower", r.protocol, r.pref, r.handle)
	if !add {
		return true, a.port.run(ctx, nil, "filter", "del", selector)
	}
	rule := fmt.Sprintf("%s skip_hw %s action mirred ingress mirror dev %s", selector, r.match, a.tap)
	return true, a.port.run(ctx, nil, "filter", "add", rule)
}

func (p *VPPPlugin) vrrpAccess(ctx context.Context, id string, g *model.VRRPGroup) (vrrpAccess, error) {
	var a vrrpAccess
	if g == nil {
		return a, nil
	}
	hw := p.getHardwareConfig(g.Interface)
	if hw == nil || hw.Driver != "af_packet" {
		return a, nil
	}
	ip, err := netip.ParseAddr(g.VirtualAddress)
	if err != nil {
		return a, err
	}
	ip = ip.Unmap()
	n, err := strconv.ParseUint(id, 10, 8)
	if err != nil || n == 0 {
		return a, fmt.Errorf("invalid VRRP group %q", id)
	}
	index, ok := p.ifaceIndex[g.Interface]
	if !ok {
		return a, fmt.Errorf("missing VRRP interface %s", g.Interface)
	}
	iface, err := p.client.GetInterface(ctx, index)
	if err != nil {
		return a, err
	}
	port, ok := strings.CutPrefix(iface.Name, "host-")
	if !ok || port == "" {
		return a, fmt.Errorf("expected AF_PACKET port for %s", g.Interface)
	}
	tap, err := pkgvpp.ConvertJunosToLinuxName(g.Interface)
	if err != nil {
		return a, err
	}
	return vrrpAccess{tcPort(port), tap, index, uint8(n), ip}, nil
}

func (p *VPPPlugin) applyVRRPAccess(ctx context.Context, old, next *model.VRRPConfig, undo *[]func(context.Context) error) error {
	client, ok := p.client.(secondaryMACClient)
	if !ok {
		return nil
	}
	if old == nil {
		old = &model.VRRPConfig{}
	}
	if next == nil {
		next = &model.VRRPConfig{}
	}
	ids := slices.Collect(maps.Keys(old.Groups))
	ids = slices.AppendSeq(ids, maps.Keys(next.Groups))
	slices.Sort(ids)
	for _, id := range slices.Compact(ids) {
		from, err := p.vrrpAccess(ctx, id, old.Groups[id])
		if err != nil {
			return err
		}
		to, err := p.vrrpAccess(ctx, id, next.Groups[id])
		if err != nil {
			return err
		}
		if from == to {
			continue
		}
		for _, a := range []vrrpAccess{from, to} {
			if a.port == "" {
				continue
			}
			add := a == to
			if add && a.vip.Is4() {
				// Prevent a backup replying for the macvlan address using its
				// parent MAC. This is a host prerequisite, not a global knob
				// that the daemon should change on an operator's behalf.
				effective := 0
				for _, name := range []string{"all", a.tap} {
					data, err := os.ReadFile("/proc/sys/net/ipv4/conf/" + name + "/arp_ignore")
					if err != nil {
						return err
					}
					value, err := strconv.Atoi(strings.TrimSpace(string(data)))
					if err != nil {
						return err
					}
					effective = max(effective, value)
				}
				if effective != 1 {
					return fmt.Errorf("VRRP requires effective arp_ignore=1 on %s (maximum of all and parent, got %d)", a.tap, effective)
				}
			}
			allChanged := true
			for _, rule := range a.rules() {
				changed, err := a.mirror(ctx, rule, add)
				if err != nil {
					return err
				}
				if changed {
					*undo = append(*undo, func(ctx context.Context) error { _, err := a.mirror(ctx, rule, !add); return err })
				} else {
					allChanged = false
				}
			}
			mac := [6]byte{0, 0, 0x5e, 0, 1, a.vrid}
			if a.vip.Is6() {
				mac[4] = 2
			}
			if err := client.SetSecondaryMAC(ctx, a.index, mac, add); err != nil {
				return err
			}
			if allChanged || !add {
				*undo = append(*undo, func(ctx context.Context) error { return client.SetSecondaryMAC(ctx, a.index, mac, !add) })
			}
		}
	}
	return nil
}
