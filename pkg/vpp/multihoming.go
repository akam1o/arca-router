package vpp

import (
	"context"
	"fmt"

	it "github.com/akam1o/arca-router/pkg/vpp/binapi/interface_types"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/l2"
)

type MultihomingClient interface {
	EnsureSegmentLACP(context.Context, uint32, []uint32, bool, [6]byte) (uint32, bool, error)
	SetEVPNFlood(context.Context, uint32, bool) error
}

// SetEVPNFlood gates core-to-access flooding at the tunnel input. VPP has
// separate flags for unknown unicast and multicast/broadcast. Keep FWD set
// so the non-DF can still deliver known unicast on all-active segments.
func (c *govppClient) SetEVPNFlood(ctx context.Context, tunnel uint32, enabled bool) error {
	if c.conn == nil || tunnel == 0 {
		return fmt.Errorf("invalid EVPN tunnel %d", tunnel)
	}
	_, err := l2.NewServiceClient(c.conn).L2Flags(ctx, &l2.L2Flags{
		SwIfIndex: it.InterfaceIndex(tunnel), IsSet: enabled,
		FeatureBitmap: uint32(l2.L2_INTF_FEAT_FLOOD | l2.L2_INTF_FEAT_UU_FLOOD),
	})
	return err
}
