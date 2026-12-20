package vpp

import (
	"context"
	"encoding/binary"
	"errors"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	vppif "github.com/akam1o/arca-router/pkg/vpp/binapi/interface"
	vppip "github.com/akam1o/arca-router/pkg/vpp/binapi/ip"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/l2"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/lcp"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/memclnt"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/mpls"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/vpe"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/vxlan"
	"go.fd.io/govpp/adapter/mock"
	"go.fd.io/govpp/api"
	"go.fd.io/govpp/codec"
	"go.fd.io/govpp/core"
)

// Exercise the production channel and RPC clients without opening a VPP socket.
func transportFixture(t *testing.T) (*govppClient, *recordingAdapter) {
	t.Helper()
	adapter := &recordingAdapter{VppAdapter: mock.NewVppAdapter()}
	conn, err := core.Connect(adapter)
	if err != nil {
		t.Fatal(err)
	}
	c := &govppClient{conn: conn}
	t.Cleanup(func() { _ = c.Close() })
	c.ch, err = conn.NewAPIChannel()
	if err != nil {
		t.Fatal(err)
	}
	c.ch.SetReplyTimeout(time.Second)
	return c, adapter
}

type recordingAdapter struct {
	*mock.VppAdapter
	mu       sync.Mutex
	requests [][]byte
}

func (a *recordingAdapter) SendMsg(id uint32, data []byte) error {
	a.mu.Lock()
	a.requests = append(a.requests, append([]byte(nil), data...))
	a.mu.Unlock()
	return a.VppAdapter.SendMsg(id, data)
}

// Decode the actual request on the wire, including fields that aren't echoed
// back by the canned replies. Check the message ID before decoding.
func (a *recordingAdapter) request(t *testing.T, n int, msg api.Message) {
	t.Helper()
	id, err := a.GetMsgID(msg.GetMessageName(), msg.GetCrcString())
	if err != nil {
		t.Fatal(err)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if n >= len(a.requests) || binary.BigEndian.Uint16(a.requests[n]) != id {
		t.Fatalf("expected %s at request %d (%d sent)", msg.GetMessageName(), n, len(a.requests))
	}
	if err := codec.DefaultCodec.DecodeMsg(a.requests[n], msg); err != nil {
		t.Fatal(err)
	}
}

func (a *recordingAdapter) dump(rows ...api.Message) {
	a.MockReply(rows...)
	a.MockReply(&memclnt.ControlPingReply{})
}

func TestGovppTransportVersionAndRestart(t *testing.T) {
	c, adapter := transportFixture(t)
	for _, tc := range []struct{ version, problem string }{
		{"26.10.1", ""}, {" v26.10-rc0~123 ", ""}, {"26.10~dev", ""},
		{"", "empty"}, {"26", "format"}, {"x.10", "major"}, {"26.x", "minor"}, {"99.1", "incompatible"},
	} {
		adapter.MockReply(&vpe.ShowVersionReply{Version: tc.version})
		err := c.checkVersionCompatibility()
		if tc.problem == "" && err != nil || tc.problem != "" && (err == nil || !strings.Contains(err.Error(), tc.problem)) {
			t.Errorf("version %q: got %v, want %q", tc.version, err, tc.problem)
		}
	}
	for _, pid := range []uint32{101, 0, 205} {
		adapter.MockReply(&memclnt.ControlPingReply{VpePID: pid})
		if got, err := c.ProcessID(t.Context()); got != pid || (err != nil) != (pid == 0) {
			t.Fatalf("control ping for %d: %d, %v", pid, got, err)
		}
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := c.ProcessID(t.Context()); err == nil {
		t.Fatal("closed connection still reports a process")
	}
}

func TestGovppTransportDualStack(t *testing.T) {
	c, adapter := transportFixture(t)
	ctx := t.Context()
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	adapter.MockReply(&vppif.SwInterfaceSetFlagsReply{})
	must(c.SetInterfaceUp(ctx, 7))
	for _, cidr := range []string{"192.0.2.9/24", "2001:db8::9/64"} {
		ip, addr, err := net.ParseCIDR(cidr)
		must(err)
		addr.IP = ip
		v6 := ip.To4() == nil
		table := IPTable{ID: 42, Name: "blue", IsIPv6: v6}
		adapter.MockReply(&vppip.IPTableAddDelV2Reply{})
		must(c.AddIPTable(ctx, table))
		adapter.MockReply(&vppif.SwInterfaceSetTableReply{})
		must(c.SetInterfaceTable(ctx, 7, table.ID, v6))
		adapter.MockReply(&vppif.SwInterfaceGetTableReply{VrfID: table.ID})
		if got, err := c.GetInterfaceTable(ctx, 7, v6); err != nil || got != table.ID {
			t.Fatalf("%s: table %d, %v", cidr, got, err)
		}
		for _, op := range []func(context.Context, uint32, *net.IPNet) error{c.SetInterfaceAddress, c.DeleteInterfaceAddress} {
			if err := op(cancelled, 7, addr); !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			for _, bad := range []*net.IPNet{nil, {IP: net.IP{1}}} {
				if err := op(ctx, 7, bad); err == nil {
					t.Fatal("accepted malformed IP")
				}
			}
			adapter.MockReply(&vppif.SwInterfaceAddDelAddressReply{})
			must(op(ctx, 7, addr))
			if addr.String() != cidr {
				t.Fatalf("caller address changed to %s", addr)
			}
		}
		adapter.MockReply(&vppif.SwInterfaceSetTableReply{})
		must(c.SetInterfaceTable(ctx, 7, 0, v6))
		adapter.MockReply(&vppip.IPTableAddDelV2Reply{})
		must(c.DeleteIPTable(ctx, table))
	}
	adapter.MockReply(&vppif.SwInterfaceSetFlagsReply{Retval: -1})
	if err := c.SetInterfaceDown(ctx, 7); err == nil {
		t.Fatal("ignored VPP rejection")
	}
	adapter.MockReply(&vppif.SwInterfaceSetFlagsReply{})
	must(c.SetInterfaceDown(ctx, 7))
}

func TestGovppTransportForwardingDependencies(t *testing.T) {
	c, adapter := transportFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	adapter.MockReply(&lcp.LcpOsiProtoGetReply{})
	adapter.MockReply(&lcp.LcpOsiProtoEnableReply{})
	if err := c.EnsureISISPunt(ctx); err != nil {
		t.Fatal(err)
	}
	adapter.MockReply(&lcp.LcpOsiProtoGetReply{OsiProtos: []byte{0x83}})
	if err := c.EnsureISISPunt(ctx); err != nil {
		t.Fatal(err)
	}
	adapter.MockReply(&mpls.MplsTableAddDelReply{Retval: -1})
	if err := c.SetMPLSInterface(ctx, 7, true); err == nil || !strings.Contains(err.Error(), "table 0") {
		t.Fatalf("MPLS enabled without default table: %v", err)
	}
	adapter.MockReply(&mpls.MplsTableAddDelReply{})
	for _, enabled := range []bool{true, false} {
		adapter.MockReply(&mpls.SwInterfaceSetMplsEnableReply{})
		if err := c.SetMPLSInterface(ctx, 7, enabled); err != nil {
			t.Fatal(err)
		}
	}
}

func TestGovppTransportEVPN(t *testing.T) {
	c, adapter := transportFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	adapter.MockReply(&l2.BridgeDomainAddDelV2Reply{})
	if err := c.AddBridgeDomain(ctx, BridgeDomain{ID: 42, Learn: true, Forward: true}); err != nil {
		t.Fatal(err)
	}
	req := VXLANRequest{VNI: 5000, SourceAddress: net.ParseIP("192.0.2.1"), DestinationAddress: net.ParseIP("192.0.2.2")}
	adapter.MockReply(&vxlan.VxlanAddDelTunnelV3Reply{Retval: -1})
	if iface, err := c.CreateVXLAN(ctx, req); iface != nil || err == nil || !strings.Contains(err.Error(), "5000") {
		t.Fatalf("rejected tunnel: %+v, %v", iface, err)
	}
	adapter.MockReply(&l2.SwInterfaceSetL2BridgeReply{})
	adapter.MockReply(&l2.L2FlagsReply{Retval: -1})
	if err := c.AttachEVPNTunnel(ctx, 7, 42); err == nil {
		t.Fatal("ignored failure to disable remote learning")
	}
	adapter.MockReply(&l2.SwInterfaceSetL2BridgeReply{})
	if err := c.SetInterfaceL2Bridge(ctx, 7, 42, false); err != nil {
		t.Fatal(err)
	}
	adapter.MockReply(&vxlan.VxlanAddDelTunnelV3Reply{})
	if err := c.DeleteVXLAN(ctx, req); err != nil {
		t.Fatal(err)
	}
	adapter.MockReply(&l2.BridgeDomainAddDelV2Reply{})
	if err := c.DeleteBridgeDomain(ctx, 42); err != nil {
		t.Fatal(err)
	}
}
