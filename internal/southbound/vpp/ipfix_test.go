package vpp

import (
	"context"
	"maps"
	"testing"

	"github.com/akam1o/arca-router/internal/engine"
	"github.com/akam1o/arca-router/internal/model"
	"github.com/akam1o/arca-router/pkg/config"
	pkgvpp "github.com/akam1o/arca-router/pkg/vpp"
)

type probeChange struct {
	old, next pkgvpp.IPFIXBinding
	adopt     bool
}

type probeRecorder struct {
	*pkgvpp.MockClient
	calls []probeChange
}

func (c *probeRecorder) ChangeIPFIX(_ context.Context, old, next pkgvpp.IPFIXBinding, adopt bool) (bool, error) {
	c.calls = append(c.calls, probeChange{old, next, adopt})
	return true, nil
}

func TestIPFIXInterfaceTranslationAndUndo(t *testing.T) {
	client := &probeRecorder{MockClient: pkgvpp.NewMockClient()}
	p := NewVPPPlugin(client, nil, nil)
	p.resumeEVPN = true
	p.ifaceIndex["eth0"] = 7
	f := &config.IPFIX{Source: "192.0.2.1", Collector: "192.0.2.9", Port: 4739, Interfaces: map[string]string{"eth0": "dual", "eth1": "inet6"}}
	diff := &engine.ConfigDiff{OldConfig: &model.RouterConfig{}, NewConfig: &model.RouterConfig{IPFIX: f}}
	var undo []func(context.Context) error
	for _, id := range []uint32{0, 7} {
		p.ifaceIndex["eth1"] = id
		if err := p.applyIPFIX(t.Context(), diff, &undo); err == nil || len(undo) != 0 || len(client.calls) != 0 {
			t.Fatalf("invalid index %d reached VPP", id)
		}
	}
	p.ifaceIndex["eth1"] = 9
	if err := p.applyIPFIX(t.Context(), diff, &undo); err != nil || len(undo) != 1 {
		t.Fatalf("apply: %v", err)
	}
	p.ifaceIndex["eth1"] = 10
	if err := undo[0](t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(client.calls) != 2 {
		t.Fatal(client.calls)
	}
	apply, revert := client.calls[0], client.calls[1]
	if !apply.adopt || revert.adopt || !maps.Equal(apply.next.Interfaces, map[uint32]string{7: "dual", 9: "inet6"}) || !maps.Equal(revert.old.Interfaces, apply.next.Interfaces) || len(revert.next.Interfaces) != 0 || revert.old.Port != 4739 || revert.old.Collector != f.Collector {
		t.Fatalf("unexpected changes: %+v", client.calls)
	}
}
