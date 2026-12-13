package vpp

import (
	"context"
	"errors"
	"time"

	"github.com/akam1o/arca-router/internal/engine"
	"github.com/akam1o/arca-router/pkg/config"
	pkgvpp "github.com/akam1o/arca-router/pkg/vpp"
)

func (p *VPPPlugin) applyNAT64(ctx context.Context, diff *engine.ConfigDiff, undo *[]func(context.Context) error) error {
	client, ok := p.client.(pkgvpp.NAT64Client)
	if !ok {
		return errors.New("VPP NAT64 unavailable")
	}
	var pair [2]*pkgvpp.NAT64Binding
	for i, n := range []*config.NAT64{diff.OldConfig.NAT64, diff.NewConfig.NAT64} {
		if n == nil {
			continue
		}
		b := &pkgvpp.NAT64Binding{Inside: p.ifaceIndex[n.Inside], Outside: p.ifaceIndex[n.Outside], Pool: n.Pool, UDPTimeout: n.UDPTimeout}
		if b.Inside == 0 || b.Outside == 0 || b.Inside == b.Outside {
			return errors.New("missing or duplicate NAT64 interfaces")
		}
		if b.UDPTimeout == 0 {
			b.UDPTimeout = 300
		}
		pair[i] = b
	}
	changed, err := client.ChangeNAT64(ctx, pair[0], pair[1], p.resumeEVPN)
	if changed {
		*undo = append(*undo, func(ctx context.Context) error {
			_, err := client.ChangeNAT64(ctx, pair[1], pair[0], false)
			return err
		})
	}
	return err
}

func (p *VPPPlugin) NAT64State(ctx context.Context, detail bool) (pkgvpp.NAT64State, error) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := p.checkProcess(ctx); err != nil {
		return pkgvpp.NAT64State{}, err
	}
	c, ok := p.client.(pkgvpp.NAT64Client)
	if !ok {
		return pkgvpp.NAT64State{}, errors.New("VPP NAT64 unavailable")
	}
	return c.NAT64State(ctx, detail)
}
