package config

import (
	"fmt"
	"net/netip"
)

// FlowRate is learned from BGP, never persisted in candidate configuration.
type FlowRate struct {
	Match FilterTerm
	Kbps  uint32
}

const MaxFlowRates = 32

// ValidateFlowSpec binds a single trusted feed to a named, filtered ingress.
func (c *Config) ValidateFlowSpec() error {
	if c.Protocols == nil || c.Protocols.BGP == nil {
		return nil
	}
	b := c.Protocols.BGP
	if b.FlowPeer == "" && b.FlowInput == "" {
		return nil
	}
	addr, err := netip.ParseAddr(b.FlowPeer)
	if err != nil || !addr.Is4() || !addr.IsGlobalUnicast() {
		return fmt.Errorf("flowspec requires a unicast IPv4 neighbor")
	}
	matches := 0
	for _, g := range b.Groups {
		if g != nil && g.Neighbors[b.FlowPeer] != nil {
			matches++
		}
	}
	if matches != 1 {
		return fmt.Errorf("flowspec neighbor %s must belong to exactly one BGP group", b.FlowPeer)
	}
	i := c.Interfaces[b.FlowInput]
	if i == nil || i.Units[0] == nil || i.Units[0].VLANID != 0 || i.Units[0].Family["inet"] == nil || i.Units[0].Family["inet"].Input == "" {
		return fmt.Errorf("flowspec input-interface requires an untagged unit 0 with an inet input filter")
	}
	return nil
}
