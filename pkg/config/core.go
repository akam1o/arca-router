package config

import (
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strings"
)

// ISISConfig describes one level-2 IPv4 domain with point-to-point links.
type ISISConfig struct {
	NET        string   `json:"net" xml:"net"`
	Interfaces []string `json:"interface,omitempty" xml:"interface"`
	Passive    []string `json:"passive-interface,omitempty" xml:"passive-interface"`
}

type LDPConfig struct {
	Transport  string   `json:"transport-address" xml:"transport-address"`
	Interfaces []string `json:"interface,omitempty" xml:"interface"`
}

func (c *ISISConfig) Clone() *ISISConfig {
	if c == nil {
		return nil
	}
	return &ISISConfig{NET: c.NET, Interfaces: slices.Clone(c.Interfaces), Passive: slices.Clone(c.Passive)}
}

func (c *LDPConfig) Clone() *LDPConfig {
	if c == nil {
		return nil
	}
	return &LDPConfig{Transport: c.Transport, Interfaces: slices.Clone(c.Interfaces)}
}

func (p *Parser) parseCore(pc *ProtocolConfig, protocol string) error {
	option := p.current.Value
	p.nextToken()
	if p.current.Type != TokenWord {
		return p.error("expected " + protocol + " value")
	}
	value := p.current.Value
	p.nextToken()
	if protocol == "isis" && pc.ISIS == nil {
		pc.ISIS = &ISISConfig{}
	}
	if protocol == "ldp" && pc.LDP == nil {
		pc.LDP = &LDPConfig{}
	}
	switch protocol + " " + option {
	case "isis net":
		pc.ISIS.NET = value
	case "isis interface":
		if p.current.Value == "passive" {
			pc.ISIS.Passive = appendUniqueString(pc.ISIS.Passive, value)
			p.nextToken()
		} else {
			pc.ISIS.Interfaces = appendUniqueString(pc.ISIS.Interfaces, value)
		}
	case "ldp transport-address":
		pc.LDP.Transport = value
	case "ldp interface":
		pc.LDP.Interfaces = appendUniqueString(pc.LDP.Interfaces, value)
	default:
		return p.error("unsupported " + protocol + " option")
	}
	return nil
}

func writeCore(b *strings.Builder, pc *ProtocolConfig) {
	if i := pc.ISIS; i != nil {
		if i.NET != "" {
			writeLine(b, "set protocols isis net %s", i.NET)
		}
		for _, name := range sortedStrings(i.Interfaces) {
			writeLine(b, "set protocols isis interface %s", name)
		}
		for _, name := range sortedStrings(i.Passive) {
			writeLine(b, "set protocols isis interface %s passive", name)
		}
	}
	if l := pc.LDP; l != nil {
		if l.Transport != "" {
			writeLine(b, "set protocols ldp transport-address %s", l.Transport)
		}
		for _, name := range sortedStrings(l.Interfaces) {
			writeLine(b, "set protocols ldp interface %s", name)
		}
	}
}

var coreNET = regexp.MustCompile(`(?i)^49\.[0-9a-f]{4}\.([0-9a-f]{4}\.[0-9a-f]{4}\.[0-9a-f]{4})\.00$`)

func (c *Config) coreAddresses(name string) ([]string, error) {
	i := c.Interfaces[name]
	if !interfaceNamePattern.MatchString(name) || i == nil || i.LACP || i.Aggregate != "" ||
		i.Units[0] == nil || i.Units[0].VLANID != 0 || i.Units[0].Family["inet"] == nil ||
		len(i.Units[0].Family["inet"].Addresses) == 0 {
		return nil, fmt.Errorf("core interface %s requires an untagged IPv4 unit 0", name)
	}
	for _, vrf := range c.RoutingInstances {
		if vrf != nil && (slices.Contains(vrf.Interfaces, name) || slices.Contains(vrf.Interfaces, name+".0")) {
			return nil, fmt.Errorf("core interface %s must use the default table", name)
		}
	}
	return i.Units[0].Family["inet"].Addresses, nil
}

// ValidateCore checks dependencies before rendering any daemon configuration.
func (c *Config) ValidateCore() error {
	pc := c.Protocols
	if pc == nil {
		return nil
	}
	if pc.BGP != nil {
		if err := c.validateVPNPeers(pc.BGP); err != nil {
			return err
		}
	}
	if i := pc.ISIS; i != nil {
		m := coreNET.FindStringSubmatch(i.NET)
		if m == nil || m[1] == "0000.0000.0000" || len(i.Interfaces) == 0 {
			return fmt.Errorf("isis requires a NET (49.AAAA.SSSS.SSSS.SSSS.00) with nonzero system ID and an active interface")
		}
		seen := make(map[string]bool)
		for _, name := range slices.Concat(i.Interfaces, i.Passive) {
			if seen[name] {
				return fmt.Errorf("duplicate isis interface %s", name)
			}
			seen[name] = true
			if _, err := c.coreAddresses(name); err != nil {
				return err
			}
		}
	}
	if l := pc.LDP; l != nil {
		addr, err := netip.ParseAddr(l.Transport)
		if err != nil || !addr.Is4() || !addr.IsGlobalUnicast() || len(l.Interfaces) == 0 {
			return fmt.Errorf("ldp requires a unicast IPv4 transport-address and an interface")
		}
		local := false
		for name := range c.Interfaces {
			addresses, _ := c.coreAddresses(name)
			for _, cidr := range addresses {
				if prefix, err := netip.ParsePrefix(cidr); err == nil && prefix.Addr() == addr {
					local = true
				}
			}
		}
		if !local {
			return fmt.Errorf("ldp transport-address %s must be local in the default table", addr)
		}
		for _, name := range l.Interfaces {
			if _, err := c.coreAddresses(name); err != nil {
				return err
			}
			if pc.MPLS == nil || !slices.Contains(pc.MPLS.Interfaces, name) {
				return fmt.Errorf("ldp interface %s requires protocols mpls interface %s", name, name)
			}
		}
	}
	return nil
}

func (c *Config) validateVPNPeers(bgp *BGPConfig) error {
	var vpnSource string
	for name, g := range bgp.Groups {
		if g == nil || (!g.VPNv4 && !g.VPNv6) {
			continue
		}
		if g.Type != "internal" || c.RoutingOptions == nil || c.RoutingOptions.AutonomousSystem == 0 {
			return fmt.Errorf("VPN group %s requires iBGP and a local AS", name)
		}
		if g.Import != "" || g.Export != "" {
			return fmt.Errorf("VPN group %s: use VRF import/export policy instead of unicast group policy", name)
		}
		for ip, peer := range g.Neighbors {
			addr, err := netip.ParseAddr(ip)
			if err != nil || !addr.Is4() || !addr.IsGlobalUnicast() || peer == nil || peer.PeerAS != c.RoutingOptions.AutonomousSystem {
				return fmt.Errorf("VPN neighbor %s must be an IPv4 peer in the local AS", ip)
			}
			if ip == bgp.FlowPeer {
				return fmt.Errorf("VPN neighbor %s cannot also be the FlowSpec peer", ip)
			}
			if g.VPNv6 {
				local, err := netip.ParseAddr(peer.LocalAddress)
				if err != nil || !local.Is4() || !local.IsGlobalUnicast() || local == addr {
					return fmt.Errorf("VPNv6 neighbor %s requires an IPv4 local-address", ip)
				}
				if vpnSource != "" && vpnSource != peer.LocalAddress {
					return fmt.Errorf("VPNv6 neighbors must share one IPv4 local-address for VPN export")
				}
				vpnSource = peer.LocalAddress
			}
			for other, group := range bgp.Groups {
				if other != name && group != nil && group.Neighbors[ip] != nil {
					return fmt.Errorf("VPN neighbor %s also belongs to group %s", ip, other)
				}
			}
		}
	}
	return nil
}
