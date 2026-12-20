package vpp

import (
	"context"
	"errors"
	"net/netip"
	"reflect"
	"testing"

	"github.com/akam1o/arca-router/internal/engine"
	"github.com/akam1o/arca-router/internal/model"
	"github.com/akam1o/arca-router/pkg/config"
	v "github.com/akam1o/arca-router/pkg/vpp"
)

type diagnosticVPP struct {
	*v.MockClient
	n44              *v.NAT44Binding
	n64              *v.NAT64Binding
	adopt44, adopt64 bool
}

func (d *diagnosticVPP) ChangeNAT44(_ context.Context, old, next *v.NAT44Binding, adopt bool) (bool, error) {
	if !reflect.DeepEqual(old, d.n44) {
		return false, errors.New("unexpected old NAT44 binding")
	}
	d.n44, d.adopt44 = next, adopt
	return true, nil
}
func (d *diagnosticVPP) ChangeNAT64(_ context.Context, old, next *v.NAT64Binding, adopt bool) (bool, error) {
	if !reflect.DeepEqual(old, d.n64) {
		return false, errors.New("unexpected old NAT64 binding")
	}
	d.n64, d.adopt64 = next, adopt
	return true, nil
}
func (d *diagnosticVPP) NAT44State(ctx context.Context, detail bool) (v.NAT44State, error) {
	if _, ok := ctx.Deadline(); !ok || !detail {
		return v.NAT44State{}, errors.New("expected bounded detail request")
	}
	return v.NAT44State{Limit: d.n44.Sessions, UDPTimeout: d.n44.UDPTimeout}, nil
}
func (d *diagnosticVPP) NAT64State(ctx context.Context, detail bool) (v.NAT64State, error) {
	if _, ok := ctx.Deadline(); !ok || detail {
		return v.NAT64State{}, errors.New("expected bounded summary request")
	}
	return v.NAT64State{UDPTimeout: d.n64.UDPTimeout}, nil
}
func (*diagnosticVPP) ProcessID(context.Context) (uint32, error) { return 101, nil }
func (*diagnosticVPP) LookupForwarding(_ context.Context, table uint32, dst netip.Addr) (v.ForwardingRoute, error) {
	if table != 42 {
		return v.ForwardingRoute{}, errors.New("unknown table")
	}
	return v.ForwardingRoute{Prefix: netip.PrefixFrom(dst, 24).Masked(), Paths: []v.ForwardingPath{{Interface: "avf0", Index: 7}, {Interface: "vxlan4", Index: 8}, {Index: 7, Action: "drop"}}}, nil
}
func (*diagnosticVPP) LookupSegmentLabel(_ context.Context, label uint32) ([]v.ForwardingPath, error) {
	if label != 16000 {
		return nil, errors.New("unknown label")
	}
	return []v.ForwardingPath{{Interface: "avf0", Index: 7}}, nil
}
func (*diagnosticVPP) LookupPrefix(_ context.Context, _ netip.Addr, cover netip.Prefix) (netip.Prefix, error) {
	return cover, nil
}
func (*diagnosticVPP) RouteNetlinkSocket(context.Context) (v.RouteSocket, error) {
	return v.RouteSocket{Inode: 42, Drops: 1 << 34}, nil
}

type interruptedNAT struct {
	*diagnosticVPP
	cancel context.CancelFunc
}

func (d *interruptedNAT) ChangeNAT44(ctx context.Context, old, next *v.NAT44Binding, adopt bool) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	changed, err := d.diagnosticVPP.ChangeNAT44(ctx, old, next, adopt)
	if changed && next != nil {
		d.cancel()
		return true, ctx.Err()
	}
	return changed, err
}

func TestCanceledNATApplyRestoresBothFamilies(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	d := &interruptedNAT{&diagnosticVPP{MockClient: v.NewMockClient()}, cancel}
	p := NewVPPPlugin(d, nil, testLogger())
	p.ifaceIndex["in"], p.ifaceIndex["out"] = 7, 8
	next := model.NewRouterConfig()
	next.NAT44 = &config.NAT44{Inside: "in", Outside: "out", Pool: []string{"192.0.2.1"}}
	next.NAT64 = &config.NAT64{Inside: "in", Outside: "out", Pool: []string{"192.0.2.2"}}
	diff := engine.ComputeDiff(model.NewRouterConfig(), next)
	if err := p.ApplyChanges(ctx, diff); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation after NAT44 install: %v", err)
	}
	if !p.applyFailureRolledBack || d.n44 != nil || d.n64 != nil {
		t.Fatalf("partial NAT state: %+v %+v", d.n44, d.n64)
	}
	if err := p.RollbackChanges(t.Context(), diff); err != nil {
		t.Fatal(err)
	}
}

func TestPluginNATApplyAndUndo(t *testing.T) {
	ctx := t.Context()
	d := &diagnosticVPP{MockClient: v.NewMockClient()}
	p := NewVPPPlugin(d, nil, testLogger())
	p.resumeEVPN = true
	p.ifaceIndex["in"] = 7
	diff := &engine.ConfigDiff{OldConfig: model.NewRouterConfig(), NewConfig: &model.RouterConfig{
		NAT44: &config.NAT44{Inside: "in", Outside: "out", Pool: []string{"192.0.2.1"}},
		NAT64: &config.NAT64{Inside: "in", Outside: "out", Pool: []string{"192.0.2.2"}},
	}}
	var undo []func(context.Context) error
	for _, idx := range []uint32{0, 7} {
		p.ifaceIndex["out"] = idx
		if p.applyNAT44(ctx, diff, &undo) == nil || p.applyNAT64(ctx, diff, &undo) == nil || len(undo) != 0 {
			t.Fatalf("accepted outside index %d", idx)
		}
	}
	p.ifaceIndex["out"] = 8
	if err := p.applyNAT44(ctx, diff, &undo); err != nil {
		t.Fatal(err)
	}
	if err := p.applyNAT64(ctx, diff, &undo); err != nil {
		t.Fatal(err)
	}
	if !d.adopt44 || !d.adopt64 || d.n44.Inside != 7 || d.n44.Outside != 8 || d.n64.Inside != 7 || d.n64.Outside != 8 || d.n44.Pool[0] != "192.0.2.1" || d.n64.Pool[0] != "192.0.2.2" {
		t.Fatalf("bindings: %+v %+v", d.n44, d.n64)
	}
	if s, err := p.NAT44State(ctx, true); err != nil || s.Limit != 4096 || s.UDPTimeout != 300 {
		t.Fatalf("NAT44 defaults: %+v %v", s, err)
	}
	if s, err := p.NAT64State(ctx, false); err != nil || s.UDPTimeout != 300 {
		t.Fatalf("NAT64 defaults: %+v %v", s, err)
	}
	p.ifaceIndex["out"] = 9
	if err := p.executeRollback(ctx, undo); err != nil || d.n44 != nil || d.n64 != nil || d.adopt44 || d.adopt64 {
		t.Fatalf("rollback: %+v %v", d, err)
	}
}

func TestPluginForwardingPortNames(t *testing.T) {
	ctx := t.Context()
	p := NewVPPPlugin(&diagnosticVPP{MockClient: v.NewMockClient()}, nil, testLogger())
	p.vppPID = 101
	p.ifaceIndex["ge-0/0/1"] = 7
	dst := netip.MustParseAddr("192.0.2.1")
	r, err := p.LookupForwarding(ctx, 42, dst)
	if err != nil || len(r.Paths) != 3 || r.Paths[0].Interface != "ge-0/0/1" || r.Paths[1].Interface != "vxlan4" || r.Paths[2].Interface != "" {
		t.Fatalf("paths: %+v %v", r, err)
	}
	if got, err := p.LookupPrefix(ctx, dst, r.Prefix); err != nil || got != netip.MustParsePrefix("192.0.2.0/24") {
		t.Fatalf("prefix: %s %v", got, err)
	}
	if s, err := p.RouteNetlinkSocket(ctx); err != nil || s.Inode != 42 || s.Drops != 1<<34 {
		t.Fatalf("netlink: %+v %v", s, err)
	}
	if paths, err := p.LookupSegmentLabel(ctx, 16000); err != nil || len(paths) != 1 || paths[0].Interface != "ge-0/0/1" {
		t.Fatalf("segment: %+v %v", paths, err)
	}
	p.flow.binding.input = "eth0"
	p.flow.terms = []config.FilterTerm{{Name: "feed"}}
	terms := p.ForwardingFlowTerms("eth0")
	terms[0].Name = "changed"
	if p.ForwardingFlowTerms("eth0")[0].Name != "feed" || p.ForwardingFlowTerms("eth1") != nil {
		t.Fatal("flow terms escaped ingress scope")
	}
}

func TestPluginDiagnosticFailures(t *testing.T) {
	ctx := t.Context()
	dst := netip.MustParseAddr("192.0.2.1")
	for _, client := range []v.Client{v.NewMockClient(), &diagnosticVPP{MockClient: v.NewMockClient()}} {
		p := NewVPPPlugin(client, nil, testLogger())
		if _, ok := client.(*diagnosticVPP); ok {
			p.vppPID = 100
		} else {
			if _, err := p.RouteNetlinkSocket(ctx); err == nil {
				t.Error("missing socket reader")
			}
			if _, err := p.LookupPrefix(ctx, dst, netip.Prefix{}); err == nil {
				t.Error("missing prefix reader")
			}
		}
		if _, err := p.LookupForwarding(ctx, 42, dst); err == nil {
			t.Error("unexpected route")
		}
		if _, err := p.LookupSegmentLabel(ctx, 16000); err == nil {
			t.Error("unexpected label")
		}
		if _, err := p.NAT44State(ctx, true); err == nil {
			t.Error("unexpected NAT44 state")
		}
		if _, err := p.NAT64State(ctx, false); err == nil {
			t.Error("unexpected NAT64 state")
		}
	}
}
