package config

import (
	"fmt"
	"slices"
	"strconv"
)

// NAT64 uses VPP's well-known translation prefix 64:ff9b::/96.
type NAT64 struct {
	Inside     string   `json:"inside-interface,omitempty" xml:"inside-interface,omitempty"`
	Outside    string   `json:"outside-interface,omitempty" xml:"outside-interface,omitempty"`
	Pool       []string `json:"pool-address,omitempty" xml:"pool-address"`
	UDPTimeout uint32   `json:"udp-timeout,omitempty" xml:"udp-timeout,omitempty"`
}

func (n *NAT64) Clone() *NAT64 {
	if n == nil {
		return nil
	}
	out := *n
	out.Pool = slices.Clone(n.Pool)
	return &out
}

func (p *Parser) parseNAT64(c *Config) error {
	if c.NAT64 == nil {
		c.NAT64 = &NAT64{}
	}
	n := c.NAT64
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
	case "udp-timeout":
		v, err := strconv.ParseUint(p.current.Value, 10, 32)
		if err != nil || v == 0 || v > 86400 || n.UDPTimeout != 0 && n.UDPTimeout != uint32(v) {
			return p.error("invalid or conflicting NAT64 udp-timeout")
		}
		n.UDPTimeout = uint32(v)
		p.nextToken()
	default:
		return p.error("unsupported NAT64 parameter: " + key)
	}
	return nil
}

func (c *Config) ValidateNAT64() error {
	n := c.NAT64
	if n == nil {
		return nil
	}
	if n.UDPTimeout > 86400 {
		return fmt.Errorf("NAT64 udp-timeout maximum is 86400 seconds")
	}
	if f := c.NAT44; f != nil {
		for _, port := range []string{n.Inside, n.Outside} {
			if port == f.Inside || port == f.Outside {
				return fmt.Errorf("NAT64 and NAT44 require separate interfaces")
			}
		}
		for _, a := range n.Pool {
			if slices.Contains(f.Pool, a) {
				return fmt.Errorf("NAT64 and NAT44 cannot share pool address %s", a)
			}
		}
	}
	return c.validateNAT("NAT64", n.Inside, n.Outside, "inet6", n.Pool)
}
