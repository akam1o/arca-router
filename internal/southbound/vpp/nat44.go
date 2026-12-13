package vpp

import (
	"context"
	"errors"
	"time"

	"github.com/akam1o/arca-router/internal/engine"
	"github.com/akam1o/arca-router/pkg/config"
	pkgvpp "github.com/akam1o/arca-router/pkg/vpp"
)

func (p *VPPPlugin) applyNAT44(ctx context.Context, diff *engine.ConfigDiff, undo *[]func(context.Context) error) error {
	client, ok := p.client.(pkgvpp.NAT44Client)
	if !ok {
		return errors.New("VPP NAT44 unavailable")
	}
	var pair [2]*pkgvpp.NAT44Binding
	for i, n := range []*config.NAT44{diff.OldConfig.NAT44, diff.NewConfig.NAT44} {
		if n == nil {
			continue
		}
		b := &pkgvpp.NAT44Binding{Inside: p.ifaceIndex[n.Inside], Outside: p.ifaceIndex[n.Outside], Pool: n.Pool, Sessions: n.Sessions, UDPTimeout: n.UDPTimeout}
		if b.Inside == 0 || b.Outside == 0 || b.Inside == b.Outside {
			return errors.New("missing or duplicate NAT44 interfaces")
		}
		if b.Sessions == 0 {
			b.Sessions = 4096
		}
		if b.UDPTimeout == 0 {
			b.UDPTimeout = 300
		}
		pair[i] = b
	}
	changed, err := client.ChangeNAT44(ctx, pair[0], pair[1], p.resumeEVPN)
	if changed {
		*undo = append(*undo, func(ctx context.Context) error {
			_, err := client.ChangeNAT44(ctx, pair[1], pair[0], false)
			return err
		})
	}
	return err
}

func (p *VPPPlugin) NAT44State(ctx context.Context, detail bool) (pkgvpp.NAT44State, error) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := p.checkProcess(ctx); err != nil {
		return pkgvpp.NAT44State{}, err
	}
	c, ok := p.client.(pkgvpp.NAT44Client)
	if !ok {
		return pkgvpp.NAT44State{}, errors.New("VPP NAT44 unavailable")
	}
	return c.NAT44State(ctx, detail)
}
