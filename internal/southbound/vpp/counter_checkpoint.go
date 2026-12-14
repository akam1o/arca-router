package vpp

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"

	pkgvpp "github.com/akam1o/arca-router/pkg/vpp"
)

// A daemon restart can adopt a still-counting ACL. A VPP restart instead
// creates an empty ACL, possibly reusing the same numeric index.
type counterSample struct {
	Index  uint32 `json:"index"`
	Offset uint64 `json:"offset"`
	Total  uint64 `json:"total"`
}

type counterCheckpoint struct {
	PID   uint32                              `json:"pid"`
	Ports map[string]map[string]counterSample `json:"ports"`
}

// EnableCounterCheckpoints is called after the initial configuration is
// applied, before starting reconciliation. The file is local to this router.
func (p *VPPPlugin) EnableCounterCheckpoints(path string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.counterPath = path
	data, err := os.ReadFile(path)
	if err == nil {
		var saved counterCheckpoint
		if err = json.Unmarshal(data, &saved); err == nil {
			p.checkpoint = saved
			p.restoreCounters()
		}
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		p.log.Warn("cannot load ACL counter checkpoint", "error", err)
	}
}

func (p *VPPPlugin) restoreCounters() {
	for name, filters := range p.filters {
		for i, filter := range filters {
			for _, label := range filter.Labels {
				s, ok := p.checkpoint.Ports[name][label]
				if !ok || label == "" {
					continue
				}
				if filters[i].Offset == nil {
					filters[i].Offset = make(map[string]uint64)
				}
				count := s.Total
				if filter.Adopted && p.checkpoint.PID == p.vppPID && s.Index == filter.Index {
					count = s.Offset
				}
				filters[i].Offset[label] = count
			}
		}
	}
}

// Caller holds p.mu. Keep the last good sample if stats are unavailable
// or the dataplane changes while reading. Never fail a commit over telemetry.
func (p *VPPPlugin) checkpointCounters(ctx context.Context) {
	if p.counterPath == "" || (len(p.filters) == 0 && len(p.checkpoint.Ports) == 0) {
		return
	}
	next := counterCheckpoint{PID: p.vppPID, Ports: make(map[string]map[string]counterSample)}
	for name, filters := range p.filters {
		counts, err := p.client.(pkgvpp.FirewallClient).FilterCounters(filters)
		if err != nil {
			p.log.Warn("cannot sample ACL counters", "interface", name, "error", err)
			return
		}
		port := map[string]counterSample{}
		for _, f := range filters {
			for _, label := range f.Labels {
				if label != "" {
					port[label] = counterSample{Index: f.Index, Offset: f.Offset[label], Total: counts[label]}
				}
			}
		}
		next.Ports[name] = port
	}
	if reflect.DeepEqual(next, p.checkpoint) || p.checkProcess(ctx) != nil {
		return
	}
	if err := next.save(p.counterPath); err != nil {
		p.log.Warn("cannot save ACL counters", "error", err)
		return
	}
	p.checkpoint = next
}

func (s counterCheckpoint) save(path string) error {
	return saveCheckpoint(path, s)
}

func saveCheckpoint(path string, s any) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".arca-checkpoint-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	err = json.NewEncoder(f).Encode(s)
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
