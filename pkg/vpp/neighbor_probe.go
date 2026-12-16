package vpp

import (
	"context"
	"fmt"
	"net/netip"

	"go.fd.io/govpp/binapi/ip_types"
	"go.fd.io/govpp/binapi/ping"
)

// ProbeNeighbor asks the new VPP process to resolve a next hop with its
// normal ARP/NDP machinery rather than copying a potentially stale MAC.
func (c *govppClient) ProbeNeighbor(ctx context.Context, target netip.Addr) error {
	if c.conn == nil || !target.IsGlobalUnicast() {
		return fmt.Errorf("cannot probe recovery neighbor %s", target)
	}
	_, err := ping.NewServiceClient(c.conn).WantPingFinishedEvents(ctx, &ping.WantPingFinishedEvents{
		Address: ip_types.NewAddress(target.AsSlice()), Repeat: 1, Interval: 0.01,
	})
	return err
}
