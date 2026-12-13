package vpp

import (
	"context"
	"errors"
	"testing"

	"github.com/akam1o/arca-router/internal/engine"
	"github.com/akam1o/arca-router/internal/model"
	"github.com/akam1o/arca-router/pkg/config"
	"github.com/akam1o/arca-router/pkg/frr"
	pkgvpp "github.com/akam1o/arca-router/pkg/vpp"
)

type flowClient struct {
	pkgvpp.Client
	calls int
	fail  bool
}

func (c *flowClient) SetFilters(_ context.Context, _ uint32, _ string, old, next pkgvpp.Filters) ([]pkgvpp.AppliedFilter, error) {
	c.calls++
	if c.fail {
		return nil, errors.New("ACL update failed")
	}
	if len(old[0][0].Flow) != 1 || len(next[0][0].Flow) != 0 || next[0][0].Name != "EDGE" {
		return nil, errors.New("wrong ACL transition")
	}
	return []pkgvpp.AppliedFilter{{Index: 3}}, nil
}

func (*flowClient) FilterCounters([]pkgvpp.AppliedFilter) (map[string]uint64, error) { return nil, nil }

func TestFlowWithdrawalRetry(t *testing.T) {
	const port = "ge-0/0/0"
	c := &flowClient{}
	p := NewVPPPlugin(c, nil, testLogger())
	p.ifaceIndex[port] = 1
	cfg := model.NewRouterConfig()
	cfg.Interfaces[port] = &model.InterfaceConfig{Units: map[int]*model.Unit{0: {Family: map[string]*model.AddressFamily{"inet": {Input: "EDGE"}}}}}
	cfg.Protocols = &model.ProtocolsConfig{BGP: &model.BGPConfig{FlowPeer: "192.0.2.2", FlowInput: port}}
	eng := engine.NewEngine(nil, testLogger())
	eng.InitializeRunning(cfg, 1)
	p.flow = flowState{binding: flowBindingFor(cfg), terms: []config.FilterTerm{{Name: "fs-one", Action: "discard", Destination: "203.0.113.0/24"}}}
	readErr := errors.New("bgpd down")
	read := func(context.Context, string) (frr.FlowSpec, error) { return frr.FlowSpec{}, readErr }
	if err := p.syncFlowSpec(t.Context(), eng, read); err == nil || c.calls != 0 {
		t.Fatal("read failure treated as withdrawal")
	}
	readErr = nil
	c.fail = true
	if err := p.syncFlowSpec(t.Context(), eng, read); err == nil || len(p.flow.terms) != 1 {
		t.Fatal("lost live discard after failed replacement")
	}
	c.fail = false
	if err := p.syncFlowSpec(t.Context(), eng, read); err != nil || len(p.flow.terms) != 0 || c.calls != 2 {
		t.Fatalf("withdrawal retry: %v", err)
	}
}
