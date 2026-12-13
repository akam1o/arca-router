package vpp

import (
	"context"
	"errors"
	"testing"

	ip "github.com/akam1o/arca-router/pkg/vpp/binapi/ip_types"
	nat "github.com/akam1o/arca-router/pkg/vpp/binapi/nat64"
	nt "github.com/akam1o/arca-router/pkg/vpp/binapi/nat_types"
)

type nat64Stub struct {
	nat.RPCService
	rejectEnable bool
	disabled     bool
	ports        []nat.Nat64AddDelInterface
}

func (s *nat64Stub) Nat64PluginEnableDisable(_ context.Context, req *nat.Nat64PluginEnableDisable) (*nat.Nat64PluginEnableDisableReply, error) {
	if req.Enable && s.rejectEnable {
		return nil, errors.New("already enabled")
	}
	s.disabled = !req.Enable
	return &nat.Nat64PluginEnableDisableReply{}, nil
}

func (s *nat64Stub) Nat64GetTimeouts(context.Context, *nat.Nat64GetTimeouts) (*nat.Nat64GetTimeoutsReply, error) {
	return &nat.Nat64GetTimeoutsReply{}, nil
}

func (s *nat64Stub) Nat64SetTimeouts(context.Context, *nat.Nat64SetTimeouts) (*nat.Nat64SetTimeoutsReply, error) {
	return &nat.Nat64SetTimeoutsReply{}, nil
}

func (s *nat64Stub) Nat64AddDelPoolAddrRange(context.Context, *nat.Nat64AddDelPoolAddrRange) (*nat.Nat64AddDelPoolAddrRangeReply, error) {
	return &nat.Nat64AddDelPoolAddrRangeReply{}, nil
}

func (s *nat64Stub) Nat64AddDelInterface(_ context.Context, r *nat.Nat64AddDelInterface) (*nat.Nat64AddDelInterfaceReply, error) {
	s.ports = append(s.ports, *r)
	if r.Flags == nt.NAT_IS_INSIDE && r.IsAdd {
		return nil, errors.New("inside attach failed")
	}
	return &nat.Nat64AddDelInterfaceReply{}, nil
}

func TestNAT64CleanupOnlyOwnInstallation(t *testing.T) {
	b := &NAT64Binding{Inside: 1, Outside: 2, Pool: []string{"192.0.2.10"}, UDPTimeout: 300}
	s := &nat64Stub{rejectEnable: true}
	if err := enableNAT64(t.Context(), s, b); err == nil || s.disabled || len(s.ports) != 0 {
		t.Fatalf("modified preexisting plugin: %+v %v", s, err)
	}
	s.rejectEnable = false
	if err := enableNAT64(t.Context(), s, b); err == nil || !s.disabled || len(s.ports) != 3 {
		t.Fatalf("partial installation: %+v %v", s, err)
	}
	if last := s.ports[2]; last.IsAdd || last.SwIfIndex != 2 || last.Flags != nt.NAT_IS_OUTSIDE {
		t.Fatalf("wrong cleanup: %+v", last)
	}
}

func TestNAT64SessionsJoinByTranslatedTuple(t *testing.T) {
	addr := ip.IP4Address{198, 51, 100, 10}
	local := ip.IP6Address{0x20, 1, 0xd, 0xb8, 15: 2}
	bib := []*nat.Nat64BibDetails{
		{IAddr: local, OAddr: addr, IPort: 8000, OPort: 4000, Proto: 17, SesNum: 2},
		{IAddr: local, OAddr: addr, IPort: 1234, OPort: 4000, Proto: 6, SesNum: 1},
		{IAddr: local, OAddr: addr, IPort: 4444, OPort: 4001, Proto: 17, SesNum: 3, Flags: nt.NAT_IS_STATIC},
	}
	rows := []*nat.Nat64StDetails{
		{IlAddr: local, OlAddr: addr, IlPort: 9000, OlPort: 4000, Proto: 17, OrAddr: ip.IP4Address{192, 0, 2, 10}},
		{IlAddr: local, OlAddr: addr, OlPort: 4000, Proto: 6},
		{IlAddr: local, OlAddr: addr, OlPort: 4001, Proto: 17},
		{IlAddr: ip.IP6Address{15: 3}, OlAddr: addr, OlPort: 4000, Proto: 17},
	}
	s := NAT64State{Pool: []NAT64Pool{{Address: addr.String()}}}
	s.collect(map[ip.IP4Address]int{addr: 0}, bib, rows)
	if s.Pool[0].Bindings != 2 || s.Pool[0].Sessions != 3 || len(s.Sessions) != 2 || s.Sessions[0].Inside != "[2001:db8::2]:8000" || s.Sessions[0].Remote != "192.0.2.10" || s.Sessions[1].Inside != "[2001:db8::2]:1234" {
		t.Fatalf("unexpected translation state: %+v", s)
	}
}
