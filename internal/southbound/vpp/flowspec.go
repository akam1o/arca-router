package vpp

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/akam1o/arca-router/internal/engine"
	"github.com/akam1o/arca-router/internal/model"
	"github.com/akam1o/arca-router/pkg/config"
	"github.com/akam1o/arca-router/pkg/frr"
	pkgvpp "github.com/akam1o/arca-router/pkg/vpp"
)

type flowBinding struct{ peer, input string }
type flowState struct {
	binding      flowBinding
	terms        []config.FilterTerm
	rates        []config.FlowRate
	recoverRates bool
}

func flowBindingFor(c *model.RouterConfig) flowBinding {
	if c == nil || c.Protocols == nil || c.Protocols.BGP == nil {
		return flowBinding{}
	}
	b := c.Protocols.BGP
	return flowBinding{b.FlowPeer, b.FlowInput}
}

func (s flowState) overlay(c *model.RouterConfig, name string, f *pkgvpp.Filters) {
	if name == s.binding.input && s.binding == flowBindingFor(c) && f[0][0].Name != "" {
		f[0][0].Flow = s.terms
	}
}

// Read outside the commit lock, then recheck the trusted feed and VPP PID
// before replacing the input ACL. Read failures retain the last good set.
func (p *VPPPlugin) syncFlowSpec(ctx context.Context, eng *engine.Engine, read func(context.Context, string) (frr.FlowSpec, error)) error {
	p.mu.RLock()
	old := p.flow
	p.mu.RUnlock()
	if old.binding.peer == "" {
		return nil
	}
	probe, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	snapshot, err := read(probe, old.binding.peer)
	if err != nil || (!old.recoverRates && slices.Equal(snapshot.Discards, old.terms) && slices.Equal(snapshot.Rates, old.rates)) {
		return err
	}
	return eng.WithRunningConfig(func(c *model.RouterConfig) error {
		p.mu.Lock()
		defer p.mu.Unlock()
		if flowBindingFor(c) != old.binding || p.flow.binding != old.binding {
			return nil
		}
		if err := p.checkProcess(ctx); err != nil {
			return err
		}
		next := flowState{binding: old.binding, terms: snapshot.Discards, rates: snapshot.Rates}
		var undo []func(context.Context) error
		cfg := expandUnits(c)
		diff := &engine.ConfigDiff{OldConfig: cfg, NewConfig: cfg}
		if err := p.updateFilterSet(ctx, diff, &undo, false, filterSnapshots{}, next); err != nil {
			return errors.Join(err, p.executeRollback(ctx, undo))
		}
		if err := p.changeFlowRates(ctx, next, &undo); err != nil {
			restore, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer cancel()
			return errors.Join(err, p.executeRollback(restore, undo))
		}
		p.flow = next
		p.log.Info("Updated IPv4 FlowSpec", "interface", old.binding.input, "discards", len(next.terms), "policers", len(next.rates))
		return nil
	})
}

func (p *VPPPlugin) changeFlowRates(ctx context.Context, next flowState, undo *[]func(context.Context) error) error {
	if !p.flow.recoverRates && slices.Equal(p.flow.rates, next.rates) {
		return nil
	}
	client, ok := p.client.(pkgvpp.FlowPolicerClient)
	if !ok {
		return errors.New("VPP FlowSpec policing unavailable")
	}
	revert, err := client.SetFlowRates(ctx, p.ifaceIndex[p.flow.binding.input], next.rates)
	if revert != nil {
		*undo = append(*undo, revert)
	}
	return err
}
