package config

import (
	"fmt"
	"net/netip"
	"slices"
	"strconv"
)

// NAT44 is an endpoint-dependent dynamic source NAT in the default table.
type NAT44 struct {
	Inside     string   `json:"inside-interface,omitempty" xml:"inside-interface,omitempty"`
	Outside    string   `json:"outside-interface,omitempty" xml:"outside-interface,omitempty"`
	Pool       []string `json:"pool-address,omitempty" xml:"pool-address"`
	Sessions   uint32   `json:"session-limit,omitempty" xml:"session-limit,omitempty"`
	UDPTimeout uint32   `json:"udp-timeout,omitempty" xml:"udp-timeout,omitempty"`
}

func (n *NAT44) Clone() *NAT44 {
	if n == nil {
		return nil
	}
	out := *n
	out.Pool = slices.Clone(n.Pool)
	return &out
}

func (p *Parser) parseNAT44(c *Config) error {
	if c.NAT44 == nil {
		c.NAT44 = &NAT44{}
	}
	n := c.NAT44
	p.nextToken()
	key := p.current.Value
	p.nextToken()
	switch key {
	case "inside-interface":
		return p.readScalar(&n.Inside)
	case "outside-interface":
		return p.readScalar(&n.Outside)
	case "pool-address":
		var addr string
		if err := p.readScalar(&addr); err != nil {
			return err
		}
		if !slices.Contains(n.Pool, addr) {
			n.Pool = append(n.Pool, addr)
		}
	case "udp-timeout", "session-limit":
		v, err := strconv.ParseUint(p.current.Value, 10, 32)
		if err != nil || v == 0 {
			return p.error("expected a positive NAT44 " + key)
		}
		target := &n.Sessions
		if key == "udp-timeout" {
			target = &n.UDPTimeout
		}
		if *target != 0 && *target != uint32(v) {
			return p.error("conflicting NAT44 " + key)
		}
		*target = uint32(v)
		p.nextToken()
	default:
		return p.error("unsupported NAT44 parameter: " + key)
	}
	return nil
}

func (c *Config) ValidateNAT44() error {
	n := c.NAT44
	if n == nil {
		return nil
	}
	if n.Inside == "" || n.Outside == "" || n.Inside == n.Outside {
		return fmt.Errorf("NAT44 requires distinct inside and outside interfaces")
	}
	if n.Sessions > 65536 || n.UDPTimeout > 86400 {
		return fmt.Errorf("NAT44 session-limit maximum is 65536 and udp-timeout maximum is 86400 seconds")
	}
	if len(n.Pool) == 0 || len(n.Pool) > 64 {
		return fmt.Errorf("NAT44 requires 1-64 pool addresses")
	}
	for _, name := range []string{n.Inside, n.Outside} {
		i := c.Interfaces[name]
		if i == nil || i.Aggregate != "" || i.Units[0] == nil || i.Units[0].VLANID != 0 || i.Units[0].Family["inet"] == nil || len(i.Units[0].Family["inet"].Addresses) == 0 {
			return fmt.Errorf("NAT44 requires untagged unit 0 with an IPv4 address on %s", name)
		}
		for _, vrf := range c.RoutingInstances {
			if vrf != nil && (slices.Contains(vrf.Interfaces, name) || slices.Contains(vrf.Interfaces, name+".0")) {
				return fmt.Errorf("NAT44 requires default table interface %s", name)
			}
		}
	}
	for j, raw := range n.Pool {
		a, err := netip.ParseAddr(raw)
		if err != nil || !a.Is4() || !a.IsGlobalUnicast() || slices.Contains(n.Pool[:j], raw) {
			return fmt.Errorf("invalid or duplicate NAT44 pool address %q", raw)
		}
		connected := false
		for name, i := range c.Interfaces {
			if i == nil {
				continue
			}
			for unit, u := range i.Units {
				if u == nil || u.Family["inet"] == nil {
					continue
				}
				for _, addr := range u.Family["inet"].Addresses {
					p, err := netip.ParsePrefix(addr)
					if err != nil || !p.Contains(a) {
						continue
					}
					if p.Addr() == a || name != n.Outside || unit != 0 {
						return fmt.Errorf("NAT44 pool address %s conflicts with %s", raw, name)
					}
					if p.Bits() < 31 && (a == p.Masked().Addr() || !p.Contains(a.Next())) {
						return fmt.Errorf("NAT44 pool address %s is network or broadcast", raw)
					}
					connected = true
				}
			}
		}
		if !connected {
			return fmt.Errorf("NAT44 pool address %s must be on the outside subnet", raw)
		}
	}
	return nil
}
