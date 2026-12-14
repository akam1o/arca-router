package vpp

import (
	"context"
	"fmt"
	"net/netip"
	"slices"
	"strconv"

	"github.com/akam1o/arca-router/internal/model"
	"github.com/akam1o/arca-router/pkg/config"
	pkgvpp "github.com/akam1o/arca-router/pkg/vpp"
)

func segmentConfig(c *model.RouterConfig) *config.SegmentRoutingConfig {
	if c == nil || c.Protocols == nil || c.Protocols.SegmentRouting == nil {
		return &config.SegmentRoutingConfig{}
	}
	return c.Protocols.SegmentRouting
}

func segmentPolicy(p config.SegmentPolicy) (pkgvpp.SegmentPolicy, error) {
	var policy pkgvpp.SegmentPolicy
	if p.Source != "" {
		var err error
		if policy.BindingSID, err = netip.ParseAddr(p.BindingSID); err != nil {
			return policy, err
		}
		if policy.Source, err = netip.ParseAddr(p.Source); err != nil {
			return policy, err
		}
		for _, value := range p.Segments {
			a, err := netip.ParseAddr(value)
			if err != nil {
				return policy, err
			}
			policy.SIDs = append(policy.SIDs, a)
		}
		return policy, nil
	}
	label, err := strconv.ParseUint(p.BindingSID, 10, 20)
	if err != nil {
		return policy, err
	}
	policy.BindingLabel = uint32(label)
	for _, value := range p.Segments {
		n, err := strconv.ParseUint(value, 10, 20)
		if err != nil {
			return policy, err
		}
		policy.Labels = append(policy.Labels, uint32(n))
	}
	return policy, nil
}

type segmentOp struct {
	name string
	set  func(context.Context, bool) error
}

// Apply only the delta, in dependency order for adds and reverse order for
// deletes. A changed binding needs its unchanged steering detached as well.
func (p *VPPPlugin) changeSegments(ctx context.Context, cfg, peer *model.RouterConfig, add bool, undo *[]func(context.Context) error) error {
	client, ok := p.client.(pkgvpp.SegmentClient)
	if !ok {
		return fmt.Errorf("VPP segment routing unavailable")
	}
	s, other := segmentConfig(cfg), segmentConfig(peer)
	var ops []segmentOp
	for _, l := range s.Labels {
		if slices.Contains(other.Labels, l) {
			continue
		}
		label := pkgvpp.SegmentLabel{Label: l.Label, OutLabel: l.OutLabel}
		if l.Interface != "" {
			label.Interface = p.ifaceIndex[l.Interface]
			nh, err := netip.ParseAddr(l.NextHop)
			if label.Interface == 0 || err != nil {
				return fmt.Errorf("invalid segment adjacency %s via %s", l.Interface, l.NextHop)
			}
			label.NextHop = nh
		}
		ops = append(ops, segmentOp{fmt.Sprintf("label %d", l.Label), func(ctx context.Context, enable bool) error {
			return client.SetSegmentLabel(ctx, label, enable)
		}})
	}
	for _, sid := range s.LocalSIDs {
		if slices.Contains(other.LocalSIDs, sid) {
			continue
		}
		addr, err := netip.ParseAddr(sid.Address)
		if err != nil {
			return err
		}
		ops = append(ops, segmentOp{"SID " + sid.Address, func(ctx context.Context, enable bool) error {
			return client.SetLocalSID(ctx, addr, sid.Behavior, enable)
		}})
	}
	policies := map[string]pkgvpp.SegmentPolicy{}
	changed := map[string]bool{}
	for _, policy := range s.Policies {
		binding, err := segmentPolicy(policy)
		if err != nil {
			return err
		}
		policies[policy.Name] = binding
		if slices.ContainsFunc(other.Policies, func(q config.SegmentPolicy) bool {
			return q.Name == policy.Name && q.BindingSID == policy.BindingSID && q.Source == policy.Source && slices.Equal(q.Segments, policy.Segments)
		}) {
			continue
		}
		changed[policy.Name] = true
		ops = append(ops, segmentOp{"policy " + policy.Name, func(ctx context.Context, enable bool) error {
			return client.SetSegmentPolicy(ctx, binding, enable)
		}})
	}
	for _, r := range s.Steering {
		if !changed[r.Policy] && slices.Contains(other.Steering, r) {
			continue
		}
		binding, found := policies[r.Policy]
		if !found {
			return fmt.Errorf("unknown segment policy %s", r.Policy)
		}
		dst, err := netip.ParsePrefix(r.Prefix)
		if err != nil {
			return err
		}
		ops = append(ops, segmentOp{"steering " + r.Prefix, func(ctx context.Context, enable bool) error {
			return client.SetSteering(ctx, dst, binding, enable)
		}})
	}
	if !add {
		slices.Reverse(ops)
	}
	for _, op := range ops {
		if err := op.set(ctx, add); err != nil {
			return fmt.Errorf("segment routing %s: %w", op.name, err)
		}
		*undo = append(*undo, func(ctx context.Context) error { return op.set(ctx, !add) })
	}
	return nil
}
