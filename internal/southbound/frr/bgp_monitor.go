package frr

import (
	"context"
	"maps"
	"net/netip"
	"strings"
	"time"

	pkgfrr "github.com/akam1o/arca-router/pkg/frr"
)

// BGPFamilyStatus covers configured unicast peers in the default VRF.
type BGPFamilyStatus struct {
	Configured  int
	Established int
	Received    uint64
	Available   bool
	LastSuccess time.Time
}

// BGPStatus is a bounded IPv4, IPv6 snapshot. No per-peer series are exported.
type BGPStatus [2]BGPFamilyStatus

type unicastPeers [2]map[netip.Addr]struct{}

func configuredUnicast(cfg *pkgfrr.Config) (peers unicastPeers) {
	if cfg == nil || cfg.BGP == nil {
		return peers
	}
	for _, n := range cfg.BGP.Neighbors {
		addr, err := netip.ParseAddr(n.IP)
		if err != nil {
			continue
		}
		// Match the unicast activation rules in generator_bgp.go.
		family := 0
		if n.IsIPv6 && cfg.BGP.IPv6Unicast {
			family = 1
		} else if n.IsIPv6 || !cfg.BGP.IPv4Unicast || n.VPNv4 || n.VPNv6 {
			continue
		}
		if peers[family] == nil {
			peers[family] = make(map[netip.Addr]struct{})
		}
		peers[family][addr] = struct{}{}
	}
	return peers
}

func sampleFamily(peers map[netip.Addr]struct{}, family pkgfrr.UnicastFamily, previous, now time.Time) BGPFamilyStatus {
	unavailable := BGPFamilyStatus{Configured: len(peers), LastSuccess: previous}
	if len(peers) == 0 || family.Peers == nil {
		return unavailable
	}
	s := BGPFamilyStatus{Configured: len(peers), Available: true, LastSuccess: now}
	for addr := range peers {
		peer, ok := family.Peers[addr]
		if !ok || strings.TrimSpace(peer.State) == "" {
			return unavailable
		}
		if strings.EqualFold(peer.State, "Established") {
			if peer.Received == nil {
				return unavailable
			}
			s.Established++
		}
		if peer.Received != nil {
			s.Received += uint64(*peer.Received)
		}
	}
	return s
}

// Called under mu on configuration apply and rollback.
func (p *FRRPlugin) resetBGPMonitor() {
	old := p.bgpPeers
	p.bgpPeers = configuredUnicast(p.currentFRRConfig)
	for i, peers := range p.bgpPeers {
		if !maps.Equal(old[i], peers) {
			p.bgpStatus[i] = BGPFamilyStatus{Configured: len(peers)}
		}
	}
}

func (p *FRRPlugin) BGPStatus() BGPStatus {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.bgpStatus
}

func (p *FRRPlugin) refreshBGP(ctx context.Context, read func(context.Context) ([2]pkgfrr.UnicastFamily, error)) {
	p.mu.Lock()
	cfg, peers, status := p.currentFRRConfig, p.bgpPeers, p.bgpStatus
	p.mu.Unlock()
	if len(peers[0])+len(peers[1]) == 0 {
		return
	}
	query, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	summary, err := read(query)
	if err != nil || query.Err() != nil {
		summary = [2]pkgfrr.UnicastFamily{}
	}
	now := time.Now()
	for i := range status {
		status[i] = sampleFamily(peers[i], summary[i], status[i].LastSuccess, now)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if ctx.Err() == nil && cfg == p.currentFRRConfig {
		p.bgpStatus = status
	}
}

// RunBGPMonitor runs for the lifetime of the Prometheus listener only.
func (p *FRRPlugin) RunBGPMonitor(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		p.refreshBGP(ctx, pkgfrr.ReadUnicastSummary)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
