package grpc

import (
	"context"
	"fmt"
	"math"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"

	apiv1 "github.com/akam1o/arca-router/api/v1"
	"github.com/akam1o/arca-router/internal/model"
	"github.com/akam1o/arca-router/pkg/config"
	"github.com/akam1o/arca-router/pkg/frr"
	"github.com/akam1o/arca-router/pkg/vpp"
)

type forwardingQuery struct {
	req         *apiv1.GetForwardingPathRequest
	src, dst    netip.Addr
	family, vrf string
	table       uint32
}

var pathVRFName = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]*$`)

// Match the dataplane's separate policy targets for tagged units.
func forwardingInterface(cfg *model.RouterConfig, name string) *model.InterfaceConfig {
	if iface := cfg.Interfaces[name]; iface != nil {
		return iface
	}
	parent, suffix, ok := strings.Cut(name, ".")
	if !ok || cfg.Interfaces[parent] == nil {
		return nil
	}
	n, err := strconv.Atoi(suffix)
	if err != nil || strconv.Itoa(n) != suffix {
		return nil
	}
	unit := cfg.Interfaces[parent].Units[n]
	if unit == nil || unit.VLANID == 0 {
		return nil
	}
	return &model.InterfaceConfig{Units: map[int]*model.Unit{n: unit}}
}

func parseForwardingQuery(cfg *model.RouterConfig, req *apiv1.GetForwardingPathRequest) (forwardingQuery, error) {
	q := forwardingQuery{req: req, family: "inet", vrf: req.GetVrf()}
	q.src, _ = netip.ParseAddr(req.GetSource())
	q.dst, _ = netip.ParseAddr(req.GetDestination())
	for _, a := range []netip.Addr{q.src, q.dst} {
		if !a.IsValid() || a.Is4In6() || a.Zone() != "" || a.IsMulticast() || a.IsUnspecified() || a.BitLen() != q.dst.BitLen() {
			return q, fmt.Errorf("source and destination must be unicast addresses of the same family")
		}
	}
	if q.dst.Is6() {
		q.family = "inet6"
	}
	if err := (config.FilterTerm{Name: "flow", Action: "accept", Protocol: req.Protocol}).Validate(q.family); err != nil {
		return q, err
	}
	if req.SourcePort != nil || req.DestinationPort != nil {
		if (req.Protocol != "tcp" && req.Protocol != "udp") || req.GetSourcePort() > 65535 || req.GetDestinationPort() > 65535 {
			return q, fmt.Errorf("ports require TCP or UDP and values in 0–65535")
		}
	}
	if req.Ingress != "" {
		if forwardingInterface(cfg, req.Ingress) == nil {
			return q, fmt.Errorf("unknown ingress %q", req.Ingress)
		}
		owner := "default"
		for name, instance := range cfg.RoutingInstances {
			if instance != nil && slices.Contains(instance.Interfaces, req.Ingress) {
				owner = name
			}
		}
		if q.vrf != "" && q.vrf != owner {
			return q, fmt.Errorf("ingress %s belongs to %s", req.Ingress, owner)
		}
		q.vrf = owner
	}
	if q.vrf == "" {
		q.vrf = "default"
	}
	if q.vrf != "default" {
		if !pathVRFName.MatchString(q.vrf) || cfg.RoutingInstances[q.vrf] == nil {
			return q, fmt.Errorf("invalid or unknown VRF %q", q.vrf)
		}
		plans, err := model.RoutingInstanceTablePlans(cfg.RoutingInstances)
		if err != nil {
			return q, err
		}
		q.table = plans[q.vrf].TableID
	}
	return q, nil
}

func (q forwardingQuery) rib(ctx context.Context, out *strings.Builder) {
	cmd := "show ip route"
	if q.dst.Is6() {
		cmd = "show ipv6 route"
	}
	if q.vrf != "default" {
		cmd += " vrf " + q.vrf
	}
	raw, err := runOperationalVtyshCommand(ctx, cmd+" "+q.dst.String()+" json")
	if err != nil {
		fmt.Fprintf(out, "FRR: unavailable (%v)\n", err)
		return
	}
	rib, err := frr.ParseRouteStatusJSON([]byte(raw))
	if err != nil {
		fmt.Fprintf(out, "FRR: invalid route data (%v)\n", err)
		return
	}
	found := false
	for _, route := range rib.Routes {
		p, err := netip.ParsePrefix(route.Prefix)
		if err == nil && p.Contains(q.dst) {
			fmt.Fprintf(out, "FRR: %s %s", p, route.Protocol)
			if route.NextHop != "" {
				fmt.Fprintf(out, " via %s", route.NextHop)
			}
			if route.Interface != "" {
				fmt.Fprintf(out, " interface %s", route.Interface)
			}
			fmt.Fprintf(out, " metric %d active=%t\n", route.Metric, route.Active)
			found = true
		}
	}
	if !found {
		out.WriteString("FRR: no matching route\n")
	}
}

// A partially specified packet cannot skip an earlier, possibly matching term.
func (q forwardingQuery) filter(cfg *model.RouterConfig, name string, input bool, extra []config.FilterTerm) string {
	iface := forwardingInterface(cfg, name)
	if iface == nil {
		return "unknown interface"
	}
	filter := ""
	for _, unit := range iface.Units {
		if unit == nil || unit.Family[q.family] == nil || (unit.VLANID != 0 && cfg.Interfaces[name] != nil) {
			continue
		}
		af := unit.Family[q.family]
		filter = af.Output
		if input {
			filter = af.Input
		}
	}
	if filter == "" {
		return "none"
	}
	for _, term := range slices.Concat(extra, cfg.Firewall[q.family+"/"+filter]) {
		src, _ := netip.ParsePrefix(term.Source)
		dst, _ := netip.ParsePrefix(term.Destination)
		if (term.Source != "" && !src.Contains(q.src)) || (term.Destination != "" && !dst.Contains(q.dst)) ||
			(term.Protocol != "" && q.req.Protocol != "" && term.Protocol != q.req.Protocol) {
			continue
		}
		unknown := term.Protocol != "" && q.req.Protocol == ""
		mismatch := false
		for i, port := range []string{term.SourcePort, term.DestinationPort} {
			if port == "" {
				continue
			}
			value := []*uint32{q.req.SourcePort, q.req.DestinationPort}[i]
			if value == nil {
				unknown = true
			} else if n, err := strconv.ParseUint(port, 10, 16); err != nil || uint32(n) != *value {
				mismatch = true
			}
		}
		if mismatch {
			continue
		}
		if unknown {
			return filter + " term " + term.Name + " indeterminate (specify protocol and ports)"
		}
		return filter + " term " + term.Name + " " + term.Action
	}
	return filter + " default discard"
}

func (q forwardingQuery) steering(cfg *model.RouterConfig, prefix netip.Prefix) *config.SegmentPolicy {
	if q.table != 0 || cfg.Protocols == nil || cfg.Protocols.SegmentRouting == nil {
		return nil
	}
	sr := cfg.Protocols.SegmentRouting
	for _, rule := range sr.Steering {
		p, err := netip.ParsePrefix(rule.Prefix)
		if err != nil || p != prefix {
			continue
		}
		for i := range sr.Policies {
			if sr.Policies[i].Name == rule.Policy {
				return &sr.Policies[i]
			}
		}
	}
	return nil
}

func (q forwardingQuery) egress(out *strings.Builder, cfg *model.RouterConfig, path vpp.ForwardingPath, overhead int) {
	fmt.Fprintf(out, "  %s preference %d weight %d", path.Action, path.Preference, path.Weight)
	if path.NextHop.IsValid() {
		fmt.Fprintf(out, " via %s", path.NextHop)
	}
	if len(path.Labels) != 0 {
		if overhead > 0 {
			fmt.Fprintf(out, " first-label action %v", path.Labels)
		} else {
			fmt.Fprintf(out, " MPLS %v", path.Labels)
			overhead = 4 * len(path.Labels)
		}
		// Label 3 denotes implicit null (pop), never a wire label.
		if path.Labels[0] == 3 {
			overhead -= 4
		}
	}
	if path.Action != "normal" {
		out.WriteByte('\n')
		return
	}
	if path.Index == math.MaxUint32 {
		fmt.Fprintf(out, " recursive table %d\n", path.Table)
		return
	}
	if path.Interface == "" {
		fmt.Fprintf(out, " missing interface index %d\n", path.Index)
		return
	}
	fmt.Fprintf(out, " interface %s admin-up=%t link-up=%t\n", path.Interface, path.AdminUp, path.LinkUp)
	if path.NeighborChecked {
		if path.NeighborMAC == "" {
			out.WriteString("  Next hop: unresolved (no neighbor entry)\n")
		} else {
			fmt.Fprintf(out, "  Neighbor: %s\n", path.NeighborMAC)
			if path.NoNeighborRoute {
				out.WriteString("  Neighbor has no FIB entry; verify adjacency before assuming delivery\n")
			}
		}
	}
	if int(path.MTU) > overhead {
		fmt.Fprintf(out, "  Effective MTU: %d (egress %d, overhead %d)\n", int(path.MTU)-overhead, path.MTU, overhead)
	} else {
		out.WriteString("  Effective MTU: unknown\n")
	}
	fmt.Fprintf(out, "  Output filter: %s\n", q.filter(cfg, path.Interface, false, nil))
	if cos := cfg.ClassOfService; cos != nil && cos.Interfaces[path.Interface] != nil {
		name := cos.Interfaces[path.Interface].OutputTrafficControlProfile
		fmt.Fprintf(out, "  QoS profile: %s", name)
		if p := cos.TrafficControlProfiles[name]; p != nil {
			fmt.Fprintf(out, " scheduler %s shaping %d policing %d bps", p.SchedulerMap, p.ShapingRate, p.PolicingRate)
		}
		out.WriteByte('\n')
	} else {
		out.WriteString("  QoS profile: none configured\n")
	}
}

func (s *Server) GetForwardingPath(ctx context.Context, req *apiv1.GetForwardingPathRequest) (string, error) {
	if s.engine == nil {
		return "", fmt.Errorf("running configuration unavailable")
	}
	cfg := s.engine.Running()
	if cfg == nil {
		return "", fmt.Errorf("running configuration unavailable")
	}
	q, err := parseForwardingQuery(cfg, req)
	if err != nil {
		return "", err
	}
	reader, ok := s.stateCollector.(vpp.ForwardingReader)
	if !ok {
		return "", fmt.Errorf("VPP forwarding lookup unavailable")
	}
	var out strings.Builder
	fmt.Fprintf(&out, "Flow: %s -> %s VRF %s table %d\n", q.src, q.dst, q.vrf, q.table)
	if req.Ingress != "" {
		var terms []config.FilterTerm
		if source, ok := reader.(interface {
			ForwardingFlowTerms(string) []config.FilterTerm
		}); ok && q.dst.Is4() {
			terms = source.ForwardingFlowTerms(req.Ingress)
		}
		fmt.Fprintf(&out, "Input filter (%s): %s\n", req.Ingress, q.filter(cfg, req.Ingress, true, terms))
	} else {
		out.WriteString("Input filter: ingress not specified\n")
	}
	q.rib(ctx, &out)
	route, err := reader.LookupForwarding(ctx, q.table, q.dst)
	if err != nil {
		return "", err
	}
	fmt.Fprintf(&out, "VPP: %s (%d candidate paths)\n", route.Prefix, len(route.Paths))
	var overhead int
	if policy := q.steering(cfg, route.Prefix); policy != nil && len(policy.Segments) > 0 {
		route.Paths, overhead, err = segmentEgress(ctx, reader, &out, policy)
		if err != nil {
			return "", err
		}
	}
	if len(route.Paths) == 0 {
		out.WriteString("  No resolved forwarding path\n")
	}
	for _, path := range route.Paths {
		q.egress(&out, cfg, path, overhead)
	}
	return out.String(), nil
}

func segmentEgress(ctx context.Context, reader vpp.ForwardingReader, out *strings.Builder, policy *config.SegmentPolicy) ([]vpp.ForwardingPath, int, error) {
	if policy.Source != "" {
		first, err := netip.ParseAddr(policy.Segments[0])
		if err != nil {
			return nil, 0, err
		}
		overhead := 48 + 16*len(policy.Segments)
		fmt.Fprintf(out, "Configured encapsulation: SRv6 policy %s segments %v overhead %d\n", policy.Name, policy.Segments, overhead)
		route, err := reader.LookupForwarding(ctx, 0, first)
		if err != nil {
			return nil, 0, err
		}
		fmt.Fprintf(out, "First SID %s via VPP %s\n", first, route.Prefix)
		return route.Paths, overhead, nil
	}
	label, err := strconv.ParseUint(policy.Segments[0], 10, 20)
	if err != nil {
		return nil, 0, err
	}
	overhead := 4 * len(policy.Segments)
	fmt.Fprintf(out, "Configured encapsulation: SR-MPLS policy %s segments %v\n", policy.Name, policy.Segments)
	paths, err := reader.LookupSegmentLabel(ctx, uint32(label))
	return paths, overhead, err
}
