package vpp

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	it "github.com/akam1o/arca-router/pkg/vpp/binapi/interface_types"
	ip "github.com/akam1o/arca-router/pkg/vpp/binapi/ip_types"
	nat "github.com/akam1o/arca-router/pkg/vpp/binapi/nat64"
	nt "github.com/akam1o/arca-router/pkg/vpp/binapi/nat_types"
)

type NAT64Binding struct {
	Inside, Outside uint32
	Pool            []string
	UDPTimeout      uint32
}
type NAT64Pool struct {
	Address            string
	Bindings, Sessions uint64
}
type NAT64Session struct {
	Protocol                   uint32
	Inside, Translated, Remote string
}
type NAT64State struct {
	UDPTimeout uint32
	Pool       []NAT64Pool
	Sessions   []NAT64Session
	Truncated  bool
}
type NAT64Client interface {
	ChangeNAT64(context.Context, *NAT64Binding, *NAT64Binding, bool) (bool, error)
	NAT64State(context.Context, bool) (NAT64State, error)
}

// NAT64 has no enabled-state API. Only adopt a complete persisted binding,
// and never disable a plugin merely because an enable call failed.
func verifyNAT64(ctx context.Context, a nat.RPCService, want *NAT64Binding) (bool, error) {
	conflict := errors.New("unmanaged or changed VPP NAT64 configuration")
	ports, err := natRows(a.Nat64InterfaceDump(ctx, &nat.Nat64InterfaceDump{}))
	if err != nil {
		return false, err
	}
	pool, err := natRows(a.Nat64PoolAddrDump(ctx, &nat.Nat64PoolAddrDump{}))
	if err != nil {
		return false, err
	}
	prefixes, err := natRows(a.Nat64PrefixDump(ctx, &nat.Nat64PrefixDump{}))
	if err != nil {
		return false, err
	}
	if len(prefixes) > 0 {
		return false, conflict
	}
	if len(ports) == 0 && len(pool) == 0 {
		return false, nil
	}
	if want == nil || len(ports) != 2 || len(pool) != len(want.Pool) {
		return false, conflict
	}
	roles := map[uint32]nt.NatConfigFlags{want.Inside: nt.NAT_IS_INSIDE, want.Outside: nt.NAT_IS_OUTSIDE}
	for _, p := range ports {
		idx := uint32(p.SwIfIndex)
		if role, ok := roles[idx]; !ok || p.Flags != role {
			return false, conflict
		}
		delete(roles, idx)
	}
	addresses := map[string]bool{}
	for _, addr := range want.Pool {
		addresses[addr] = true
	}
	for _, p := range pool {
		if p.VrfID != math.MaxUint32 || !addresses[p.Address.String()] {
			return false, conflict
		}
		delete(addresses, p.Address.String())
	}
	timers, err := a.Nat64GetTimeouts(ctx, &nat.Nat64GetTimeouts{})
	if err != nil {
		return false, err
	}
	if timers.UDP != want.UDPTimeout {
		return false, conflict
	}
	bib, err := natRows(a.Nat64BibDump(ctx, &nat.Nat64BibDump{Proto: 255}))
	if err != nil {
		return false, err
	}
	for _, b := range bib {
		if b.Flags&nt.NAT_IS_STATIC != 0 || b.VrfID != 0 {
			return false, conflict
		}
	}
	return true, nil
}

func nat64Port(ctx context.Context, a nat.RPCService, idx uint32, role nt.NatConfigFlags, add bool) error {
	_, err := a.Nat64AddDelInterface(ctx, &nat.Nat64AddDelInterface{SwIfIndex: it.InterfaceIndex(idx), Flags: role, IsAdd: add})
	return err
}

func disableNAT64(ctx context.Context, a nat.RPCService, b *NAT64Binding) error {
	// Detach explicitly: VPP 26.10 plugin_disable passes the full flag
	// mask to a boolean is_inside argument, even for outside interfaces.
	if err := nat64Port(ctx, a, b.Inside, nt.NAT_IS_INSIDE, false); err != nil {
		return err
	}
	if err := nat64Port(ctx, a, b.Outside, nt.NAT_IS_OUTSIDE, false); err != nil {
		return errors.Join(err, nat64Port(ctx, a, b.Inside, nt.NAT_IS_INSIDE, true))
	}
	_, err := a.Nat64PluginEnableDisable(ctx, &nat.Nat64PluginEnableDisable{})
	return err
}

func enableNAT64(ctx context.Context, a nat.RPCService, b *NAT64Binding) (err error) {
	if b == nil {
		return nil
	}
	// VPP limits each table to ten entries per bucket. Leave room for
	// all UDP ports on a single pool address before hitting either cap.
	if _, err = a.Nat64PluginEnableDisable(ctx, &nat.Nat64PluginEnableDisable{Enable: true, BibBuckets: 8192, StBuckets: 8192}); err != nil {
		return err
	}
	var inside, outside bool
	defer func() {
		if err == nil {
			return
		}
		clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if inside {
			err = errors.Join(err, nat64Port(clean, a, b.Inside, nt.NAT_IS_INSIDE, false))
		}
		if outside {
			err = errors.Join(err, nat64Port(clean, a, b.Outside, nt.NAT_IS_OUTSIDE, false))
		}
		_, e := a.Nat64PluginEnableDisable(clean, &nat.Nat64PluginEnableDisable{})
		err = errors.Join(err, e)
	}()
	t, err := a.Nat64GetTimeouts(ctx, &nat.Nat64GetTimeouts{})
	if err != nil {
		return err
	}
	if _, err = a.Nat64SetTimeouts(ctx, &nat.Nat64SetTimeouts{UDP: b.UDPTimeout, TCPEstablished: t.TCPEstablished, TCPTransitory: t.TCPTransitory, ICMP: t.ICMP}); err != nil {
		return err
	}
	for _, raw := range b.Pool {
		addr, e := ip.ParseIP4Address(raw)
		if e != nil {
			return e
		}
		if _, err = a.Nat64AddDelPoolAddrRange(ctx, &nat.Nat64AddDelPoolAddrRange{StartAddr: addr, EndAddr: addr, VrfID: math.MaxUint32, IsAdd: true}); err != nil {
			return err
		}
	}
	if err = nat64Port(ctx, a, b.Outside, nt.NAT_IS_OUTSIDE, true); err != nil {
		return err
	}
	outside = true
	if err = nat64Port(ctx, a, b.Inside, nt.NAT_IS_INSIDE, true); err != nil {
		return err
	}
	inside = true
	ok, err := verifyNAT64(ctx, a, b)
	if err == nil && !ok {
		return errors.New("missing NAT64 binding after installation")
	}
	return err
}

func (c *govppClient) ChangeNAT64(ctx context.Context, old, next *NAT64Binding, adopt bool) (bool, error) {
	a := nat.NewServiceClient(c.conn)
	want := old
	if adopt && old == nil {
		want = next
	}
	present, err := verifyNAT64(ctx, a, want)
	if err != nil {
		return false, err
	}
	if present {
		if old == nil {
			return false, nil
		}
		if err = disableNAT64(ctx, a, old); err != nil {
			return false, err
		}
	} else if old != nil {
		return false, errors.New("managed NAT64 binding missing")
	}
	if err = enableNAT64(ctx, a, next); err != nil {
		restore, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		return false, errors.Join(err, enableNAT64(restore, a, old))
	}
	return true, nil
}

func (c *govppClient) NAT64State(ctx context.Context, detail bool) (NAT64State, error) {
	a := nat.NewServiceClient(c.conn)
	var state NAT64State
	pool, err := natRows(a.Nat64PoolAddrDump(ctx, &nat.Nat64PoolAddrDump{}))
	if err != nil || len(pool) == 0 {
		return state, err
	}
	t, err := a.Nat64GetTimeouts(ctx, &nat.Nat64GetTimeouts{})
	if err != nil {
		return state, err
	}
	state.UDPTimeout = t.UDP
	indexes := map[ip.IP4Address]int{}
	for _, p := range pool {
		indexes[p.Address] = len(state.Pool)
		state.Pool = append(state.Pool, NAT64Pool{Address: p.Address.String()})
	}
	bib, err := natRows(a.Nat64BibDump(ctx, &nat.Nat64BibDump{Proto: 255}))
	if err != nil {
		return state, err
	}
	var rows []*nat.Nat64StDetails
	if detail {
		rows, err = natRows(a.Nat64StDump(ctx, &nat.Nat64StDump{Proto: 255}))
		if err != nil {
			return state, err
		}
	}
	state.collect(indexes, bib, rows)
	return state, nil
}

func (s *NAT64State) collect(indexes map[ip.IP4Address]int, bib []*nat.Nat64BibDetails, rows []*nat.Nat64StDetails) {
	// VPP 26.10 overwrites il_port with the remote port in ST details.
	// Resolve the inside port via the binding table instead.
	type key struct {
		addr  ip.IP4Address
		port  uint16
		proto uint8
	}
	bindings := make(map[key]*nat.Nat64BibDetails, len(bib))
	for _, b := range bib {
		i, ok := indexes[b.OAddr]
		if !ok || b.Flags&nt.NAT_IS_STATIC != 0 || b.VrfID != 0 {
			continue
		}
		s.Pool[i].Bindings++
		s.Pool[i].Sessions += uint64(b.SesNum)
		if len(rows) > 0 {
			bindings[key{b.OAddr, b.OPort, b.Proto}] = b
		}
	}
	for _, r := range rows {
		b := bindings[key{r.OlAddr, r.OlPort, r.Proto}]
		if b == nil || r.IlAddr != b.IAddr || r.VrfID != 0 {
			continue
		}
		if len(s.Sessions) == 256 {
			s.Truncated = true
			break
		}
		s.Sessions = append(s.Sessions, NAT64Session{Protocol: uint32(b.Proto), Inside: fmt.Sprintf("[%s]:%d", b.IAddr, b.IPort), Translated: fmt.Sprintf("%s:%d", b.OAddr, b.OPort), Remote: r.OrAddr.String()})
	}
}
