//go:build linux && integration

package vpp

import (
	"context"
	"fmt"
	"net/netip"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/akam1o/arca-router/internal/model"
	"github.com/akam1o/arca-router/pkg/config"
	"github.com/akam1o/arca-router/pkg/frr"
	pkgvpp "github.com/akam1o/arca-router/pkg/vpp"
)

const routedTenant = "arca-vxlan-routed"

func (p *VPPPlugin) prepareIRB(t *testing.T, ns, dir string, nodes []string, index int, tap string, run func(string, ...string) string) string {
	ctx := context.Background()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	c := p.client
	table := pkgvpp.IPTable{ID: 20010, Name: "arca-lab"}
	if strings.Contains(run("vppctl", "show", "ip", "fib", "summary"), "ipv4-VRF:20010,") {
		t.Fatal("test table already exists")
	}
	must(c.AddIPTable(ctx, table))
	cleanup := func(fn func() error) {
		t.Cleanup(func() {
			if err := fn(); err != nil {
				t.Error(err)
			}
		})
	}
	cleanup(func() error { return c.DeleteIPTable(ctx, table) })
	table6 := pkgvpp.IPTable{ID: 20010, Name: "arca-lab6", IsIPv6: true}
	if strings.Contains(run("vppctl", "show", "ip6", "fib", "summary"), "ipv6-VRF:20010,") {
		t.Fatal("existing IPv6 table")
	}
	must(c.AddIPTable(ctx, table6))
	cleanup(func() error { return c.DeleteIPTable(ctx, table6) })
	// Each leaf has its own access bridge and subnet. The only common
	// transit segment for these TAPs is the routed VNI.
	bd := 11001 + index
	indices := map[string]uint32{"ge-0/0/0": p.ifaceIndex[os.Getenv("VPP_PORT")], "ge-0/0/1": p.ifaceIndex[tap]}
	port, tap := "ge-0/0/0", "ge-0/0/1"
	cfg := model.NewRouterConfig()
	cfg.Interfaces[port] = &model.InterfaceConfig{}
	cfg.Interfaces[tap] = &model.InterfaceConfig{}
	cfg.RoutingInstances = map[string]*model.RoutingInstance{"BLUE": {InstanceType: "vrf", RouteDistinguisher: "65000:20010"}}
	cfg.Protocols = &model.ProtocolsConfig{EVPN: &model.EVPNConfig{VNIs: map[int]*model.EVPNVNI{
		bd:    {VNI: bd, Type: "l2", BridgeDomain: "tenant", AccessInterface: tap, GatewayAddress: fmt.Sprintf("172.23.%d.1/24", index+1), RoutingInstance: "BLUE", SourceInterface: port, SourceAddress: nodes[index]},
		20010: {VNI: 20010, Type: "l3", RoutingInstance: "BLUE", SourceInterface: port, SourceAddress: nodes[index]},
	}}}
	cfg.Protocols.EVPN.VNIs[bd].GatewayAddressV6 = fmt.Sprintf("2001:db8:%d::1/64", index+1)
	if os.Getenv("ARCA_EVPN_TRUNK") == "1" {
		cfg.Protocols.EVPN.VNIs[bd].VLANID = 300
		cfg.Protocols.EVPN.VNIs[bd].InnerVLANID = 20
	}
	plans, err := p.evpnVXLANPlanMap(cfg, indices, true)
	must(err)
	must(p.addDynamicVNI(ctx, plans[bd], nil))
	cleanup(func() error {
		if v := p.evpnSync[bd]; v != nil {
			return p.removeDynamicVNI(ctx, v)
		}
		return nil
	})
	err = p.addDynamicVNI(ctx, plans[20010], nil)
	v := p.evpnSync[20010]
	if err == nil {
		v.irb.read = func(ctx context.Context, id int, local netip.Addr, vrf string, table uint32, dual bool) (frr.L3VNIState, error) {
			return frr.QueryL3VNI(id, local, vrf, table, func(cmd string) ([]byte, error) {
				return exec.CommandContext(ctx, "ip", "netns", "exec", ns, "vtysh", "--vty_socket", dir, "--config_dir", dir, "-d", "zebra", "-c", cmd).Output()
			}, dual)
		}
	}
	must(err)
	cleanup(func() error {
		p.mu.Lock()
		defer p.mu.Unlock()
		if v := p.evpnSync[20010]; v != nil {
			return p.removeDynamicVNI(ctx, v)
		}
		return nil
	})
	legacy := cfg.ToLegacyConfig()
	legacy.RoutingOptions = &config.RoutingOptions{AutonomousSystem: 65000, RouterID: controlIP(index)}
	fc, err := frr.GenerateFRRConfig(legacy)
	must(err)
	text, err := frr.GenerateVRFConfig(fc.VRFs)
	must(err)
	return text
}

func (p *VPPPlugin) testSymmetricIRB(t *testing.T, ns, dir string, nodes []string, index int, run func(string, ...string) string, barrier func(string)) {
	bd := 11001 + index
	p.mu.RLock()
	v := p.evpnSync[20010]
	addr := p.evpnSync[bd].access.address
	p.mu.RUnlock()
	host := func(i int) string { return fmt.Sprintf("172.23.%d.2", i+1) }
	run("ip", "-n", routedTenant, "addr", "add", host(index)+"/24", "dev", "lan0")
	run("ip", "-n", routedTenant, "link", "set", "lan0", "up")
	run("ip", "-n", routedTenant, "route", "add", "default", "via", addr.IP.String())
	host6 := func(i int) string { return fmt.Sprintf("2001:db8:%d::2", i+1) }
	gw6 := fmt.Sprintf("2001:db8:%d::1", index+1)
	run("ip", "-n", routedTenant, "-6", "addr", "add", host6(index)+"/64", "dev", "lan0", "nodad")
	run("ip", "-n", routedTenant, "-6", "route", "add", "default", "via", gw6)
	deadline := time.Now().Add(15 * time.Second)
	for {
		p.mu.RLock()
		ready := len(v.irb.neighbors) == 4 && (index != 0 || len(v.irb.routes[netip.MustParsePrefix("172.24.0.1/32")]) == 2)
		p.mu.RUnlock()
		if ready {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("Type 5 paths not installed")
		}
		time.Sleep(250 * time.Millisecond)
	}
	t.Log(run("vppctl", "show", "ip", "fib", "table", "20010"))
	if strings.Contains(run("vppctl", "show", "ip", "fib", "table", "0"), "172.23.") {
		t.Fatal("tenant prefix present in default FIB")
	}
	t.Log(run("vppctl", "show", "l2fib", "bd_id", "20010"))
	// Resolve each access adjacency before measuring the routed path.
	if data, err := exec.Command("ip", "netns", "exec", routedTenant, "ping", "-c", "2", "-W", "1", addr.IP.String()).CombinedOutput(); err != nil {
		t.Log(run("vppctl", "show", "bridge-domain", fmt.Sprint(bd), "detail"), run("vppctl", "show", "l2fib", "bd_id", fmt.Sprint(bd)), run("vppctl", "show", "interface"), run("vppctl", "show", "errors"), run("vppctl", "show", "ip", "neighbors"), run("ip", "-n", routedTenant, "neigh"))
		t.Fatal(string(data))
	}
	t.Log(run("vppctl", "show", "ip6", "fib", "table", "20010"))
	t.Log(run("ip", "netns", "exec", routedTenant, "ping", "-6", "-c", "2", "-W", "1", gw6))
	barrier("ROUTED")
	for i := range nodes {
		if i == index {
			continue
		}
		data, err := exec.Command("ip", "netns", "exec", routedTenant, "ping", "-M", "do", "-s", "1422", "-c", "3", "-i", "0.2", "-W", "1", host(i)).CombinedOutput()
		out := string(data)
		if err != nil {
			t.Log(run("vppctl", "show", "interface"), run("vppctl", "show", "errors"), run("vppctl", "show", "ip", "neighbors"))
		}
		t.Log(out)
		if !strings.Contains(out, "3 packets transmitted, 3 received") || strings.Count(out, "ttl=62") != 3 {
			t.Fatal("expected two routed hops")
		}
		data, err = exec.Command("ip", "netns", "exec", routedTenant, "ping", "-6", "-M", "do", "-s", "1402", "-c", "3", "-i", "0.2", "-W", "1", host6(i)).CombinedOutput()
		t.Log(string(data))
		if err != nil || strings.Count(string(data), "ttl=62") != 3 {
			t.Fatal("IPv6 forwarding failed")
		}
	}
	barrier("IRBOK")
	// Discard the worker caches, then exercise persisted-startup adoption
	// against live VPP and Linux state before withdrawing any route.
	if err := p.recoverLabIRB(t.Context(), bd); err != nil {
		t.Fatal(err)
	}
	barrier("ADOPTED5")
	change := func(command string) {
		if index == 2 {
			run("ip", "netns", "exec", ns, "vtysh", "--vty_socket", dir, "--config_dir", dir, "-d", "bgpd",
				"-c", "configure terminal", "-c", "router bgp 65000 vrf BLUE", "-c", "address-family ipv4 unicast", "-c", command+"network 172.23.3.0/24", "-c", command+"network 172.24.0.1/32", "-c", "exit-address-family", "-c", "address-family ipv6 unicast", "-c", command+"network 2001:db8:3::/64")
		}
	}
	check := func(present bool) {
		if index == 2 {
			return
		}
		limit := time.Now().Add(20 * time.Second)
		for {
			fib := run("vppctl", "show", "ip", "fib", "table", "20010")
			fib6 := run("vppctl", "show", "ip6", "fib", "table", "20010")
			ecmp := true
			if index == 0 {
				_, shared, _ := strings.Cut(fib, "172.24.0.1/32")
				shared, _, _ = strings.Cut(shared, "224.0.0.0/4")
				ecmp = strings.Contains(shared, "via "+nodes[1]+" ") && strings.Contains(shared, "via "+nodes[2]+" ") == present
			}
			if ecmp && strings.Contains(fib6, "2001:db8:3::/64") == present && strings.Contains(fib, "172.23.3.0/24") == present && strings.Contains(fib, fmt.Sprintf("172.23.%d.0/24", 2-index)) {
				break
			}
			if time.Now().After(limit) {
				t.Fatal(fib, fib6)
			}
			time.Sleep(300 * time.Millisecond)
		}
	}
	cycles := 1
	if raw := os.Getenv("ARCA_IRB_CYCLES"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 1000 {
			t.Fatalf("invalid IRB cycle count %q", raw)
		}
		cycles = n
	}
	for cycle := range cycles {
		start := time.Now()
		change("no ")
		check(false)
		barrier(fmt.Sprintf("WITHDRAW5-%d", cycle))
		withdraw := time.Since(start)
		start = time.Now()
		change("")
		check(true)
		barrier(fmt.Sprintf("RESTORE5-%d", cycle))
		restore := time.Since(start)
		if index != 2 {
			for _, target := range []string{host(2), host6(2)} {
				out := run("ip", "netns", "exec", routedTenant, "ping", "-c", "2", "-i", "0.2", "-W", "1", target)
				if strings.Count(out, "ttl=62") != 2 {
					t.Fatalf("cycle %d restored path to %s: %s", cycle, target, out)
				}
			}
		}
		t.Logf("Type 5 cycle %d withdraw_ms=%d restore_ms=%d", cycle+1, withdraw.Milliseconds(), restore.Milliseconds())
		barrier(fmt.Sprintf("REJOIN5-%d", cycle))
	}
	// Drain imported paths before removing the Linux L3 bridge.
	run("ip", "netns", "exec", ns, "vtysh", "--vty_socket", dir, "--config_dir", dir, "-d", "bgpd", "-c", "configure terminal", "-c", "router bgp 65000 vrf BLUE", "-c", "address-family l2vpn evpn", "-c", "no advertise ipv4 unicast", "-c", "no advertise ipv6 unicast")
	limit := time.Now().Add(20 * time.Second)
	for {
		p.mu.RLock()
		empty := len(p.evpnSync[20010].irb.routes) == 0
		p.mu.RUnlock()
		if empty {
			break
		}
		if time.Now().After(limit) {
			t.Fatal("IRB routes not drained")
		}
		time.Sleep(250 * time.Millisecond)
	}
	barrier("DRAIN5")
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, id := range []int{bd, 20010} {
		if err := p.removeDynamicVNI(t.Context(), p.evpnSync[id]); err != nil {
			t.Fatal(err)
		}
	}
}

func (p *VPPPlugin) recoverLabIRB(ctx context.Context, bd int) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	next := NewVPPPlugin(p.client, nil, nil)
	next.SetEVPNStartupRecovery(true)
	next.evpnCommand = p.evpnCommand
	for _, id := range []int{bd, 20010} {
		old := p.evpnSync[id]
		if err := next.addDynamicVNI(ctx, old.plan, nil); err != nil {
			return fmt.Errorf("resume %d: %w", id, err)
		}
		got := next.evpnSync[id]
		if !got.resumed || got.access.bvi != old.access.bvi || got.subif != old.subif {
			return fmt.Errorf("failed to resume VNI %d", id)
		}
		if old.irb != nil {
			if got.irb.index != old.irb.index || len(got.irb.routes) != len(old.irb.routes) || len(got.irb.neighbors) != 4 {
				return fmt.Errorf("incomplete IRB recovery: %+v", got.irb)
			}
			got.irb.read = old.irb.read
		}
	}
	for id, v := range next.evpnSync {
		p.evpnSync[id] = v
	}
	return nil
}
