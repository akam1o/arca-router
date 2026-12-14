package vpp

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/akam1o/arca-router/internal/engine"
	"github.com/akam1o/arca-router/internal/model"
	"github.com/akam1o/arca-router/pkg/config"
	pkgvpp "github.com/akam1o/arca-router/pkg/vpp"
)

// The lab supplies the ports and underlay. Only the SR delta is applied here.
func TestSegmentLab(t *testing.T) {
	node := os.Getenv("ARCA_SR_NODE")
	if node == "" {
		t.Skip("requires scripts/segment-lab.py")
	}
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	_, err := os.Stat("/run/arca-sr-private")
	check(err)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	client := pkgvpp.NewGovppClientWithOptions(pkgvpp.GovppClientOptions{SocketPath: "/run/vpp/api.sock"})
	p := NewVPPPlugin(client, nil, testLogger())
	check(p.Init(ctx))
	defer func() { check(p.Close()) }()
	p.EnableSegmentCheckpoints("/run/vpp/segments.json")
	text, port := "", ""
	switch node {
	case "A":
		port = "host-toC"
		text = `set interfaces ge-0/0/0 unit 0 family inet address 10.0.13.1/24
set interfaces ge-0/0/0 unit 0 family inet6 address 2001:db8:13::1/64
set protocols mpls interface ge-0/0/0
set protocols segment-routing locator 2001:db8:100::/48
set protocols segment-routing local-label 16003 interface ge-0/0/0 next-hop 10.0.13.2 out-label 16003
set protocols segment-routing policy BLUE binding-sid 24001 segment-list 16003 16004
set protocols segment-routing policy GREEN binding-sid 2001:db8:100::10 source 2001:db8:13::1 segment-list 2001:db8:300::1 2001:db8:400::1
set protocols segment-routing steering 10.0.46.130/32 policy BLUE
set protocols segment-routing steering 2001:db8:46::130/128 policy GREEN`
	case "C":
		port = "host-toD"
		text = `set interfaces ge-0/0/0 unit 0 family inet address 10.0.34.1/24
set protocols mpls interface ge-0/0/0
set protocols segment-routing local-label 16003 interface ge-0/0/0 next-hop 10.0.34.2 out-label pop
set protocols segment-routing locator 2001:db8:300::/48
set protocols segment-routing local-sid 2001:db8:300::1 behavior end`
	case "D":
		port = "host-toC"
		text = `set interfaces ge-0/0/0 unit 0 family inet address 10.0.34.2/24
set protocols mpls interface ge-0/0/0
set protocols segment-routing local-label 16004 lookup-inet
set protocols segment-routing locator 2001:db8:400::/48
set protocols segment-routing local-sid 2001:db8:400::1 behavior end.dt6`
	default:
		t.Fatal(node)
	}
	ifaces, err := client.ListInterfaces(ctx)
	check(err)
	for _, iface := range ifaces {
		if iface.Name == port {
			p.ifaceIndex["ge-0/0/0"] = iface.SwIfIndex
		}
	}
	cfg, err := config.NewParser(strings.NewReader(text)).Parse()
	check(err)
	check(cfg.Validate())
	after := model.FromLegacyConfig(cfg)
	check(after.Validate())
	before := after.Clone()
	before.Protocols.SegmentRouting = nil
	switch os.Getenv("ARCA_SR_OP") {
	case "delete":
		before, after = after, before
	case "resume":
		p.SetEVPNStartupRecovery(true)
	case "add":
	default:
		t.Fatal("unknown operation")
	}
	diff := engine.ComputeDiff(before, after)
	check(p.ValidateChanges(ctx, diff))
	if p.resumeEVPN && !p.resumeSegments(diff) {
		t.Fatal("failed to recognize existing SR state")
	}
	check(p.ApplyChanges(ctx, diff))
}
