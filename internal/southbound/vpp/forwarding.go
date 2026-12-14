package vpp

import (
	"context"
	"fmt"
	"net/netip"
	"slices"

	"github.com/akam1o/arca-router/pkg/config"
	pkgvpp "github.com/akam1o/arca-router/pkg/vpp"
)

// LookupForwarding maps live egress indexes back to configured port names.
func (p *VPPPlugin) LookupForwarding(ctx context.Context, table uint32, dst netip.Addr) (pkgvpp.ForwardingRoute, error) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if err := p.checkProcess(ctx); err != nil {
		return pkgvpp.ForwardingRoute{}, err
	}
	reader, ok := p.client.(pkgvpp.ForwardingReader)
	if !ok {
		return pkgvpp.ForwardingRoute{}, fmt.Errorf("VPP forwarding lookup unavailable")
	}
	route, err := reader.LookupForwarding(ctx, table, dst)
	if err != nil {
		return route, err
	}
	for i, path := range route.Paths {
		if path.Interface == "" {
			continue
		}
		if name := p.findJunosName(path.Index); name != "" {
			route.Paths[i].Interface = name
		}
	}
	return route, nil
}

func (p *VPPPlugin) ForwardingFlowTerms(ingress string) []config.FilterTerm {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if ingress == "" || p.flow.binding.input != ingress {
		return nil
	}
	return slices.Clone(p.flow.terms)
}
