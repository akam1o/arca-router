package frr

import (
	"context"
	"errors"
	"net/netip"
	"testing"
	"testing/synctest"
	"time"

	pkgfrr "github.com/akam1o/arca-router/pkg/frr"
)

func TestBGPMonitorSummaries(t *testing.T) {
	p := NewFRRPlugin(testLogger())
	var summary [2]pkgfrr.UnicastFamily
	calls := 0
	read := func(context.Context) ([2]pkgfrr.UnicastFamily, error) {
		calls++
		return summary, nil
	}
	p.refreshBGP(t.Context(), read)
	if calls != 0 {
		t.Fatal("queried FRR without peers")
	}
	p.currentFRRConfig = &pkgfrr.Config{BGP: &pkgfrr.BGPConfig{
		IPv4Unicast: true, IPv6Unicast: true,
		Neighbors: []pkgfrr.BGPNeighbor{
			{IP: "192.0.2.1"}, {IP: "192.0.2.2"}, {IP: "192.0.2.3", VPNv4: true},
			{IP: "2001:db8::1", IsIPv6: true},
		},
	}}
	p.resetBGPMonitor()
	received := uint32(25000)
	up := pkgfrr.UnicastPeer{State: "Established", Received: &received}
	a, b := netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr("192.0.2.2")
	v6 := netip.MustParseAddr("2001:db8::1")
	summary[0].Peers = map[netip.Addr]pkgfrr.UnicastPeer{a: up, b: up, netip.MustParseAddr("192.0.2.3"): up}
	summary[1].Peers = map[netip.Addr]pkgfrr.UnicastPeer{v6: {State: "Idle"}}
	p.refreshBGP(t.Context(), read)
	first := p.BGPStatus()
	if calls != 1 || first[0].Configured != 2 || first[0].Established != 2 || !first[0].Available ||
		first[0].Received != 50000 || first[0].LastSuccess.IsZero() ||
		first[1].Configured != 1 || first[1].Established != 0 || !first[1].Available {
		t.Fatalf("unexpected summary: %+v", first)
	}
	delete(summary[0].Peers, b)
	summary[1].Peers[v6] = up
	p.refreshBGP(t.Context(), read)
	second := p.BGPStatus()
	if second[0].Available || second[0].LastSuccess != first[0].LastSuccess || !second[1].Available ||
		second[1].Established != 1 || second[1].Received != 25000 {
		t.Fatalf("partial summary: %+v", second)
	}
	summary[0].Peers[b] = pkgfrr.UnicastPeer{State: "Established"}
	p.refreshBGP(t.Context(), read)
	if p.BGPStatus()[0].Available {
		t.Fatal("missing pfxRcd counted as a withdrawal")
	}
	last := p.BGPStatus()
	p.refreshBGP(t.Context(), func(context.Context) ([2]pkgfrr.UnicastFamily, error) {
		return summary, errors.New("bgpd unavailable")
	})
	for i, got := range p.BGPStatus() {
		if got.Available || got.LastSuccess != last[i].LastSuccess || got.Configured != last[i].Configured {
			t.Fatalf("lost last successful observation: %+v", got)
		}
	}
	received = 0
	summary[0].Peers[b] = up
	p.refreshBGP(t.Context(), read)
	if got := p.BGPStatus()[0]; !got.Available || got.Received != 0 || got.Established != 2 {
		t.Fatalf("failed to observe withdrawal: %+v", got)
	}
}

func TestBGPMonitorExpiryAndReconfiguration(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := NewFRRPlugin(testLogger())
		p.currentFRRConfig = &pkgfrr.Config{BGP: &pkgfrr.BGPConfig{
			IPv4Unicast: true, Neighbors: []pkgfrr.BGPNeighbor{{IP: "192.0.2.1"}},
		}}
		p.resetBGPMonitor()
		var summary [2]pkgfrr.UnicastFamily
		summary[0].Peers = map[netip.Addr]pkgfrr.UnicastPeer{netip.MustParseAddr("192.0.2.1"): {State: "Active"}}
		start := time.Now()
		p.refreshBGP(t.Context(), func(ctx context.Context) ([2]pkgfrr.UnicastFamily, error) {
			<-ctx.Done()
			return summary, nil
		})
		if time.Since(start) != 2*time.Second || p.BGPStatus()[0].Available {
			t.Fatal("expired sample was accepted or not bounded")
		}
		p.refreshBGP(t.Context(), func(context.Context) ([2]pkgfrr.UnicastFamily, error) {
			p.mu.Lock()
			defer p.mu.Unlock()
			p.currentFRRConfig = nil
			p.resetBGPMonitor()
			return summary, nil
		})
		if got := p.BGPStatus(); got != (BGPStatus{}) {
			t.Fatalf("published obsolete summary: %+v", got)
		}
	})
}
