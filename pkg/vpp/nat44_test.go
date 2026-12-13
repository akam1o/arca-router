package vpp

import (
	"context"
	"errors"
	"testing"

	nat "github.com/akam1o/arca-router/pkg/vpp/binapi/nat44_ed"
	nt "github.com/akam1o/arca-router/pkg/vpp/binapi/nat_types"
)

type nat44Stub struct {
	nat.RPCService
	running nat.Nat44ShowRunningConfigReply
	enabled []bool
}

func (s *nat44Stub) Nat44ShowRunningConfig(context.Context, *nat.Nat44ShowRunningConfig) (*nat.Nat44ShowRunningConfigReply, error) {
	return &s.running, nil
}

func (s *nat44Stub) Nat44EdPluginEnableDisable(_ context.Context, r *nat.Nat44EdPluginEnableDisable) (*nat.Nat44EdPluginEnableDisableReply, error) {
	s.enabled = append(s.enabled, r.Enable)
	return &nat.Nat44EdPluginEnableDisableReply{}, nil
}

func (s *nat44Stub) NatSetTimeouts(context.Context, *nat.NatSetTimeouts) (*nat.NatSetTimeoutsReply, error) {
	return nil, errors.New("timeout update failed")
}

func TestNAT44RefusesUnmanagedState(t *testing.T) {
	s := &nat44Stub{running: nat.Nat44ShowRunningConfigReply{Sessions: 64, Timeouts: nt.NatTimeouts{UDP: 30}}}
	b := &NAT44Binding{Sessions: 64, UDPTimeout: 30}
	// VPP reports false when event logging is enabled.
	for _, old := range []*NAT44Binding{nil, b} {
		if changed, err := changeNAT44(t.Context(), s, old, b, false); err == nil || changed || len(s.enabled) != 0 {
			t.Fatalf("modified unmanaged plugin: %v %v", s.enabled, err)
		}
	}
}

func TestNAT44FailedEnableCleanup(t *testing.T) {
	s := &nat44Stub{}
	changed, err := changeNAT44(t.Context(), s, nil, &NAT44Binding{Sessions: 64}, false)
	if err == nil || changed || len(s.enabled) != 2 || !s.enabled[0] || s.enabled[1] {
		t.Fatalf("partial installation: %v %v", s.enabled, err)
	}
}
