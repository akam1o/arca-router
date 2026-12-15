package vpp

import (
	"context"
	"fmt"
	"net/netip"
	"slices"

	"github.com/akam1o/arca-router/pkg/config"
	pkgvpp "github.com/akam1o/arca-router/pkg/vpp"
)

func (p *VPPPlugin) LookupPrefix(ctx context.Context, dst netip.Addr, cover netip.Prefix) (netip.Prefix, error) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	reader, ok := p.client.(interface {
		LookupPrefix(context.Context, netip.Addr, netip.Prefix) (netip.Prefix, error)
	})
	if !ok {
		return netip.Prefix{}, fmt.Errorf("VPP prefix lookup unavailable")
	}
	return reader.LookupPrefix(ctx, dst, cover)
}

func (p *VPPPlugin) RouteNetlinkSocket(ctx context.Context) (pkgvpp.RouteSocket, error) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	reader, ok := p.client.(pkgvpp.RouteSocketReader)
	if !ok {
		return pkgvpp.RouteSocket{}, fmt.Errorf("VPP route socket unavailable")
	}
	return reader.RouteNetlinkSocket(ctx)
}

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
	p.mapForwardingPorts(route.Paths)
	return route, nil
}

func (p *VPPPlugin) LookupSegmentLabel(ctx context.Context, label uint32) ([]pkgvpp.ForwardingPath, error) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if err := p.checkProcess(ctx); err != nil {
		return nil, err
	}
	reader, ok := p.client.(pkgvpp.ForwardingReader)
	if !ok {
		return nil, fmt.Errorf("VPP forwarding lookup unavailable")
	}
	paths, err := reader.LookupSegmentLabel(ctx, label)
	if err != nil {
		return nil, err
	}
	p.mapForwardingPorts(paths)
	return paths, nil
}

func (p *VPPPlugin) mapForwardingPorts(paths []pkgvpp.ForwardingPath) {
	for i, path := range paths {
		if path.Interface == "" {
			continue
		}
		if name := p.findJunosName(path.Index); name != "" {
			paths[i].Interface = name
		}
	}
}

func (p *VPPPlugin) ForwardingFlowTerms(ingress string) []config.FilterTerm {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if ingress == "" || p.flow.binding.input != ingress {
		return nil
	}
	return slices.Clone(p.flow.terms)
}
