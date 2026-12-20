package vpp

import (
	"errors"
	"strings"
	"testing"

	"github.com/akam1o/arca-router/pkg/vpp/binapi/ip_types"
	n44 "github.com/akam1o/arca-router/pkg/vpp/binapi/nat44_ed"
	n64 "github.com/akam1o/arca-router/pkg/vpp/binapi/nat64"
	nt "github.com/akam1o/arca-router/pkg/vpp/binapi/nat_types"
	"go.fd.io/govpp/api"
)

func (a *recordingAdapter) running44() {
	a.MockReply(&n44.Nat44ShowRunningConfigReply{Sessions: 4096, IpfixLoggingEnabled: true, Timeouts: nt.NatTimeouts{UDP: 90}})
	a.dump(&n44.Nat44InterfaceDetails{SwIfIndex: 7, Flags: nt.NAT_IS_INSIDE}, &n44.Nat44InterfaceDetails{SwIfIndex: 8, Flags: nt.NAT_IS_OUTSIDE})
	a.dump(&n44.Nat44AddressDetails{IPAddress: ip_types.IP4Address{192, 0, 2, 1}, VrfID: ^uint32(0)})
	// Static, identity, load-balanced mappings, interface addresses and VRFs.
	for range 5 {
		a.dump()
	}
	a.MockReply(&n44.Nat44EdOutputInterfaceGetReply{})
}

func TestGovppNAT44Lifecycle(t *testing.T) {
	ctx := t.Context()
	c, a := transportFixture(t)
	want := &NAT44Binding{Inside: 7, Outside: 8, Pool: []string{"192.0.2.1"}, Sessions: 4096, UDPTimeout: 90}
	a.MockReply(&n44.Nat44ShowRunningConfigReply{})
	a.MockReply(&n44.Nat44EdPluginEnableDisableReply{})
	a.MockReply(&n44.Nat44ShowRunningConfigReply{Timeouts: nt.NatTimeouts{TCPEstablished: 700, TCPTransitory: 60, ICMP: 12}})
	a.MockReply(&n44.NatSetTimeoutsReply{})
	a.MockReply(&n44.Nat44AddDelAddressRangeReply{})
	a.MockReply(&n44.Nat44InterfaceAddDelFeatureReply{})
	a.MockReply(&n44.Nat44InterfaceAddDelFeatureReply{})
	a.running44()
	if changed, err := c.ChangeNAT44(ctx, nil, want, false); !changed || err != nil {
		t.Fatalf("enable: %t %v", changed, err)
	}
	var timers n44.NatSetTimeouts
	a.request(t, 3, &timers)
	if timers.UDP != 90 || timers.ICMP != 12 || timers.TCPEstablished != 700 || timers.TCPTransitory != 60 {
		t.Fatalf("timeout preservation: %+v", timers)
	}
	var outside, inside n44.Nat44InterfaceAddDelFeature
	a.request(t, 5, &outside)
	a.request(t, 6, &inside)
	if !outside.IsAdd || outside.SwIfIndex != 8 || outside.Flags != nt.NAT_IS_OUTSIDE || !inside.IsAdd || inside.SwIfIndex != 7 || inside.Flags != nt.NAT_IS_INSIDE {
		t.Fatalf("roles: %+v %+v", outside, inside)
	}
	a.running44()
	if changed, err := c.ChangeNAT44(ctx, nil, want, true); changed || err != nil {
		t.Fatalf("adoption: %t %v", changed, err)
	}
	a.running44()
	a.MockReply(&n44.Nat44EdPluginEnableDisableReply{})
	if changed, err := c.ChangeNAT44(ctx, want, nil, false); !changed || err != nil {
		t.Fatalf("disable: %t %v", changed, err)
	}
}

func TestGovppNAT44SessionAccounting(t *testing.T) {
	for _, detail := range []bool{false, true} {
		c, a := transportFixture(t)
		pool := ip_types.IP4Address{192, 0, 2, 1}
		inside := ip_types.IP4Address{10, 0, 0, 1}
		a.MockReply(&n44.Nat44ShowRunningConfigReply{Sessions: 4096, Timeouts: nt.NatTimeouts{UDP: 90}})
		a.dump(&n44.Nat44AddressDetails{IPAddress: pool})
		// Two workers can report the same user; different VRFs remain distinct.
		user := &n44.Nat44UserDetails{IPAddress: inside}
		a.dump(user, user, &n44.Nat44UserDetails{IPAddress: inside, VrfID: 1}, &n44.Nat44UserDetails{IPAddress: inside, VrfID: 2})
		for vrf := range 3 {
			rows := []api.Message{
				&n44.Nat44UserSessionV3Details{OutsideIPAddress: pool, IsTimedOut: true},
				&n44.Nat44UserSessionV3Details{OutsideIPAddress: pool, Flags: nt.NAT_IS_STATIC},
				&n44.Nat44UserSessionV3Details{OutsideIPAddress: ip_types.IP4Address{192, 0, 2, 2}},
			}
			for i := range 86 {
				rows = append(rows, &n44.Nat44UserSessionV3Details{
					InsideIPAddress: inside, InsidePort: 1234, OutsideIPAddress: pool, OutsidePort: uint16(5000 + 86*vrf + i),
					ExtHostAddress: ip_types.IP4Address{203, 0, 113, 5}, ExtHostPort: 53, Protocol: 17,
					TotalPkts: 2, TotalBytes: 1 << 32, TimeSinceLastHeard: 7,
				})
			}
			a.dump(rows...)
		}
		got, err := c.NAT44State(t.Context(), detail)
		if err != nil || got.Limit != 4096 || got.UDPTimeout != 90 || len(got.Pool) != 1 || got.Pool[0] != (NAT44Pool{Address: "192.0.2.1", Active: 258, Packets: 516, Bytes: 258 << 32}) {
			t.Fatalf("pool: %+v %v", got.Pool, err)
		}
		if got.Truncated != detail || !detail && len(got.Sessions) != 0 {
			t.Fatalf("detail=%t, truncated=%t rows=%d", detail, got.Truncated, len(got.Sessions))
		}
		if detail && (len(got.Sessions) != 256 || got.Sessions[0].Inside != "10.0.0.1:1234" || got.Sessions[0].Remote != "203.0.113.5:53" || got.Sessions[255].Outside != "192.0.2.1:5255" || got.Sessions[0].Idle != 7) {
			t.Fatal("incorrect bounded session view")
		}
	}
}

func (a *recordingAdapter) running64(bib ...api.Message) {
	a.dump(&n64.Nat64InterfaceDetails{SwIfIndex: 8, Flags: nt.NAT_IS_OUTSIDE}, &n64.Nat64InterfaceDetails{SwIfIndex: 7, Flags: nt.NAT_IS_INSIDE})
	a.dump(&n64.Nat64PoolAddrDetails{Address: ip_types.IP4Address{192, 0, 2, 1}, VrfID: ^uint32(0)})
	a.dump()
	a.MockReply(&n64.Nat64GetTimeoutsReply{UDP: 90})
	a.dump(bib...)
}

func TestGovppNAT64OwnershipAndRecovery(t *testing.T) {
	ctx := t.Context()
	c, a := transportFixture(t)
	want := &NAT64Binding{Inside: 7, Outside: 8, Pool: []string{"192.0.2.1"}, UDPTimeout: 90}
	a.running64(&n64.Nat64BibDetails{Flags: nt.NAT_IS_STATIC})
	if changed, err := c.ChangeNAT64(ctx, want, nil, false); changed || err == nil || !strings.Contains(err.Error(), "unmanaged") {
		t.Fatalf("static binding lost: %t %v", changed, err)
	}
	a.running64()
	if changed, err := c.ChangeNAT64(ctx, nil, want, true); changed || err != nil {
		t.Fatalf("startup: %t %v", changed, err)
	}
	// The second detach fails; the first must be reversed before returning.
	a.running64()
	a.MockReply(&n64.Nat64AddDelInterfaceReply{})
	a.MockReply(&n64.Nat64AddDelInterfaceReply{Retval: -1})
	a.MockReply(&n64.Nat64AddDelInterfaceReply{})
	if changed, err := c.ChangeNAT64(ctx, want, nil, false); changed || !errors.Is(err, api.VPPApiError(-1)) {
		t.Fatalf("detach failure: %t %v", changed, err)
	}
	for i, role := range []nt.NatConfigFlags{nt.NAT_IS_INSIDE, nt.NAT_IS_OUTSIDE, nt.NAT_IS_INSIDE} {
		var req n64.Nat64AddDelInterface
		a.request(t, 27+i, &req)
		if req.Flags != role || req.IsAdd != (i == 2) || int(req.SwIfIndex) != 7+i%2 {
			t.Fatalf("detach/restore %d: %+v", i, req)
		}
	}
	a.running64()
	a.MockReply(&n64.Nat64AddDelInterfaceReply{})
	a.MockReply(&n64.Nat64AddDelInterfaceReply{})
	a.MockReply(&n64.Nat64PluginEnableDisableReply{})
	if changed, err := c.ChangeNAT64(ctx, want, nil, false); !changed || err != nil {
		t.Fatalf("retry: %t %v", changed, err)
	}
}

func TestGovppNAT64InstallAndDisplay(t *testing.T) {
	c, a := transportFixture(t)
	ctx := t.Context()
	for range 3 {
		a.dump()
	}
	a.MockReply(&n64.Nat64PluginEnableDisableReply{})
	a.MockReply(&n64.Nat64GetTimeoutsReply{TCPEstablished: 800, ICMP: 10})
	a.MockReply(&n64.Nat64SetTimeoutsReply{})
	a.MockReply(&n64.Nat64AddDelPoolAddrRangeReply{})
	a.MockReply(&n64.Nat64AddDelInterfaceReply{})
	a.MockReply(&n64.Nat64AddDelInterfaceReply{})
	a.running64()
	want := &NAT64Binding{Inside: 7, Outside: 8, Pool: []string{"192.0.2.1"}, UDPTimeout: 90}
	if changed, err := c.ChangeNAT64(ctx, nil, want, false); !changed || err != nil {
		t.Fatalf("install: %t %v", changed, err)
	}
	var timers n64.Nat64SetTimeouts
	a.request(t, 8, &timers)
	if timers.UDP != 90 || timers.TCPEstablished != 800 || timers.ICMP != 10 {
		t.Fatalf("timers: %+v", timers)
	}
	pool := ip_types.IP4Address{192, 0, 2, 1}
	inside := ip_types.IP6Address{0x20, 1, 0x0d, 0xb8, 15: 1}
	for _, detail := range []bool{false, true} {
		a.dump(&n64.Nat64PoolAddrDetails{Address: pool})
		a.MockReply(&n64.Nat64GetTimeoutsReply{UDP: 90})
		a.dump(&n64.Nat64BibDetails{IAddr: inside, IPort: 1234, OAddr: pool, OPort: 5000, Proto: 17, SesNum: 1})
		if detail {
			a.dump(&n64.Nat64StDetails{IlAddr: inside, IlPort: 53, OlAddr: pool, OlPort: 5000, Proto: 17, OrAddr: ip_types.IP4Address{203, 0, 113, 5}})
		}
		got, err := c.NAT64State(ctx, detail)
		if err != nil || len(got.Pool) != 1 || got.Pool[0].Bindings != 1 || got.Pool[0].Sessions != 1 || got.UDPTimeout != 90 || (len(got.Sessions) == 1) != detail {
			t.Fatalf("state: %+v %v", got, err)
		}
		if detail && (got.Sessions[0].Inside != "[2001:db8::1]:1234" || got.Sessions[0].Translated != "192.0.2.1:5000") {
			t.Fatal(got.Sessions)
		}
	}
}
