package frr

import (
	"context"
	"errors"
	"testing"

	pkgfrr "github.com/akam1o/arca-router/pkg/frr"
)

func TestVRRPTransitionSamples(t *testing.T) {
	p := NewFRRPlugin(testLogger())
	p.healthCheck = func(context.Context) error { return nil }
	p.currentFRRConfig = &pkgfrr.Config{VRRP: &pkgfrr.VRRPConfig{Groups: []pkgfrr.VRRPGroup{
		{Interface: "eth0", ID: 10, VirtualAddress: "192.0.2.1"},
		{Interface: "eth1", ID: 11, VirtualAddress: "2001:db8::1"},
	}}}
	sample := func(v4, v6 string) VRRPOperationalStatus {
		p.statusReader = fakeVRRPStatusReader{status: &pkgfrr.VRRPStatus{Groups: []pkgfrr.VRRPRouterStatus{
			{Interface: "eth1", VRID: 11, IPv6State: v6, IPv4State: "Initialize"},
			{Interface: "eth0", VRID: 10, IPv4State: v4, IPv6State: "Initialize"},
		}}}
		p.refreshVRRPStatus(t.Context(), true)
		return p.VRRPOperationalStatus()
	}
	if first := sample("Backup", "Master"); first.Transitions != (VRRPTransitions{}) {
		t.Fatalf("counted initial state: %+v", first)
	}
	changed := sample("MASTER", "backup")
	want := VRRPTransitions{ToMaster: 1, ToBackup: 1, LastMaster: changed.LastRun, LastBackup: changed.LastRun}
	if changed.Transitions != want {
		t.Fatalf("unexpected simultaneous transitions: %+v", changed)
	}
	if err := p.HealthCheck(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := sample("Master", "Backup").Transitions; got != want {
		t.Fatalf("double counted a stable sample: %+v", got)
	}
	sample("Initialize", "Backup")
	if got := sample("Backup", "Backup").Transitions; got != want {
		t.Fatalf("counted a transition through an inactive state: %+v", got)
	}
	p.statusReader = fakeVRRPStatusReader{err: errors.New("unavailable")}
	p.refreshVRRPStatus(t.Context(), true)
	if got := sample("Master", "Master").Transitions; got != want {
		t.Fatalf("counted a transition across a failed read: %+v", got)
	}
	p.statusReader = fakeVRRPStatusReader{status: &pkgfrr.VRRPStatus{Groups: []pkgfrr.VRRPRouterStatus{
		{Interface: "eth0", VRID: 10, IPv4State: "Backup"},
		{Interface: "eth1", VRID: 11, IPv6State: "Master"},
	}}}
	if err := p.HealthCheck(t.Context()); err != nil {
		t.Fatal(err)
	}
	health := p.VRRPOperationalStatus()
	want.ToBackup++
	want.LastBackup = health.LastRun
	if health.Transitions != want {
		t.Fatalf("health check lost a transition: %+v", health)
	}
	// Simulate a fresh baseline from apply or rollback.
	p.mu.Lock()
	p.publishVRRPLocked(changed, true)
	p.mu.Unlock()
	if got := sample("Master", "Backup").Transitions; got != want {
		t.Fatalf("configuration reset changed totals: %+v", got)
	}
}
