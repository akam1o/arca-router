package vpp

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	pkgvpp "github.com/akam1o/arca-router/pkg/vpp"
)

func TestCounterCheckpointRestart(t *testing.T) {
	const key = "input/inet/EDGE/deny"
	path := filepath.Join(t.TempDir(), "counts.json")
	saved := counterCheckpoint{PID: 42, Ports: map[string]map[string]counterSample{
		"ae0.7": {key: {Index: 3, Offset: 25, Total: 102}},
	}}
	if err := saved.save(path); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		pid     uint32
		adopted bool
		want    uint64
	}{
		{"live ACL still counts", 42, true, 25},
		{"both processes replaced", 43, false, 102},
		{"same PID and index reused", 42, false, 102},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := NewVPPPlugin(nil, nil, testLogger())
			p.vppPID = tc.pid
			p.filters["ae0.7"] = []pkgvpp.AppliedFilter{{Index: 3, Adopted: tc.adopted, Labels: []string{key, "input/inet/EDGE/new"}}}
			p.EnableCounterCheckpoints(path)
			offset := p.filters["ae0.7"][0].Offset
			if len(offset) != 1 || offset[key] != tc.want {
				t.Fatalf("offsets = %v, want only %s=%d", offset, key, tc.want)
			}
		})
	}
}

type stalledLACP struct {
	pkgvpp.LACPClient
	modes    map[uint32]bool
	detached []uint32
}

func (s *stalledLACP) LACPState(context.Context) (map[uint32]string, error) {
	if s.modes[1] {
		return nil, errors.New("peer unavailable")
	}
	return map[uint32]string{1: "distributing", 2: "distributing"}, nil
}

func (s *stalledLACP) DetachLACP(_ context.Context, member uint32) error {
	s.detached = append(s.detached, member)
	delete(s.modes, member)
	return nil
}

func (s *stalledLACP) AttachLACP(_ context.Context, _ uint32, member uint32, passive bool) error {
	s.modes[member] = passive
	return nil
}

func TestRollingLACPLeavesSecondPathUpOnFailure(t *testing.T) {
	c := &stalledLACP{modes: map[uint32]bool{1: false, 2: false}}
	var undo []func(context.Context) error
	if err := rollLACP(t.Context(), c, 9, []uint32{1, 2}, true, &undo); err == nil {
		t.Fatal("expected failed negotiation")
	}
	p := NewVPPPlugin(nil, nil, testLogger())
	if err := p.executeRollback(t.Context(), undo); err != nil {
		t.Fatal(err)
	}
	for _, member := range c.detached {
		if member == 2 {
			t.Fatal("detached the surviving path")
		}
	}
	if len(c.modes) != 2 || c.modes[1] || c.modes[2] {
		t.Fatalf("active membership not restored: %v", c.modes)
	}
}
