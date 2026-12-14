package vpp

import (
	"context"
	"fmt"
	"net/netip"

	"github.com/akam1o/arca-router/pkg/vpp/binapi/fib_types"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/ip"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/ip_types"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/mpls"
)

// VPNClient handles PE entries that cannot be mirrored by linux-cp.
type VPNClient interface {
	SetVPNLabel(ctx context.Context, label, table uint32, ipv6, add bool) error
	SetVPNv6Route(ctx context.Context, route VPNv6Route, add bool) error
}

type VPNv6Route struct {
	Table, Interface   uint32
	Prefix             netip.Prefix
	NextHop            netip.Addr
	Transport, Service uint32
}

func validVPNLabel(label uint32) bool { return label >= 16 && label < 1<<20 }

// A zero next hop without an interface performs a second lookup in the
// tenant's IP FIB. Only match bottom-of-stack service labels.
func (c *govppClient) SetVPNLabel(ctx context.Context, label, table uint32, ipv6, add bool) error {
	if c.conn == nil || !validVPNLabel(label) || table == 0 {
		return fmt.Errorf("invalid VPN label %d for table %d", label, table)
	}
	path := fib_types.FibPath{SwIfIndex: ^uint32(0), TableID: table, Weight: 1}
	if ipv6 {
		path.Proto = fib_types.FIB_API_PATH_NH_PROTO_IP6
	}
	_, err := mpls.NewServiceClient(c.conn).MplsRouteAddDel(ctx, &mpls.MplsRouteAddDel{
		MrIsAdd: add, MrIsMultipath: true, MrRoute: mpls.MplsRoute{
			MrLabel: label, MrEos: 1, MrEosProto: uint8(path.Proto), MrPaths: []fib_types.FibPath{path},
		},
	})
	return err
}

func (c *govppClient) SetVPNv6Route(ctx context.Context, r VPNv6Route, add bool) error {
	if c.conn == nil || r.Table == 0 || r.Interface == 0 || !r.NextHop.Is4() || !r.NextHop.IsGlobalUnicast() ||
		!r.Prefix.Addr().Is6() || r.Prefix.Addr().Is4In6() || r.Prefix != r.Prefix.Masked() ||
		!validVPNLabel(r.Transport) || !validVPNLabel(r.Service) {
		return fmt.Errorf("invalid VPNv6 path %+v", r)
	}
	prefix, err := ip_types.ParsePrefix(r.Prefix.String())
	if err != nil {
		return err
	}
	path := fib_types.FibPath{SwIfIndex: r.Interface, Weight: 1, NLabels: 2}
	path.Nh.Address.SetIP4(r.NextHop.As4())
	path.LabelStack[0] = fib_types.FibMplsLabel{Label: r.Transport, TTL: 64}
	path.LabelStack[1] = fib_types.FibMplsLabel{Label: r.Service, TTL: 64}
	_, err = ip.NewServiceClient(c.conn).IPRouteAddDel(ctx, &ip.IPRouteAddDel{
		IsAdd: add, IsMultipath: true, Route: ip.IPRoute{
			TableID: r.Table, Prefix: prefix, Paths: []fib_types.FibPath{path},
		},
	})
	return err
}
