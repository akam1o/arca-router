package vpp

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"path/filepath"
	"slices"
	"testing"

	"github.com/akam1o/arca-router/pkg/frr"
	pkgvpp "github.com/akam1o/arca-router/pkg/vpp"
)

type vpnRecorder struct {
	*pkgvpp.MockClient
	ops     []string
	failAdd bool
}

func (r *vpnRecorder) SetVPNLabel(_ context.Context, label, table uint32, ipv6, add bool) error {
	if add && r.failAdd {
		return errors.New("label programming failed")
	}
	r.ops = append(r.ops, fmt.Sprintf("%d:%d:%t:%t", label, table, ipv6, add))
	return nil
}

func (r *vpnRecorder) SetVPNv6Route(_ context.Context, route pkgvpp.VPNv6Route, add bool) error {
	r.ops = append(r.ops, fmt.Sprintf("path:%d:%t", route.Table, add))
	return nil
}

func TestVPNWithdrawBeforeReuseAndRetry(t *testing.T) {
	c := &vpnRecorder{MockClient: pkgvpp.NewMockClient()}
	p := NewVPPPlugin(c, nil, nil)
	p.vpn = vpnFIB{labels: map[uint32]frr.VPNLabel{80: {Table: 100}}}
	want := vpnFIB{
		labels: map[uint32]frr.VPNLabel{80: {Table: 101, IPv6: true}},
		paths:  map[pkgvpp.VPNv6Route]bool{{Table: 101}: true},
	}
	c.failAdd = true
	if err := p.vpn.reconcile(t.Context(), c, want); err == nil || len(p.vpn.labels) != 0 {
		t.Fatal("expected an empty FIB after failed reassignment", err, p.vpn)
	}
	c.failAdd = false
	for range 2 {
		if err := p.vpn.reconcile(t.Context(), c, want); err != nil {
			t.Fatal(err)
		}
	}
	if !slices.Equal(c.ops, []string{"80:100:false:false", "80:101:true:true", "path:101:true"}) {
		t.Fatal(c.ops)
	}
	var undo []func(context.Context) error
	if err := p.drainVPN(t.Context(), &undo); err != nil || len(p.vpn.labels)+len(p.vpn.paths) != 0 {
		t.Fatal("drain", err, p.vpn)
	}
	if err := p.executeRollback(t.Context(), undo); err != nil || !maps.Equal(p.vpn.labels, want.labels) || !maps.Equal(p.vpn.paths, want.paths) {
		t.Fatal("rollback", err, p.vpn)
	}
}

func TestVPNCheckpointWithdrawAfterRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "vpn.json")
	c := &vpnRecorder{MockClient: pkgvpp.NewMockClient()}
	p := NewVPPPlugin(c, nil, nil)
	p.vppPID = 123
	if err := p.EnableVPNCheckpoints(path); err != nil {
		t.Fatal(err)
	}
	p.vpn = vpnFIB{
		labels: map[uint32]frr.VPNLabel{81: {Table: 100, IPv6: true}},
		paths: map[pkgvpp.VPNv6Route]bool{{
			Table: 100, Interface: 1, NextHop: netip.MustParseAddr("10.0.12.2"),
			Prefix: netip.MustParsePrefix("2001:db8:3::/64"), Transport: 17, Service: 81,
		}: true},
	}
	if err := p.checkpointVPN(); err != nil {
		t.Fatal(err)
	}
	for _, pid := range []uint32{124, 123} {
		restarted := NewVPPPlugin(c, nil, nil)
		restarted.vppPID = pid
		if err := restarted.EnableVPNCheckpoints(path); err != nil {
			t.Fatal(err)
		}
		if err := restarted.vpn.reconcile(t.Context(), c, vpnFIB{}); err != nil {
			t.Fatal(err)
		}
		if pid == 124 && len(c.ops) != 0 {
			t.Fatal("replayed stale handles on replacement VPP", c.ops)
		}
	}
	if !slices.Equal(c.ops, []string{"path:100:false", "81:100:true:false"}) {
		t.Fatal(c.ops)
	}
}
