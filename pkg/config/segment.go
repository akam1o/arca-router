package config

import (
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

type SegmentRoutingConfig struct {
	Locator   string            `json:"locator,omitempty" xml:"locator,omitempty"`
	LocalSIDs []LocalSID        `json:"local-sid,omitempty" xml:"local-sid"`
	Labels    []SegmentLabel    `json:"local-label,omitempty" xml:"local-label"`
	Policies  []SegmentPolicy   `json:"policy,omitempty" xml:"policy"`
	Steering  []SegmentSteering `json:"steering,omitempty" xml:"steering"`
}

type LocalSID struct {
	Address  string `json:"address" xml:"address"`
	Behavior string `json:"behavior" xml:"behavior"`
}

type SegmentLabel struct {
	Label     uint32 `json:"label" xml:"label"`
	Interface string `json:"interface,omitempty" xml:"interface,omitempty"`
	NextHop   string `json:"next-hop,omitempty" xml:"next-hop,omitempty"`
	OutLabel  uint32 `json:"out-label,omitempty" xml:"out-label,omitempty"`
}

type SegmentPolicy struct {
	Name       string   `json:"name" xml:"name"`
	BindingSID string   `json:"binding-sid" xml:"binding-sid"`
	Source     string   `json:"source,omitempty" xml:"source,omitempty"`
	Segments   []string `json:"segment" xml:"segment"`
}

type SegmentSteering struct {
	Prefix string `json:"prefix" xml:"prefix"`
	Policy string `json:"policy" xml:"policy"`
}

func (s *SegmentRoutingConfig) Clone() *SegmentRoutingConfig {
	if s == nil {
		return nil
	}
	out := *s
	out.LocalSIDs = slices.Clone(s.LocalSIDs)
	out.Labels = slices.Clone(s.Labels)
	out.Policies = slices.Clone(s.Policies)
	for i := range out.Policies {
		out.Policies[i].Segments = slices.Clone(s.Policies[i].Segments)
	}
	out.Steering = slices.Clone(s.Steering)
	return &out
}

func segmentLabel(value string) (uint32, error) {
	n, err := strconv.ParseUint(value, 10, 20)
	if err != nil || n < 16 || strconv.FormatUint(n, 10) != value {
		return 0, fmt.Errorf("invalid MPLS segment label %q", value)
	}
	return uint32(n), nil
}

func (p *Parser) parseSegmentRouting(pc *ProtocolConfig) error {
	var a []string
	for p.current.Type == TokenWord || p.current.Type == TokenNumber {
		a = append(a, p.current.Value)
		p.nextToken()
	}
	if len(a) < 2 {
		return p.error("expected segment-routing option and value")
	}
	if pc.SegmentRouting == nil {
		pc.SegmentRouting = &SegmentRoutingConfig{}
	}
	s := pc.SegmentRouting
	switch {
	case a[0] == "locator" && len(a) == 2:
		s.Locator = a[1]
	case a[0] == "local-sid" && len(a) == 4 && a[2] == "behavior":
		s.LocalSIDs = append(s.LocalSIDs, LocalSID{a[1], a[3]})
	case a[0] == "local-label":
		n, err := segmentLabel(a[1])
		if err != nil {
			return p.error(err.Error())
		}
		l := SegmentLabel{Label: n}
		switch {
		case len(a) == 3 && a[2] == "lookup-inet":
		case len(a) == 8 && a[2] == "interface" && a[4] == "next-hop" && a[6] == "out-label":
			l.Interface, l.NextHop = a[3], a[5]
			if a[7] == "pop" {
				l.OutLabel = 3
			} else {
				l.OutLabel, err = segmentLabel(a[7])
				if err != nil {
					return p.error(err.Error())
				}
			}
		default:
			return p.error("expected lookup-inet or interface NAME next-hop ADDRESS out-label LABEL|pop")
		}
		s.Labels = append(s.Labels, l)
	case a[0] == "policy" && len(a) >= 6 && a[2] == "binding-sid":
		policy := SegmentPolicy{Name: a[1], BindingSID: a[3]}
		tail := a[4:]
		if tail[0] == "source" {
			policy.Source = tail[1]
			tail = tail[2:]
		}
		if len(tail) < 2 || tail[0] != "segment-list" {
			return p.error("expected ordered segment-list")
		}
		policy.Segments = tail[1:]
		s.Policies = append(s.Policies, policy)
	case a[0] == "steering" && len(a) == 4 && a[2] == "policy":
		s.Steering = append(s.Steering, SegmentSteering{a[1], a[3]})
	default:
		return p.error("invalid segment-routing statement")
	}
	return nil
}

func writeSegmentRouting(b *strings.Builder, s *SegmentRoutingConfig) {
	if s == nil {
		return
	}
	const base = "set protocols segment-routing "
	if s.Locator != "" {
		writeLine(b, base+"locator %s", s.Locator)
	}
	for _, l := range s.LocalSIDs {
		writeLine(b, base+"local-sid %s behavior %s", l.Address, l.Behavior)
	}
	for _, l := range s.Labels {
		if l.Interface == "" {
			writeLine(b, base+"local-label %d lookup-inet", l.Label)
			continue
		}
		out := strconv.FormatUint(uint64(l.OutLabel), 10)
		if l.OutLabel == 3 {
			out = "pop"
		}
		writeLine(b, base+"local-label %d interface %s next-hop %s out-label %s", l.Label, l.Interface, l.NextHop, out)
	}
	for _, p := range s.Policies {
		source := ""
		if p.Source != "" {
			source = " source " + p.Source
		}
		writeLine(b, base+"policy %s binding-sid %s%s segment-list %s", p.Name, p.BindingSID, source, strings.Join(p.Segments, " "))
	}
	for _, r := range s.Steering {
		writeLine(b, base+"steering %s policy %s", r.Prefix, r.Policy)
	}
}

var segmentName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]{0,62}$`)

func segmentIPv6(value string) bool {
	a, err := netip.ParseAddr(value)
	return err == nil && a.Is6() && !a.Is4In6() && a.IsGlobalUnicast() && a.Zone() == "" && a.String() == value
}

func (c *Config) localSegmentSource(value string) bool {
	for name, i := range c.Interfaces {
		if i == nil || i.Units[0] == nil || i.Units[0].Family["inet6"] == nil || i.Units[0].VLANID != 0 {
			continue
		}
		tenant := false
		for _, v := range c.RoutingInstances {
			if v != nil && (slices.Contains(v.Interfaces, name) || slices.Contains(v.Interfaces, name+".0")) {
				tenant = true
				break
			}
		}
		if tenant {
			continue
		}
		for _, cidr := range i.Units[0].Family["inet6"].Addresses {
			if p, err := netip.ParsePrefix(cidr); err == nil && p.Addr().String() == value {
				return true
			}
		}
	}
	return false
}

func (c *Config) ValidateSegmentRouting() error {
	if c.Protocols == nil || c.Protocols.SegmentRouting == nil {
		return nil
	}
	s := c.Protocols.SegmentRouting
	loc, err := netip.ParsePrefix(s.Locator)
	if s.Locator != "" && (err != nil || !segmentIPv6(loc.Addr().String()) || loc != loc.Masked() || loc.Bits() > 127 || loc.String() != s.Locator) {
		return fmt.Errorf("invalid SRv6 locator %q", s.Locator)
	}
	local := map[string]bool{}
	for _, sid := range s.LocalSIDs {
		a, err := netip.ParseAddr(sid.Address)
		if err != nil || !segmentIPv6(sid.Address) || !loc.Contains(a) || local[sid.Address] || c.localSegmentSource(sid.Address) {
			return fmt.Errorf("local SID %q must be unique and within the locator", sid.Address)
		}
		switch sid.Behavior {
		case "end", "end.dt6", "end.dt4":
		default:
			return fmt.Errorf("unsupported local SID behavior %q", sid.Behavior)
		}
		local[sid.Address] = true
	}
	for _, l := range s.Labels {
		key := strconv.FormatUint(uint64(l.Label), 10)
		if l.Label < 16 || l.Label >= 1<<20 || local[key] || c.Protocols.MPLS == nil || len(c.Protocols.MPLS.Interfaces) == 0 {
			return fmt.Errorf("local label %d must be unique and requires MPLS", l.Label)
		}
		local[key] = true
		if l.Interface == "" && l.NextHop == "" && l.OutLabel == 0 {
			continue
		}
		addresses, err := c.coreAddresses(l.Interface)
		if err != nil {
			return err
		}
		nh, err := netip.ParseAddr(l.NextHop)
		onlink := slices.ContainsFunc(addresses, func(value string) bool {
			p, e := netip.ParsePrefix(value)
			return e == nil && p.Contains(nh) && p.Addr() != nh
		})
		if err != nil || !nh.Is4() || !nh.IsGlobalUnicast() || !onlink || !slices.Contains(c.Protocols.MPLS.Interfaces, l.Interface) || (l.OutLabel != 3 && (l.OutLabel < 16 || l.OutLabel >= 1<<20)) {
			return fmt.Errorf("invalid MPLS adjacency for label %d", l.Label)
		}
	}
	policies := map[string]bool{}
	var underlay []netip.Addr
	for _, p := range s.Policies {
		_, exists := policies[p.Name]
		if exists || !segmentName.MatchString(p.Name) || len(p.Segments) == 0 || len(p.Segments) > 16 || local[p.BindingSID] {
			return fmt.Errorf("invalid or duplicate segment policy %q or binding SID %q", p.Name, p.BindingSID)
		}
		v6 := segmentIPv6(p.BindingSID)
		if v6 {
			// 40-byte outer header + 8-byte SRH + 4*16 bytes leaves
			// room for Ethernet in VPP's 128-byte packet headroom.
			if len(p.Segments) > 4 {
				return fmt.Errorf("SRv6 policy %s exceeds four SIDs", p.Name)
			}
			if !loc.Contains(netip.MustParseAddr(p.BindingSID)) || !segmentIPv6(p.Source) || !c.localSegmentSource(p.Source) || c.localSegmentSource(p.BindingSID) {
				return fmt.Errorf("policy %s requires a binding SID in the locator and local IPv6 source", p.Name)
			}
		} else {
			if _, err := segmentLabel(p.BindingSID); err != nil {
				return err
			}
			if p.Source != "" || len(p.Segments) < 2 || !slices.ContainsFunc(s.Labels, func(l SegmentLabel) bool {
				return l.Interface != "" && strconv.FormatUint(uint64(l.Label), 10) == p.Segments[0]
			}) {
				return fmt.Errorf("policy %s requires a local first-hop label and a payload label", p.Name)
			}
		}
		for i, seg := range p.Segments {
			if slices.Contains(p.Segments[:i], seg) {
				return fmt.Errorf("policy %s repeats segment %q", p.Name, seg)
			}
			if v6 {
				if !segmentIPv6(seg) || loc.Contains(netip.MustParseAddr(seg)) || c.localSegmentSource(seg) {
					return fmt.Errorf("invalid remote SID %q", seg)
				}
				underlay = append(underlay, netip.MustParseAddr(seg))
			} else if _, err := segmentLabel(seg); err != nil {
				return err
			}
		}
		local[p.BindingSID] = true
		policies[p.Name] = v6
	}
	seen := map[string]bool{}
	for _, r := range s.Steering {
		dst, err := netip.ParsePrefix(r.Prefix)
		v6, ok := policies[r.Policy]
		if !ok || err != nil || dst != dst.Masked() || dst.String() != r.Prefix || dst.Addr().Is4In6() || !dst.Addr().IsGlobalUnicast() || (!v6 && !dst.Addr().Is4()) || seen[r.Prefix] || dst.Overlaps(loc) {
			return fmt.Errorf("invalid steering prefix %q or policy %q", r.Prefix, r.Policy)
		}
		if slices.ContainsFunc(underlay, dst.Contains) {
			return fmt.Errorf("steering %s covers an SRv6 underlay SID", r.Prefix)
		}
		seen[r.Prefix] = true
	}
	return nil
}
