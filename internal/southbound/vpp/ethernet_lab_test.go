//go:build linux && integration

package vpp

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/akam1o/arca-router/internal/engine"
	"github.com/akam1o/arca-router/internal/model"
	"github.com/akam1o/arca-router/pkg/config"
	"github.com/akam1o/arca-router/pkg/device"
	pkgvpp "github.com/akam1o/arca-router/pkg/vpp"
)

// Run only inside scripts/irb-lab.py's private network and mount namespaces.
func TestEthernetLab(t *testing.T) {
	if os.Getenv("ARCA_ETHERNET_LAB") != "1" {
		t.Skip("requires isolated Ethernet lab")
	}
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	run := func(cmd string) string {
		t.Helper()
		args := strings.Fields(cmd)
		out, err := exec.CommandContext(ctx, args[0], args[1:]...).CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v %s", cmd, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("ip link add bond0 type bond mode 802.3ad lacp_rate fast miimon 100")
	taps := map[string]string{}
	var egressTap string
	for i := 0; i < 3; i++ {
		host := fmt.Sprintf("ethlab%d", i)
		tap := run("vppctl create tap host-if-name " + host)
		taps[tap] = fmt.Sprintf("ge-0/0/%d", i)
		if i == 2 {
			egressTap = tap
		}
		run("vppctl set interface state " + tap + " up")
		if i < 2 {
			run("ip link set " + host + " down")
			run("ip link set " + host + " master bond0")
		}
	}
	for _, cmd := range []string{
		"ip link set bond0 up",
		"ip link add link bond0 name blue type vlan id 20",
		"ip link set blue up",
		"ip addr add 192.0.2.2/24 dev blue",
		"ip -6 addr add 2001:db8:1::2/64 dev blue nodad",
		"ip route add 198.51.100.0/24 via 192.0.2.1",
		"ip -6 route add 2001:db8:2::/64 via 2001:db8:1::1",
		"ip netns add destination",
		"ip link set ethlab2 netns destination",
		"ip -n destination link set ethlab2 up",
		"ip -n destination addr add 198.51.100.2/24 dev ethlab2",
		"ip -n destination -6 addr add 2001:db8:2::2/64 dev ethlab2 nodad",
		"ip -n destination route add default via 198.51.100.1",
		"ip -n destination -6 route add default via 2001:db8:2::1",
	} {
		run(cmd)
	}
	c := pkgvpp.NewGovppClientWithOptions(pkgvpp.GovppClientOptions{SocketPath: "/run/vpp/api.sock", StatsSocketPath: "/run/vpp/stats.sock"})
	p := NewVPPPlugin(c, nil, testLogger())
	must(p.Init(ctx))
	t.Cleanup(func() {
		if err := p.Close(); err != nil {
			t.Error(err)
		}
	})
	old := model.NewRouterConfig()
	ports, err := c.ListInterfaces(ctx)
	must(err)
	for _, port := range ports {
		if name := taps[port.Name]; name != "" {
			p.ifaceIndex[name] = port.SwIfIndex
			old.Interfaces[name] = &model.InterfaceConfig{}
		}
	}
	cfg, err := config.NewParser(strings.NewReader(`
set interfaces ge-0/0/0 ether-options 802.3ad ae0
set interfaces ge-0/0/1 ether-options 802.3ad ae0
set interfaces ae0 aggregated-ether-options lacp active
set interfaces ae0 unit 7 vlan-id 20
set interfaces ae0 unit 7 family inet address 192.0.2.1/24
set interfaces ae0 unit 7 family inet6 address 2001:db8:1::1/64
set interfaces ae0 unit 7 family inet filter input EDGE
set interfaces ae0 unit 7 family inet6 filter input EDGE
set interfaces ge-0/0/2 unit 0 family inet address 198.51.100.1/24
set interfaces ge-0/0/2 unit 0 family inet6 address 2001:db8:2::1/64
set firewall family inet filter EDGE term probe from protocol icmp
set firewall family inet filter EDGE term probe from destination-address 198.51.100.2/32
set firewall family inet filter EDGE term probe then accept
set firewall family inet filter EDGE term rest then accept
set firewall family inet6 filter EDGE term probe from protocol icmp6
set firewall family inet6 filter EDGE term probe from destination-address 2001:db8:2::2/128
set firewall family inet6 filter EDGE term probe then accept
set firewall family inet6 filter EDGE term rest then accept
`)).Parse()
	must(err)
	must(cfg.Validate())
	active := model.FromLegacyConfig(cfg)
	must(active.Validate())
	must(p.ApplyChanges(ctx, engine.ComputeDiff(old, active)))
	wait := func(n int) {
		t.Helper()
		end := time.Now().Add(14 * time.Second)
		for {
			state, err := c.(pkgvpp.LACPClient).LACPState(ctx)
			must(err)
			got := 0
			for _, s := range state {
				if s == "distributing" {
					got++
				}
			}
			if got == n {
				return
			}
			if time.Now().After(end) {
				t.Fatalf("want %d distributing: %v %s %s", n, state, run("vppctl show lacp"), run("cat /proc/net/bonding/bond0"))
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
	wait(2)
	// Recreating a unit or changing its table invalidates ARP and ND.
	resolve := func() {
		for _, dst := range []string{"198.51.100.2", "2001:db8:2::2"} {
			run("ping -c 4 -i 0.5 -W 1 " + dst)
		}
	}
	resolve()
	checkProbes := func(permit bool, phase string) {
		t.Helper()
		want, status := "3 packets transmitted, 3 received, 0% packet loss,", 0
		if !permit {
			want, status = "3 packets transmitted, 0 received, 100% packet loss,", 1
		}
		for _, dst := range []string{"198.51.100.2", "2001:db8:2::2"} {
			cmd := exec.CommandContext(ctx, "ping", "-c", "3", "-i", "0.2", "-W", "1", dst)
			out, err := cmd.CombinedOutput()
			if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != status || !bytes.Contains(out, []byte("\n"+want)) {
				t.Fatalf("permit=%v: %v %s %s %s", permit, err, out, run("vppctl show interface addr"), run("vppctl show errors"))
			}
			if phase != "" {
				t.Logf("%s output probe %s %s: %s", egressTap, phase, dst, strings.TrimSuffix(want, ","))
			}
		}
	}
	probe := func(permit bool) { t.Helper(); checkProbes(permit, "") }
	probe(true)
	// Start both streams before taking down the Linux member. Count losses
	// through the transition separately from steady-state forwarding.
	var streams []*exec.Cmd
	var stats [2]bytes.Buffer
	for i, dst := range []string{"198.51.100.2", "2001:db8:2::2"} {
		cmd := exec.CommandContext(ctx, "ping", "-q", "-c", "140", "-i", "0.05", "-W", "1", dst)
		cmd.Stdout, cmd.Stderr = &stats[i], &stats[i]
		must(cmd.Start())
		streams = append(streams, cmd)
	}
	time.Sleep(time.Second)
	start := time.Now()
	run("ip link set ethlab0 down")
	wait(1)
	t.Logf("LACP 2->1 observed after %s (200 ms polling)", time.Since(start).Round(time.Millisecond))
	for i, cmd := range streams {
		must(cmd.Wait())
		if !strings.Contains(stats[i].String(), "140 packets transmitted") {
			t.Fatalf("incomplete stream: %s", stats[i].String())
		}
		t.Logf("during failure %s: %s", cmd.Args[len(cmd.Args)-1], stats[i].String())
	}
	probe(true)
	t.Log("dual-stack forwarding after member failure")
	readCounts := func() map[string]uint64 {
		state, err := p.CollectState(ctx)
		must(err)
		return state["ae0.7"].FilterPackets
	}
	initial := readCounts()
	blocked := active.Clone()
	for _, terms := range blocked.Firewall {
		terms[0].Action = "discard"
	}
	change := engine.ComputeDiff(active, blocked)
	must(p.ApplyChanges(ctx, change))
	probe(false)
	states, err := p.CollectState(ctx)
	must(err)
	counts := states["ae0.7"].FilterPackets
	t.Logf("members=%v counters=%v", states["ae0"].LACPMembers, counts)
	for _, family := range []string{"inet", "inet6"} {
		key := "input/" + family + "/EDGE/probe"
		if initial[key] == 0 || counts[key] != initial[key]+3 {
			t.Fatalf("missing discard hits: %v %s", counts, run("vppctl show acl-plugin acl"))
		}
	}
	must(p.RollbackChanges(ctx, change))
	probe(true)
	restored := readCounts()
	for _, family := range []string{"inet", "inet6"} {
		key := "input/" + family + "/EDGE/probe"
		if restored[key] != counts[key]+3 {
			t.Fatalf("counter discontinuity after rollback: %v -> %v", counts, restored)
		}
	}
	t.Log("dual-stack forwarding after filter rollback")
	run("ip link set ethlab0 up")
	wait(2)
	probe(true)
	// Rebuild the plugin's logical interface map as on daemon startup.
	fresh := NewVPPPlugin(c, nil, testLogger())
	for _, name := range taps {
		fresh.ifaceIndex[name] = p.ifaceIndex[name]
		fresh.hwConfig.Interfaces = append(fresh.hwConfig.Interfaces, device.PhysicalInterface{Name: name, Driver: "af_packet"})
	}
	startup := engine.ComputeDiff(nil, active)
	must(fresh.ValidateChanges(ctx, startup))
	must(fresh.ApplyChanges(ctx, startup))
	if fresh.ifaceIndex["ae0.7"] != p.ifaceIndex["ae0.7"] || fresh.filters["ae0.7"][0].Index != p.filters["ae0.7"][0].Index {
		t.Fatal("failed to adopt existing interfaces and ACL")
	}
	p = fresh
	probe(true)
	// Install a separately owned egress policy. A transaction which
	// first changes ae0.7 and then hits this conflict must undo ae0.7.
	egress := blocked.Clone()
	for _, family := range []string{"inet", "inet6"} {
		egress.Interfaces["ge-0/0/2"].Units[0].Family[family].Output = "EDGE"
	}
	target := p.ifaceIndex["ge-0/0/2"]
	fw := c.(pkgvpp.FirewallClient)
	other := portFilters(egress, "ge-0/0/2")
	for d := range other[1] {
		other[1][d].Terms = active.Firewall[[]string{"inet/EDGE", "inet6/EDGE"}[d]]
	}
	_, err = fw.SetFilters(ctx, target, "other", pkgvpp.Filters{}, other)
	must(err)
	conflict := engine.ComputeDiff(active, egress)
	if err := p.ApplyChanges(ctx, conflict); err == nil || !strings.Contains(err.Error(), "foreign ACL") {
		t.Fatalf("expected ACL ownership conflict: %v", err)
	}
	must(p.RollbackChanges(ctx, conflict))
	probe(true)
	// Fail after replacing the VLAN and changing membership. The original
	// ACL, addresses and members must be usable without a second commit.
	conflicting := egress.Clone()
	conflicting.Interfaces["ae0"].Units[7].VLANID = 21
	conflicting.Interfaces["ge-0/0/0"].Aggregate = ""
	failed := engine.ComputeDiff(active, conflicting)
	if err := p.ApplyChanges(ctx, failed); err == nil || !strings.Contains(err.Error(), "foreign ACL") || strings.Contains(err.Error(), "rollback failed") {
		t.Fatalf("expected clean rollback after retag: %v", err)
	}
	must(p.RollbackChanges(ctx, failed))
	wait(2)
	resolve()
	probe(true)
	_, err = fw.SetFilters(ctx, target, "other", other, pkgvpp.Filters{})
	must(err)
	output := active.Clone()
	for _, family := range []string{"inet", "inet6"} {
		key := family + "/OUT"
		output.Firewall[key] = blocked.Firewall[family+"/EDGE"]
		output.Interfaces["ge-0/0/2"].Units[0].Family[family].Output = "OUT"
	}
	outDiff := engine.ComputeDiff(active, output)
	checkOutput := func(enabled bool) {
		t.Helper()
		features := strings.ReplaceAll(run("vppctl show interface features "+egressTap), "\r\n", "\n")
		for _, family := range []string{"ip4", "ip6"} {
			arc := family + "-output:"
			node := "acl-plugin-out-" + family + "-fa"
			_, path, found := strings.Cut(features, "\n"+arc+"\n")
			path, _, _ = strings.Cut(path, "\n\n")
			if !found || slices.Contains(strings.Fields(path), node) != enabled {
				t.Fatalf("%s %s expected %s enabled=%v: %s", egressTap, arc, node, enabled, features)
			}
			t.Logf("%s %s %s enabled=%v", egressTap, arc, node, enabled)
		}
	}
	checkOutput(false)
	checkProbes(true, "baseline")
	must(p.ApplyChanges(ctx, outDiff))
	checkOutput(true)
	outputCounts := func() map[string]uint64 {
		t.Helper()
		state, err := p.CollectState(ctx)
		must(err)
		port := state["ge-0/0/2"]
		if port == nil {
			t.Fatal("missing egress port state")
		}
		return port.FilterPackets
	}
	beforeDrop := outputCounts()
	checkProbes(false, "blocked")
	afterDrop := outputCounts()
	for _, family := range []string{"inet", "inet6"} {
		key := "output/" + family + "/OUT/probe"
		before, found := beforeDrop[key]
		after, present := afterDrop[key]
		if !found || !present || after < before || after-before != 3 {
			t.Fatalf("%s: expected three egress discard hits, before=%v after=%v", key, beforeDrop, afterDrop)
		}
		t.Logf("%s %s discard hits: %d -> %d", egressTap, key, before, after)
	}
	must(p.RollbackChanges(ctx, outDiff))
	checkOutput(false)
	checkProbes(true, "restored")
	if counts := outputCounts(); len(counts) != 0 {
		t.Fatalf("unexpected egress counters after rollback: %v", counts)
	}
	t.Log("foreign ACL preserved, partial apply reversed, output filters rolled back")
	testTransportFilters(t, p, active, probe)
	// A Linux active partner also negotiates with a passive VPP bond.
	passive := active.Clone()
	passive.Interfaces["ae0"].LACPPassive = true
	mode := engine.ComputeDiff(active, passive)
	// Measure a planned mode change separately from a failed link.
	stream := exec.CommandContext(ctx, "ping", "-q", "-i", "0.05", "-W", "1", "198.51.100.2")
	var transition bytes.Buffer
	stream.Stdout, stream.Stderr = &transition, &transition
	must(stream.Start())
	time.Sleep(300 * time.Millisecond)
	must(p.ApplyChanges(ctx, mode))
	wait(2)
	must(stream.Process.Signal(os.Interrupt))
	must(stream.Wait())
	t.Logf("rolling active to passive: %s", transition.String())
	probe(true)
	one := passive.Clone()
	one.Interfaces["ge-0/0/0"].Aggregate = ""
	memberChange := engine.ComputeDiff(passive, one)
	run("ip link set ethlab0 down")
	must(p.ApplyChanges(ctx, memberChange))
	wait(1)
	probe(true)
	must(p.RollbackChanges(ctx, memberChange))
	run("ip link set ethlab0 up")
	wait(2)
	probe(true)
	must(p.ApplyChanges(ctx, engine.ComputeDiff(passive, active)))
	wait(2)
	probe(true)
	t.Log("passive LACP, live member removal, reattachment and active mode passed")

	blue := active.Clone()
	blue.RoutingInstances = map[string]*model.RoutingInstance{"BLUE": {InstanceType: "vrf", Interfaces: []string{"ae0.7"}}}
	must(blue.Validate())
	table, _, err := model.RoutingInstanceTableID("BLUE", blue.RoutingInstances["BLUE"])
	must(err)
	verifyTable := func(want uint32) {
		t.Helper()
		for _, v6 := range []bool{false, true} {
			got, err := c.GetInterfaceTable(ctx, p.ifaceIndex["ae0.7"], v6)
			must(err)
			if got != want {
				t.Fatalf("ae0.7 IPv6=%v table %d, want %d", v6, got, want)
			}
		}
	}
	must(p.ApplyChanges(ctx, engine.ComputeDiff(active, blue)))
	verifyTable(table)
	run("ping -c 3 -W 1 192.0.2.1")
	probe(false)
	retag := blue.Clone()
	retag.Interfaces["ae0"].Units[7].VLANID = 21
	tagChange := engine.ComputeDiff(blue, retag)
	// A busy target tag must fail before the old unit or its ACL is retired.
	oldIndex, oldACL := p.ifaceIndex["ae0.7"], p.filters["ae0.7"][0].Index
	vc := c.(routedClient)
	occupied, err := vc.CreateAccessVLAN(ctx, pkgvpp.AccessVLAN{Parent: p.ifaceIndex["ae0"], Outer: 21}, "other")
	must(err)
	if err := p.ApplyChanges(ctx, tagChange); err == nil || !strings.Contains(err.Error(), "stage ae0.7") {
		t.Fatalf("expected target VLAN collision: %v", err)
	}
	must(p.RollbackChanges(ctx, tagChange))
	if p.ifaceIndex["ae0.7"] != oldIndex || p.filters["ae0.7"][0].Index != oldACL {
		t.Fatal("target collision disturbed the running unit")
	}
	run("ping -I blue -c 3 -W 1 192.0.2.1")
	must(vc.DeleteAccessVLAN(ctx, occupied))
	must(p.ApplyChanges(ctx, tagChange))
	verifyTable(table)
	run("ip link add link bond0 name green type vlan id 21")
	run("ip link set green up")
	run("ip addr add 192.0.2.4/24 dev green")
	// Keep the reverse path on VLAN 21 while both peer VLANs share a
	// subnet. EL10 uses strict reverse-path validation by default.
	run("ip route add 192.0.2.1/32 dev green src 192.0.2.4")
	run("ping -I green -c 3 -W 1 192.0.2.1")
	run("ip link del green")
	must(p.RollbackChanges(ctx, tagChange))
	verifyTable(table)
	run("ping -I blue -c 3 -W 1 192.0.2.1")
	must(p.ApplyChanges(ctx, engine.ComputeDiff(blue, active)))
	verifyTable(0)
	resolve()
	probe(true)
	t.Log("VRF isolation, VLAN retag and rollback with dual-stack table binding passed")
	must(p.ApplyChanges(ctx, engine.ComputeDiff(active, old)))
	if strings.Contains(run("vppctl show interface"), "BondEthernet") || strings.Contains(run("vppctl show acl-plugin acl"), "arca:") {
		t.Fatal("managed resources leaked")
	}
	t.Log("rollback, member recovery and teardown passed")
}

func testTransportFilters(t *testing.T, p *VPPPlugin, active *model.RouterConfig, probe func(bool)) {
	t.Helper()
	ctx := t.Context()
	candidate := active.Clone()
	for _, family := range []string{"inet", "inet6"} {
		terms := []config.FilterTerm{}
		if family == "inet6" {
			terms = append(terms, config.FilterTerm{Name: "nd", Protocol: "icmp6", Action: "accept"})
		}
		candidate.Firewall[family+"/EDGE"] = append(terms,
			config.FilterTerm{Name: "tcp-ok", Protocol: "tcp", DestinationPort: "18443", Action: "accept"},
			config.FilterTerm{Name: "tcp-deny", Protocol: "tcp", Action: "discard"},
			config.FilterTerm{Name: "udp-ok", Protocol: "udp", SourcePort: "18500", DestinationPort: "18501", Action: "accept"})
	}
	diff := engine.ComputeDiff(active, candidate)
	if err := p.ApplyChanges(ctx, diff); err != nil {
		t.Fatal(err)
	}
	// Both TCP ports have listeners. A refused connection must not be
	// mistaken for a discard. A wrong UDP source only hits implicit deny.
	const server = `
import socket,sys,select
addr=sys.argv[1]
af=socket.AF_INET6 if ':' in addr else socket.AF_INET
ports=[]
for port in (18443,18444,18501):
    s=socket.socket(af,socket.SOCK_DGRAM if port==18501 else socket.SOCK_STREAM)
    s.bind((addr,port))
    if port!=18501: s.listen()
    ports.append(s)
print("ready",flush=True)
while True:
    for s in select.select(ports,[],[],8)[0]:
        if s is ports[2]:
            data,peer=s.recvfrom(32)
            s.sendto(data,peer)
        else:
            conn,_=s.accept()
            conn.sendall(b"ok")
            conn.close()
`
	const client = `
import socket,sys
addr=sys.argv[1]
af=socket.AF_INET6 if ':' in addr else socket.AF_INET
for port,source,allow in [(18443,0,True),(18444,0,False),(18501,18500,True),(18501,18502,False)]:
    with socket.socket(af,socket.SOCK_DGRAM if source else socket.SOCK_STREAM) as s:
        s.settimeout(.7)
        try:
            if source: s.bind(("",source))
            s.connect((addr,port))
            if source: s.send(b"ok")
            if s.recv(32)!=b"ok" or not allow: raise RuntimeError((addr,port,source))
        except socket.timeout:
            if allow: raise
`
	for _, dst := range []string{"198.51.100.2", "2001:db8:2::2"} {
		cmd := exec.CommandContext(ctx, "ip", "netns", "exec", "destination", "python3", "-c", server, dst)
		out, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		cmd.Stderr = os.Stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		if _, err := fmt.Fscanln(out, new(string)); err != nil {
			t.Fatal(err)
		}
		data, err := exec.CommandContext(ctx, "python3", "-c", client, dst).CombinedOutput()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		if err != nil {
			t.Fatalf("transport %s: %v %s", dst, err, data)
		}
	}
	states, err := p.CollectState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	counts := states["ae0.7"].FilterPackets
	for _, family := range []string{"inet", "inet6"} {
		for _, term := range []string{"tcp-ok", "tcp-deny", "udp-ok"} {
			if counts["input/"+family+"/EDGE/"+term] == 0 {
				t.Fatalf("missing match: %v", counts)
			}
		}
	}
	if err := p.RollbackChanges(ctx, diff); err != nil {
		t.Fatal(err)
	}
	probe(true)
	t.Logf("TCP ordering, UDP ports and implicit discard passed: %v", counts)
}
