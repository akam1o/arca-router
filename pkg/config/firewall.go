package config

import (
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Firewall keys are family/name. Term order is the order of first appearance.
type Firewall map[string][]FilterTerm

type FilterTerm struct {
	Name            string `json:"name" xml:"name"`
	Source          string `json:"source-address,omitempty" xml:"source-address,omitempty"`
	Destination     string `json:"destination-address,omitempty" xml:"destination-address,omitempty"`
	Protocol        string `json:"protocol,omitempty" xml:"protocol,omitempty"`
	SourcePort      string `json:"source-port,omitempty" xml:"source-port,omitempty"`
	DestinationPort string `json:"destination-port,omitempty" xml:"destination-port,omitempty"`
	Action          string `json:"action" xml:"action"`
}

func (f Firewall) Clone() Firewall {
	if f == nil {
		return nil
	}
	out := make(Firewall, len(f))
	for k, v := range f {
		out[k] = slices.Clone(v)
	}
	return out
}

func (p *Parser) take(s string) bool {
	if p.current.Type != TokenWord || p.current.Value != s {
		return false
	}
	p.nextToken()
	return true
}

func (p *Parser) readScalar(dst *string) error {
	if p.current.Type != TokenWord && p.current.Type != TokenNumber {
		return p.error("expected value")
	}
	if *dst != "" && *dst != p.current.Value {
		return p.error("conflicting values for single-valued setting")
	}
	*dst = p.current.Value
	p.nextToken()
	return nil
}

func (p *Parser) parseFirewall(c *Config) error {
	var family, name, term string
	if p.current.Value == "filter" {
		// As in Junos, a filter outside a family is an IPv4 filter.
		family = "inet"
	} else if !p.take("family") || p.readScalar(&family) != nil {
		return p.error("expected family <inet|inet6> filter NAME term NAME")
	}
	if !p.take("filter") || p.readScalar(&name) != nil || !p.take("term") || p.readScalar(&term) != nil {
		return p.error("expected family <inet|inet6> filter NAME term NAME")
	}
	if c.Firewall == nil {
		c.Firewall = make(Firewall)
	}
	key := family + "/" + name
	terms := c.Firewall[key]
	i := slices.IndexFunc(terms, func(t FilterTerm) bool { return t.Name == term })
	if i < 0 {
		i = len(terms)
		terms = append(terms, FilterTerm{Name: term})
		c.Firewall[key] = terms
	}
	t := &terms[i]
	if p.take("then") {
		return p.readScalar(&t.Action)
	}
	if !p.take("from") {
		return p.error("expected from or then")
	}
	for _, m := range t.matches() {
		if p.take(m.key) {
			return p.readScalar(m.value)
		}
	}
	return p.error("unsupported firewall match")
}

type matchField struct {
	key   string
	value *string
}

func (t *FilterTerm) matches() []matchField {
	return []matchField{{"source-address", &t.Source}, {"destination-address", &t.Destination}, {"protocol", &t.Protocol}, {"source-port", &t.SourcePort}, {"destination-port", &t.DestinationPort}}
}

func (f Firewall) write(b *strings.Builder) {
	for _, k := range sortedKeys(f) {
		family, name, _ := strings.Cut(k, "/")
		for _, t := range f[k] {
			base := fmt.Sprintf("set firewall family %s filter %s term %s", family, name, t.Name)
			for _, m := range t.matches() {
				if *m.value != "" {
					writeLine(b, "%s from %s %s", base, m.key, *m.value)
				}
			}
			if t.Action != "" {
				writeLine(b, "%s then %s", base, t.Action)
			}
		}
	}
}

var filterIdentifier = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,63}$`)
var aggregateName = regexp.MustCompile(`^ae(0|[1-9][0-9]{0,3})$`)

func (t FilterTerm) Validate(family string) error {
	if !filterIdentifier.MatchString(t.Name) || (t.Action != "accept" && t.Action != "discard") {
		return fmt.Errorf("expected a term name and then accept or discard")
	}
	for _, s := range []string{t.Source, t.Destination} {
		if s == "" {
			continue
		}
		p, err := netip.ParsePrefix(s)
		if err != nil || p.Masked() != p || p.Addr().Is4In6() || p.Addr().Is6() != (family == "inet6") {
			return fmt.Errorf("invalid %s prefix %q", family, s)
		}
	}
	switch t.Protocol {
	case "tcp", "udp", "":
	case "icmp", "icmp6":
		if (family == "inet6") != (t.Protocol == "icmp6") {
			return fmt.Errorf("wrong ICMP family")
		}
	default:
		return fmt.Errorf("unsupported protocol %s", t.Protocol)
	}
	for _, port := range []string{t.SourcePort, t.DestinationPort} {
		if port == "" {
			continue
		}
		if _, err := strconv.ParseUint(port, 10, 16); err != nil || (t.Protocol != "tcp" && t.Protocol != "udp") {
			return fmt.Errorf("port %s requires TCP or UDP and a value in 0-65535", port)
		}
	}
	return nil
}

func (i *Interface) LACPMode() string {
	if i.LACPPassive {
		return "passive"
	}
	return "active"
}

func (c *Config) ValidateEthernet() error {
	for key, terms := range c.Firewall {
		family, name, _ := strings.Cut(key, "/")
		if !filterIdentifier.MatchString(name) || (family != "inet" && family != "inet6") || len(terms) == 0 {
			return fmt.Errorf("invalid firewall filter %q", key)
		}
		seen := map[string]bool{}
		for _, t := range terms {
			if seen[t.Name] {
				return fmt.Errorf("filter %s: duplicate term %s", key, t.Name)
			}
			seen[t.Name] = true
			if err := t.Validate(family); err != nil {
				return fmt.Errorf("filter %s term %s: %w", key, t.Name, err)
			}
		}
	}
	members := map[string]int{}
	for name, i := range c.Interfaces {
		if i == nil {
			continue
		}
		if i.Aggregate != "" {
			a := c.Interfaces[i.Aggregate]
			if a == nil || !a.LACP || !strings.Contains(name, "/") || len(i.Units) > 0 || i.LACP {
				return fmt.Errorf("%s: 802.3ad requires a physical member without units and a configured LACP aggregate", name)
			}
			members[i.Aggregate]++
		}
		tags := map[int]bool{}
		filtered := false
		for n, u := range i.Units {
			if u == nil {
				continue
			}
			if u.VLANID < 0 || u.VLANID > 4094 || (u.VLANID != 0 && (tags[u.VLANID] || len(u.Family) == 0)) {
				return fmt.Errorf("%s unit %d: invalid, duplicate or unaddressed VLAN %d", name, n, u.VLANID)
			}
			tags[u.VLANID] = true
			for family, af := range u.Family {
				if af == nil {
					continue
				}
				for _, filter := range []string{af.Input, af.Output} {
					if filter == "" {
						continue
					}
					filtered = true
					if len(af.Addresses) == 0 || len(c.Firewall[family+"/"+filter]) == 0 {
						return fmt.Errorf("%s unit %d: missing address or undefined %s filter %s", name, n, family, filter)
					}
				}
			}
		}
		if tags[0] && len(i.Units) > 1 && (len(tags) > 1 || filtered) {
			return fmt.Errorf("%s: use distinct tagged units or one filtered untagged unit", name)
		}
	}
	for name, i := range c.Interfaces {
		if i != nil && i.LACP && (!aggregateName.MatchString(name) || members[name] == 0) {
			return fmt.Errorf("%s: LACP requires ae0..ae9999 with members", name)
		}
	}
	bound := map[string]string{}
	for vrf, instance := range c.RoutingInstances {
		if instance == nil {
			continue
		}
		for _, name := range instance.Interfaces {
			if owner, ok := bound[name]; ok && owner != vrf {
				return fmt.Errorf("interface %s belongs to both %s and %s", name, owner, vrf)
			}
			bound[name] = vrf
			if parent, suffix, ok := strings.Cut(name, "."); ok {
				n, err := strconv.Atoi(suffix)
				i := c.Interfaces[parent]
				if err != nil || n < 0 || strconv.Itoa(n) != suffix || i == nil || i.Units[n] == nil || i.Units[n].VLANID == 0 {
					return fmt.Errorf("routing-instance %s: %s is not a configured tagged unit", vrf, name)
				}
				continue
			}
			i := c.Interfaces[name]
			if i == nil {
				continue
			}
			if i.Aggregate != "" || i.LACP {
				return fmt.Errorf("routing-instance %s: aggregate and member bindings are unsupported", vrf)
			}
			for _, unit := range i.Units {
				if unit != nil && unit.VLANID != 0 {
					return fmt.Errorf("routing-instance %s: cannot bind routed VLANs through parent %s", vrf, name)
				}
			}
		}
	}
	if c.Protocols != nil && c.Protocols.EVPN != nil {
		if err := c.validateEthernetSegments(); err != nil {
			return err
		}
		for _, v := range c.Protocols.EVPN.VNIs {
			if v == nil {
				continue
			}
			for _, name := range []string{v.SourceInterface, v.AccessInterface} {
				if i := c.Interfaces[name]; i != nil && i.Aggregate != "" {
					return fmt.Errorf("%s: cannot use LACP member for EVPN", name)
				}
			}
		}
	}
	return nil
}
