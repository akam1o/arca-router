package vpp

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"testing"

	"github.com/akam1o/arca-router/internal/engine"
	"github.com/akam1o/arca-router/internal/model"
	"github.com/akam1o/arca-router/pkg/config"
	pkgvpp "github.com/akam1o/arca-router/pkg/vpp"
)

type segmentRecorder struct {
	*pkgvpp.MockClient
	ops  []string
	fail string
}

func (c *segmentRecorder) record(what string, add bool) error {
	if !add {
		what = "-" + what
	}
	c.ops = append(c.ops, what)
	if what == c.fail {
		return errors.New("injected segment failure")
	}
	return nil
}

func (c *segmentRecorder) SetSegmentLabel(_ context.Context, l pkgvpp.SegmentLabel, add bool) error {
	return c.record(fmt.Sprint(l.Label), add)
}
func (c *segmentRecorder) SetLocalSID(_ context.Context, s netip.Addr, _ string, add bool) error {
	return c.record(s.String(), add)
}
func (c *segmentRecorder) SetSegmentPolicy(_ context.Context, b pkgvpp.SegmentPolicy, add bool) error {
	return c.record(fmt.Sprint(b.BindingLabel), add)
}
func (c *segmentRecorder) SetSteering(_ context.Context, _ netip.Prefix, b pkgvpp.SegmentPolicy, add bool) error {
	return c.record(fmt.Sprintf("steer:%d", b.BindingLabel), add)
}

func TestSegmentPolicyRollback(t *testing.T) {
	c := &segmentRecorder{MockClient: pkgvpp.NewMockClient()}
	p := NewVPPPlugin(c, nil, testLogger())
	ctx := t.Context()
	if err := p.Init(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := p.Close(); err != nil {
			t.Error(err)
		}
	})
	old := model.NewRouterConfig()
	old.Protocols = &model.ProtocolsConfig{SegmentRouting: &config.SegmentRoutingConfig{
		Policies: []config.SegmentPolicy{
			{Name: "A", BindingSID: "24001", Segments: []string{"16003", "16004"}},
			{Name: "B", BindingSID: "24002", Segments: []string{"16003", "16005"}},
		},
		Steering: []config.SegmentSteering{{Prefix: "192.0.2.0/24", Policy: "A"}, {Prefix: "198.51.100.0/24", Policy: "B"}},
	}}
	next := old.Clone()
	next.Protocols.SegmentRouting.Policies[0].BindingSID = "24003"
	diff := engine.ComputeDiff(old, next)
	c.fail = "steer:24003"
	if err := p.ApplyChanges(ctx, diff); err == nil {
		t.Fatal("accepted failed steering")
	}
	if err := p.RollbackChanges(ctx, diff); err != nil {
		t.Fatal(err)
	}
	want := []string{"-steer:24001", "-24001", "24003", "steer:24003", "-24003", "24001", "steer:24001"}
	if !slices.Equal(c.ops, want) {
		t.Fatalf("partial rollback %v", c.ops)
	}
	c.ops = nil
	c.fail = ""
	if err := p.ApplyChanges(ctx, diff); err != nil {
		t.Fatal(err)
	}
	if err := p.RollbackChanges(ctx, diff); err != nil {
		t.Fatal(err)
	}
	want = slices.Insert(want, 4, "-steer:24003")
	if !slices.Equal(c.ops, want) {
		t.Fatalf("commit rollback %v", c.ops)
	}
}
