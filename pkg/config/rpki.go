package config

import (
	"fmt"
	"net/netip"
	"slices"
)

// ValidOriginState uses Junos names. FRR calls unknown "notfound".
func ValidOriginState(s string) bool {
	return s == "valid" || s == "invalid" || s == "unknown"
}

func ParseRPKICache(s string) (netip.AddrPort, error) {
	a, err := netip.ParseAddrPort(s)
	if err != nil || a.Port() == 0 || !a.Addr().Is4() || (!a.Addr().IsGlobalUnicast() && !a.Addr().IsLoopback()) {
		return netip.AddrPort{}, fmt.Errorf("rpki-cache requires a unicast IPv4 address and TCP port (1-65535)")
	}
	return a, nil
}

func (p *PolicyStatement) UsesRPKI() bool {
	if p != nil {
		for _, t := range p.Terms {
			if t != nil && t.From != nil && t.From.ValidationState != "" {
				return true
			}
		}
	}
	return false
}

// ValidateRPKI prevents an origin match from silently becoming an
// unconditional route-map term or applying outside BGP import.
func (c *Config) ValidateRPKI() error {
	var bgp *BGPConfig
	if c.Protocols != nil {
		bgp = c.Protocols.BGP
	}
	if bgp != nil && bgp.RPKICache != "" {
		if _, err := ParseRPKICache(bgp.RPKICache); err != nil {
			return err
		}
	}
	if c.PolicyOptions == nil {
		return nil
	}
	for name, p := range c.PolicyOptions.PolicyStatements {
		if !p.UsesRPKI() {
			continue
		}
		if bgp == nil || bgp.RPKICache == "" {
			return fmt.Errorf("policy %s: validation-state requires protocols bgp rpki-cache", name)
		}
		for _, t := range p.Terms {
			if t != nil && t.From != nil && t.From.ValidationState != "" && !ValidOriginState(t.From.ValidationState) {
				return fmt.Errorf("policy %s term %s: invalid validation-state", name, t.Name)
			}
		}
		for _, g := range bgp.Groups {
			if g != nil && g.Export == name {
				return fmt.Errorf("policy %s: validation-state is only supported on BGP import", name)
			}
		}
		for _, ri := range c.RoutingInstances {
			if ri != nil && (slices.Contains(ri.VRFImport, name) || slices.Contains(ri.VRFExport, name)) {
				return fmt.Errorf("policy %s: validation-state is not supported on VRF policies", name)
			}
		}
	}
	return nil
}
