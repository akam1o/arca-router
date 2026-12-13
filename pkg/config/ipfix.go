package config

import (
	"fmt"
	"net/netip"
	"slices"
	"strconv"
)

// IPFIX describes VPP's default exporter and its ingress observation point.
type IPFIX struct {
	Source    string `json:"source-address" xml:"source-address"`
	Collector string `json:"collector-address" xml:"collector-address"`
	Port      uint16 `json:"collector-port" xml:"collector-port"`
	Interface string `json:"interface" xml:"interface"`
}

func (f *IPFIX) Clone() *IPFIX {
	if f == nil {
		return nil
	}
	copy := *f
	return &copy
}

func (p *Parser) parseIPFIX(c *Config) error {
	if p.current.Value != "ipfix" {
		return p.error("expected ipfix")
	}
	p.nextToken()
	key := p.current.Value
	p.nextToken()
	if c.IPFIX == nil {
		c.IPFIX = &IPFIX{Port: 4739}
	}
	f := c.IPFIX
	if p.current.Type == TokenEOF || p.current.Type == TokenEOL {
		return p.error("expected IPFIX value")
	}
	v := p.current.Value
	switch key {
	case "source-address":
		f.Source = v
	case "collector-address":
		f.Collector = v
	case "collector-port":
		n, err := strconv.ParseUint(v, 10, 16)
		if err != nil || n == 0 {
			return p.error("invalid IPFIX collector port")
		}
		f.Port = uint16(n)
	case "interface":
		f.Interface = v
	default:
		return p.error("unsupported IPFIX parameter: " + key)
	}
	p.nextToken()
	return nil
}

func (c *Config) ValidateIPFIX() error {
	f := c.IPFIX
	if f == nil {
		return nil
	}
	for _, s := range []string{f.Source, f.Collector} {
		a, err := netip.ParseAddr(s)
		if err != nil || !a.Is4() || !a.IsGlobalUnicast() {
			return fmt.Errorf("IPFIX requires unicast IPv4 addresses, got %q", s)
		}
	}
	if f.Source == f.Collector || f.Port == 0 {
		return fmt.Errorf("IPFIX requires distinct endpoints and a nonzero collector port")
	}
	i := c.Interfaces[f.Interface]
	if i == nil || i.Aggregate != "" || i.Units[0] == nil || i.Units[0].VLANID != 0 || i.Units[0].Family["inet"] == nil {
		return fmt.Errorf("IPFIX requires an untagged inet interface: %q", f.Interface)
	}
	// The default exporter uses IPv4 table 0, independent of the
	// monitored interface's own VRF.
	for name, port := range c.Interfaces {
		if port == nil || port.Units[0] == nil || port.Units[0].VLANID != 0 || port.Units[0].Family["inet"] == nil {
			continue
		}
		for _, addr := range port.Units[0].Family["inet"].Addresses {
			prefix, err := netip.ParsePrefix(addr)
			if err != nil || prefix.Addr().String() != f.Source {
				continue
			}
			inVRF := false
			for _, ri := range c.RoutingInstances {
				if ri != nil && slices.Contains(ri.Interfaces, name) {
					inVRF = true
					break
				}
			}
			if !inVRF {
				return nil
			}
		}
	}
	return fmt.Errorf("IPFIX source %s must be assigned to an untagged default-table interface", f.Source)
}
