package vpp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"time"

	it "github.com/akam1o/arca-router/pkg/vpp/binapi/interface_types"
	ip "github.com/akam1o/arca-router/pkg/vpp/binapi/ip_types"
	nat "github.com/akam1o/arca-router/pkg/vpp/binapi/nat44_ed"
	nt "github.com/akam1o/arca-router/pkg/vpp/binapi/nat_types"
)

type NAT44Binding struct {
	Inside, Outside      uint32
	Pool                 []string
	Sessions, UDPTimeout uint32
}
type NAT44Pool struct {
	Address                string
	Active, Packets, Bytes uint64
}
type NAT44Session struct {
	Inside, Outside, Remote string
	Protocol                uint32
	Packets, Bytes, Idle    uint64
}
type NAT44State struct {
	Limit, UDPTimeout uint32
	Pool              []NAT44Pool
	Sessions          []NAT44Session
	Truncated         bool
}
type NAT44Client interface {
	ChangeNAT44(context.Context, *NAT44Binding, *NAT44Binding, bool) (bool, error)
	NAT44State(context.Context, bool) (NAT44State, error)
}

func natRows[T any](stream interface{ Recv() (*T, error) }, err error) ([]*T, error) {
	if err != nil {
		return nil, err
	}
	var rows []*T
	for {
		row, e := stream.Recv()
		if e == io.EOF {
			return rows, nil
		}
		if e != nil {
			return nil, e
		}
		rows = append(rows, row)
	}
}

// Disabling NAT44-ED clears the entire plugin. Refuse to do this when
// the interface roles, addresses or other global translation state drift.
func verifyNAT44(ctx context.Context, a nat.RPCService, want *NAT44Binding, r *nat.Nat44ShowRunningConfigReply) error {
	conflict := errors.New("unmanaged or changed VPP NAT44-ED configuration")
	if want == nil {
		return conflict
	}
	// VPP 26.10 nat/lib/ipfix_logging.c returns !enabled in
	// nat_ipfix_logging_enabled(), including in show_running_config.
	logging := !r.IpfixLoggingEnabled
	if r.InsideVrf != 0 || r.OutsideVrf != 0 || r.ForwardingEnabled || logging || r.Sessions != want.Sessions || r.Timeouts.UDP != want.UDPTimeout {
		return fmt.Errorf("%w: VRFs %d/%d forwarding=%t ipfix=%t sessions=%d (expected %d) UDP=%d (expected %d)", conflict, r.InsideVrf, r.OutsideVrf, r.ForwardingEnabled, logging, r.Sessions, want.Sessions, r.Timeouts.UDP, want.UDPTimeout)
	}
	ports, err := natRows(a.Nat44InterfaceDump(ctx, &nat.Nat44InterfaceDump{}))
	if err != nil {
		return err
	}
	roles := map[uint32]nt.NatConfigFlags{want.Inside: nt.NAT_IS_INSIDE, want.Outside: nt.NAT_IS_OUTSIDE}
	for _, p := range ports {
		idx := uint32(p.SwIfIndex)
		if role, ok := roles[idx]; !ok || role != p.Flags {
			return fmt.Errorf("%w: interface %d flags %d", conflict, idx, p.Flags)
		}
		delete(roles, idx)
	}
	if len(roles) != 0 {
		return fmt.Errorf("%w: missing interfaces", conflict)
	}
	addresses, err := natRows(a.Nat44AddressDump(ctx, &nat.Nat44AddressDump{}))
	if err != nil {
		return err
	}
	if len(addresses) != len(want.Pool) {
		return fmt.Errorf("%w: pool size", conflict)
	}
	for _, addr := range addresses {
		if addr.Flags != 0 || addr.VrfID != math.MaxUint32 || !slices.Contains(want.Pool, addr.IPAddress.String()) {
			return fmt.Errorf("%w: address %s vrf %d flags %d", conflict, addr.IPAddress, addr.VrfID, addr.Flags)
		}
	}
	if rows, e := natRows(a.Nat44StaticMappingDump(ctx, &nat.Nat44StaticMappingDump{})); e != nil || len(rows) > 0 {
		return errors.Join(conflict, e)
	}
	if rows, e := natRows(a.Nat44IdentityMappingDump(ctx, &nat.Nat44IdentityMappingDump{})); e != nil || len(rows) > 0 {
		return errors.Join(conflict, e)
	}
	if rows, e := natRows(a.Nat44LbStaticMappingDump(ctx, &nat.Nat44LbStaticMappingDump{})); e != nil || len(rows) > 0 {
		return errors.Join(conflict, e)
	}
	if rows, e := natRows(a.Nat44InterfaceAddrDump(ctx, &nat.Nat44InterfaceAddrDump{})); e != nil || len(rows) > 0 {
		return errors.Join(conflict, e)
	}
	if rows, e := natRows(a.Nat44EdVrfTablesV2Dump(ctx, &nat.Nat44EdVrfTablesV2Dump{})); e != nil || len(rows) > 0 {
		return errors.Join(fmt.Errorf("%w: %d VRF tables", conflict, len(rows)), e)
	}
	out, e := a.Nat44EdOutputInterfaceGet(ctx, &nat.Nat44EdOutputInterfaceGet{})
	if e != nil {
		return e
	}
	if _, _, e = out.Recv(); e != io.EOF {
		return errors.Join(conflict, e)
	}
	return nil
}

func disableNAT44(ctx context.Context, a nat.RPCService) error {
	_, err := a.Nat44EdPluginEnableDisable(ctx, &nat.Nat44EdPluginEnableDisable{})
	return err
}

func enableNAT44(ctx context.Context, a nat.RPCService, b *NAT44Binding) (err error) {
	if b == nil {
		return nil
	}
	if _, err = a.Nat44EdPluginEnableDisable(ctx, &nat.Nat44EdPluginEnableDisable{Enable: true, Sessions: b.Sessions, Flags: nat.NAT44_IS_ENDPOINT_DEPENDENT}); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			err = errors.Join(err, disableNAT44(clean, a))
		}
	}()
	r, err := a.Nat44ShowRunningConfig(ctx, &nat.Nat44ShowRunningConfig{})
	if err != nil {
		return err
	}
	t := r.Timeouts
	if _, err = a.NatSetTimeouts(ctx, &nat.NatSetTimeouts{UDP: b.UDPTimeout, TCPEstablished: t.TCPEstablished, TCPTransitory: t.TCPTransitory, ICMP: t.ICMP}); err != nil {
		return err
	}
	for _, raw := range b.Pool {
		addr, e := ip.ParseIP4Address(raw)
		if e != nil {
			return e
		}
		if _, err = a.Nat44AddDelAddressRange(ctx, &nat.Nat44AddDelAddressRange{IsAdd: true, FirstIPAddress: addr, LastIPAddress: addr, VrfID: math.MaxUint32}); err != nil {
			return err
		}
	}
	for _, port := range []struct {
		idx  uint32
		role nt.NatConfigFlags
	}{{b.Outside, nt.NAT_IS_OUTSIDE}, {b.Inside, nt.NAT_IS_INSIDE}} {
		if _, err = a.Nat44InterfaceAddDelFeature(ctx, &nat.Nat44InterfaceAddDelFeature{IsAdd: true, SwIfIndex: it.InterfaceIndex(port.idx), Flags: port.role}); err != nil {
			return err
		}
	}
	r, err = a.Nat44ShowRunningConfig(ctx, &nat.Nat44ShowRunningConfig{})
	if err != nil {
		return err
	}
	return verifyNAT44(ctx, a, b, r)
}

func (c *govppClient) ChangeNAT44(ctx context.Context, old, next *NAT44Binding, adopt bool) (bool, error) {
	return changeNAT44(ctx, nat.NewServiceClient(c.conn), old, next, adopt)
}

func changeNAT44(ctx context.Context, a nat.RPCService, old, next *NAT44Binding, adopt bool) (bool, error) {
	running, err := a.Nat44ShowRunningConfig(ctx, &nat.Nat44ShowRunningConfig{})
	if err != nil {
		return false, err
	}
	if running.Sessions != 0 {
		if adopt && old == nil {
			return false, verifyNAT44(ctx, a, next, running)
		}
		if err = verifyNAT44(ctx, a, old, running); err != nil {
			return false, err
		}
		if err = disableNAT44(ctx, a); err != nil {
			return false, err
		}
	} else if old != nil {
		return false, errors.New("managed NAT44 plugin is disabled")
	}
	if err = enableNAT44(ctx, a, next); err != nil {
		restore, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		return false, errors.Join(err, enableNAT44(restore, a, old))
	}
	return true, nil
}

func (c *govppClient) NAT44State(ctx context.Context, detail bool) (NAT44State, error) {
	a := nat.NewServiceClient(c.conn)
	var state NAT44State
	r, err := a.Nat44ShowRunningConfig(ctx, &nat.Nat44ShowRunningConfig{})
	if err != nil || r.Sessions == 0 {
		return state, err
	}
	state.Limit, state.UDPTimeout = r.Sessions, r.Timeouts.UDP
	pool, err := natRows(a.Nat44AddressDump(ctx, &nat.Nat44AddressDump{}))
	if err != nil {
		return state, err
	}
	indexes := map[ip.IP4Address]int{}
	for _, row := range pool {
		indexes[row.IPAddress] = len(state.Pool)
		state.Pool = append(state.Pool, NAT44Pool{Address: row.IPAddress.String()})
	}
	users, err := natRows(a.Nat44UserDump(ctx, &nat.Nat44UserDump{}))
	if err != nil {
		return state, err
	}
	// User dumps are per worker, but each session query walks all workers.
	seen := make(map[nat.Nat44UserSessionV3Dump]bool, len(users))
	for _, user := range users {
		query := nat.Nat44UserSessionV3Dump{IPAddress: user.IPAddress, VrfID: user.VrfID}
		if seen[query] {
			continue
		}
		seen[query] = true
		rows, e := natRows(a.Nat44UserSessionV3Dump(ctx, &query))
		if e != nil {
			return state, e
		}
		for _, s := range rows {
			i, ok := indexes[s.OutsideIPAddress]
			if !ok || s.IsTimedOut || s.Flags&nt.NAT_IS_STATIC != 0 {
				continue
			}
			p := &state.Pool[i]
			p.Active++
			p.Packets += uint64(s.TotalPkts)
			p.Bytes += s.TotalBytes
			if !detail {
				continue
			}
			if len(state.Sessions) >= 256 {
				state.Truncated = true
				continue
			}
			state.Sessions = append(state.Sessions, NAT44Session{
				Inside: fmt.Sprintf("%s:%d", s.InsideIPAddress, s.InsidePort), Outside: fmt.Sprintf("%s:%d", s.OutsideIPAddress, s.OutsidePort), Remote: fmt.Sprintf("%s:%d", s.ExtHostAddress, s.ExtHostPort),
				Protocol: uint32(s.Protocol), Packets: uint64(s.TotalPkts), Bytes: s.TotalBytes, Idle: s.TimeSinceLastHeard})
		}
	}
	return state, nil
}
