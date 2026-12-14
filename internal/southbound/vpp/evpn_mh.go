package vpp

import (
	"context"
	"errors"
	"fmt"
	"maps"

	"github.com/akam1o/arca-router/pkg/frr"
	pkgvpp "github.com/akam1o/arca-router/pkg/vpp"
)

// syncSegment mirrors the actual CE attachment to zebra's private bond.
// Never enable flooding on a stale election or on a newly activated port
// before zebra has acknowledged it. LACP remains independent of DF state.
func (p *VPPPlugin) syncSegment(ctx context.Context, v *dynamicVNI, state frr.EVPNState, segment frr.LocalSegment, readErr error) error {
	lacp, ok := p.client.(pkgvpp.LACPClient)
	if !ok {
		return fmt.Errorf("missing LACP client for %s", v.plan.access)
	}
	status, err := lacp.LACPState(ctx)
	up := false
	for _, port := range p.bonds[v.plan.access] {
		if status[p.ifaceIndex[port]] == "distributing" {
			up = true
			break
		}
	}
	if err != nil {
		up = false
	}
	v.df = readErr == nil && up && segment.Up && segment.DF
	if !v.df {
		for _, t := range v.tunnels {
			if t.attached {
				err = errors.Join(err, p.client.(pkgvpp.MultihomingClient).SetEVPNFlood(ctx, t.index, false))
			}
		}
	}
	// A changing MAC snapshot is not a CE failure. Keep the local
	// advertisement intact on a read error unless LACP itself went down.
	if (!up && (readErr != nil || segment.Up)) || (up && readErr == nil && !segment.Up) {
		action := "down"
		if up && readErr == nil {
			action = "up"
		}
		err = errors.Join(err, p.runEVPN(ctx, "ip", "link", "set", fmt.Sprintf("ara%d", v.plan.vni), action))
	}
	if err != nil || readErr != nil {
		return errors.Join(err, readErr)
	}
	// A dedicated access VNI has no other local receivers. Exclude the
	// other PE on this ES from head-end replication (split horizon).
	state.Peers = maps.Clone(state.Peers)
	for _, peer := range segment.Peers {
		delete(state.Peers, peer)
	}
	if !up || !segment.Up || (v.plan.mode == "single-active" && !v.df) {
		return errors.Join(p.syncAliases(ctx, v, nil, nil, false), p.reconcileEVPN(ctx, v, frr.EVPNState{}), p.syncLocalMACs(ctx, v, nil, nil))
	}
	if len(segment.Peers) == 0 {
		state.Aliases = nil
	}
	return p.syncVNI(ctx, v, state)
}

// A remote VTEP can select either PE even when only one learned the MAC.
// Static access entries deliver that known unicast on the non-DF without
// feeding peer-only state back into LearnedMACs and originating a Type 2.
// Remove obsolete aliases before changing tunnel entries; add them after.
func (p *VPPPlugin) syncAliases(ctx context.Context, v *dynamicVNI, want, learned map[[6]byte]bool, add bool) error {
	if v.plan.mode != "all-active" {
		return nil
	}
	entries := v.aliases
	if add {
		entries = want
	}
	for mac := range entries {
		if want[mac] == v.aliases[mac] {
			continue
		}
		if learned[mac] {
			delete(v.aliases, mac)
			continue
		}
		if err := p.client.SetEVPNMAC(ctx, v.accessPort(), v.plan.bridgeID, mac, add, false); err != nil {
			return fmt.Errorf("update segment alias %x: %w", mac, err)
		}
		if add {
			if v.aliases == nil {
				v.aliases = make(map[[6]byte]bool)
			}
			v.aliases[mac] = true
		} else {
			delete(v.aliases, mac)
		}
	}
	return nil
}
