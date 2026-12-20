package vpp

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/akam1o/arca-router/internal/engine"
	"github.com/akam1o/arca-router/internal/model"
	pkgvpp "github.com/akam1o/arca-router/pkg/vpp"
)

type rollingBond struct {
	pkgvpp.LACPClient
	actions    []string
	samples    int
	failMember uint32
}

func (b *rollingBond) DetachLACP(_ context.Context, member uint32) error {
	b.actions = append(b.actions, fmt.Sprintf("detach %d", member))
	return nil
}

func (b *rollingBond) AttachLACP(_ context.Context, bond, member uint32, passive bool) error {
	b.actions = append(b.actions, fmt.Sprintf("attach %d/%d passive=%t", bond, member, passive))
	if passive && b.failMember == member {
		return errors.New("attach failed")
	}
	return nil
}

func (b *rollingBond) LACPState(context.Context) (map[uint32]string, error) {
	b.samples++
	state := map[uint32]string{1: "distributing", 2: "down"}
	if b.samples == 4 {
		state[1] = "collecting"
	}
	return state, nil
}

func TestRollingLACPRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client := &rollingBond{}
		var undo []func(context.Context) error
		ctx := t.Context()
		if err := rollLACP(ctx, client, 7, []uint32{1, 2}, true, &undo); err != nil {
			t.Fatal(err)
		}
		// One initial read, two good samples, a flap, then four stable samples.
		if client.samples != 8 {
			t.Fatalf("accepted unstable link after %d reads", client.samples)
		}
		want := []string{"detach 2", "attach 7/2 passive=true", "detach 1", "attach 7/1 passive=true"}
		if !slices.Equal(client.actions, want) {
			t.Fatalf("expected down member first: %v", client.actions)
		}
		ctx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
		defer cancel()
		if err := waitLACP(ctx, client, 2); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("down member: %v", err)
		}
	})
}

func TestRollingLACPPartialFailureUndo(t *testing.T) {
	client := &rollingBond{failMember: 1}
	var undo []func(context.Context) error
	if err := rollLACP(t.Context(), client, 7, []uint32{1, 2}, true, &undo); err == nil {
		t.Fatal("failed attach accepted")
	}
	for _, revert := range slices.Backward(undo) {
		if err := revert(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{
		"detach 2", "attach 7/2 passive=true", "detach 1", "attach 7/1 passive=true",
		"attach 7/1 passive=false", "detach 2", "attach 7/2 passive=false",
	}
	if !slices.Equal(client.actions, want) {
		t.Fatalf("unexpected recovery order: %v", client.actions)
	}
}

func TestTaggedBondDependencyOrder(t *testing.T) {
	cfg := &model.RouterConfig{Interfaces: map[string]*model.InterfaceConfig{
		"ge-0/0/1": {Aggregate: "ae0"},
		"ge-0/0/0": {Aggregate: "ae0"},
		"ae0": {LACP: true, Units: map[int]*model.Unit{
			0: {}, 10: {VLANID: 100}, 20: {VLANID: 200},
		}},
	}}
	if got := members(cfg, "ae0"); !slices.Equal(got, []string{"ge-0/0/0", "ge-0/0/1"}) {
		t.Fatalf("bond members: %v", got)
	}
	expanded := expandUnits(cfg)
	if len(expanded.Interfaces["ae0"].Units) != 1 || expanded.Interfaces["ae0"].Units[0] == nil {
		t.Fatal("only the untagged unit should stay on the parent")
	}
	want := []string{"ge-0/0/0", "ge-0/0/1", "ae0", "ae0.10", "ae0.20"}
	if got := portOrder(expanded.Interfaces, false); !slices.Equal(got, want) {
		t.Fatalf("creation order: %v", got)
	}
	diff := &engine.ConfigDiff{OldConfig: expanded, InterfacesRemoved: []string{"ae0", "ge-0/0/1", "ae0.20", "ae0.10"}}
	if got := removedPortOrder(diff); !slices.Equal(got, []string{"ae0.20", "ae0.10", "ae0", "ge-0/0/1"}) {
		t.Fatalf("removal order: %v", got)
	}
	expanded.Interfaces["ae0.10"].Units[10].VLANID = 101
	if cfg.Interfaces["ae0"].Units[10].VLANID != 100 || len(cfg.Interfaces) != 3 {
		t.Fatal("expansion modified the input snapshot")
	}
}

func TestBondIdentityOnlySharedForAllActive(t *testing.T) {
	vni := &model.EVPNVNI{AccessInterface: "ae0", ESI: "00:01:02:03:04:05:06:07:08:09", RedundancyMode: "single-active"}
	cfg := &model.RouterConfig{Protocols: &model.ProtocolsConfig{EVPN: &model.EVPNConfig{VNIs: map[int]*model.EVPNVNI{10: vni}}}}
	if got := bondESI(cfg, "ae0"); got != "" {
		t.Fatalf("single-active bond shares actor identity %q", got)
	}
	vni.RedundancyMode = "all-active"
	if bondESI(cfg, "ae0") != vni.ESI || bondESI(cfg, "ae1") != "" {
		t.Fatal("shared identity must be scoped to the all-active access interface")
	}
}
