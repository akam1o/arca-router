//go:build linux && integration

package vpp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/akam1o/arca-router/internal/engine"
	"github.com/akam1o/arca-router/internal/model"
	"github.com/akam1o/arca-router/pkg/frr"
	pkgvpp "github.com/akam1o/arca-router/pkg/vpp"
)

// TestVXLANLab runs on each VPP host. The controller synchronizes
// both ends via stdin. EOF or a lost controller must also tear down the lab.
func TestVXLANLab(t *testing.T) {
	if os.Getenv("ARCA_VXLAN_LAB") != "1" {
		t.Skip("requires scripts/vxlan-lab.py and dedicated VPP lab hosts")
	}
	const ns = "arca-vxlan-lab"
	const vni = 10010
	local := netip.MustParseAddr(os.Getenv("LOCAL_VTEP"))
	nodes := strings.Split(os.Getenv("LAB_VTEPS"), ",")
	index := slices.Index(nodes, local.String())
	if index < 0 || len(nodes) < 2 || len(nodes) > 3 {
		t.Fatal("expected two or three VTEPs including this host")
	}
	hubPeer := 0
	if index == 0 {
		hubPeer = 1
	}
	remote := netip.MustParseAddr(nodes[hubPeer])
	if !local.Is4() || !remote.Is4() || local == remote {
		t.Fatal("expected distinct IPv4 VTEPs")
	}
	run := func(name string, args ...string) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
		if err != nil {
			t.Fatalf("%s %v: %v: %s", name, args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	vpp := func(args ...string) string { return run("vppctl", args...) }
	checkEmpty := func() {
		t.Helper()
		if got := vpp("show", "vxlan", "tunnel"); got != "No vxlan tunnels configured..." {
			t.Fatalf("expected no VXLAN tunnels: %s", got)
		}
		if got := vpp("show", "bridge-domain"); got != "no bridge-domains in use" {
			t.Fatalf("expected no bridge domains: %s", got)
		}
	}
	checkEmpty()
	t.Cleanup(checkEmpty)

	ctx := context.Background()
	client := pkgvpp.NewGovppClient()
	p := NewVPPPlugin(client, nil, nil)
	if err := p.Init(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := p.Close(); err != nil {
			t.Error(err)
		}
	})
	run("ip", "netns", "add", ns)
	t.Cleanup(func() { run("ip", "netns", "del", ns) })
	// VPP on SELinux hosts may not open a named netns. Let iproute2
	// move the host end after VPP has created the TAP.
	createTap := func(namespace string) string {
		t.Helper()
		name := fmt.Sprintf("arl%x", os.Getpid())
		if _, err := net.InterfaceByName(name); err == nil {
			t.Fatalf("temporary interface %s already exists", name)
		}
		tap := vpp("create", "tap", "host-if-name", name, "host-mtu-size", "1450")
		if !strings.HasPrefix(tap, "tap") || strings.ContainsAny(tap, " \n:") {
			t.Fatalf("create tap: %s", tap)
		}
		t.Cleanup(func() { vpp("delete", "tap", tap) })
		run("ip", "link", "set", name, "netns", namespace)
		run("ip", "-n", namespace, "link", "set", name, "down")
		run("ip", "-n", namespace, "link", "set", name, "name", "lan0")
		return tap
	}
	var access string
	var routedTap string
	trunk := os.Getenv("ARCA_EVPN_TRUNK") == "1" && os.Getenv("ARCA_EVPN_IRB") == "1"
	if os.Getenv("ARCA_EVPN_LAB") == "1" {
		run("ip", "netns", "add", tenant)
		t.Cleanup(func() { run("ip", "netns", "del", tenant) })
		access = createTap(tenant)
		if os.Getenv("ARCA_EVPN_IRB") == "1" {
			run("ip", "netns", "add", routedTenant)
			t.Cleanup(func() { run("ip", "netns", "del", routedTenant) })
			if trunk {
				routedTap = access
				run("ip", "-n", tenant, "link", "set", "lan0", "name", "trunk0")
				run("ip", "-n", tenant, "link", "set", "trunk0", "up")
				run("ip", "-n", tenant, "link", "add", "link", "trunk0", "name", "lan0", "type", "vlan", "id", "20")
				run("ip", "-n", tenant, "link", "add", "link", "trunk0", "name", "svc", "type", "vlan", "protocol", "802.1ad", "id", "300")
				run("ip", "-n", tenant, "link", "set", "svc", "up")
				run("ip", "-n", tenant, "link", "add", "link", "svc", "name", "customer", "type", "vlan", "id", "20")
				run("ip", "-n", tenant, "link", "set", "customer", "netns", routedTenant)
				run("ip", "-n", routedTenant, "link", "set", "customer", "name", "lan0")
			} else {
				routedTap = createTap(routedTenant)
				vpp("set", "interface", "state", routedTap, "up")
			}
		}
		run("ip", "-n", tenant, "link", "set", "lan0", "address", tenantMAC(index))
		vpp("set", "interface", "state", access, "up")
		p.evpnCommand = func(ctx context.Context, name string, args ...string) ([]byte, error) {
			out, err := exec.CommandContext(ctx, "ip", append([]string{"netns", "exec", ns, name}, args...)...).CombinedOutput()
			if err != nil {
				return nil, fmt.Errorf("%s %v: %w: %s", name, args, err, out)
			}
			return out, nil
		}
	}
	// Resolve the existing VPP port, but never add it to the diff.
	port := os.Getenv("VPP_PORT")
	ifaces, err := client.ListInterfaces(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, iface := range ifaces {
		if (iface.Name == port || iface.Name == access || iface.Name == routedTap) && iface.AdminUp {
			p.ifaceIndex[iface.Name] = iface.SwIfIndex
		}
	}
	if _, ok := p.ifaceIndex[port]; !ok {
		t.Fatalf("VPP port %q missing or down", port)
	}
	if !strings.Contains(vpp("show", "interface", "address", port), "L3 "+local.String()+"/") {
		t.Fatalf("%s is not configured on %s", local, port)
	}
	old := model.NewRouterConfig()
	old.Interfaces[port] = &model.InterfaceConfig{}
	if access != "" {
		old.Interfaces[access] = &model.InterfaceConfig{}
	}
	cfg := old.Clone()
	cfg.Protocols = &model.ProtocolsConfig{EVPN: &model.EVPNConfig{VNIs: map[int]*model.EVPNVNI{
		vni: {VNI: vni, Type: "l2", BridgeDomain: ns, SourceInterface: port,
			SourceAddress: local.String(), RemoteVTEP: remote.String()},
	}}}
	if os.Getenv("ARCA_EVPN_LAB") == "1" {
		cfg.Protocols.EVPN.VNIs[10020] = &model.EVPNVNI{
			VNI: 10020, Type: "l2", BridgeDomain: "br20", SourceInterface: port, SourceAddress: local.String(), AccessInterface: access,
		}
		if trunk {
			cfg.Protocols.EVPN.VNIs[10020].VLANID = 20
		}
	}
	diff := engine.ComputeDiff(old, cfg)
	if err := p.ValidateChanges(ctx, diff); err != nil {
		t.Fatal(err)
	}
	if err := p.ApplyChanges(ctx, diff); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := p.ApplyChanges(ctx, engine.ComputeDiff(cfg, old)); err != nil {
			t.Error(err)
		}
	})
	t.Log(vpp("show", "vxlan", "tunnel"))
	// VNI 10010 is a loop-free star. VNI 10020 is a full mesh created by EVPN.
	if index == 0 && len(nodes) == 3 {
		req := pkgvpp.VXLANRequest{VNI: vni, SourceAddress: local.AsSlice(), DestinationAddress: netip.MustParseAddr(nodes[2]).AsSlice()}
		extra, err := client.CreateVXLAN(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := client.DeleteVXLAN(ctx, req); err != nil {
				t.Error(err)
			}
		})
		if err := client.SetInterfaceL2Bridge(ctx, extra.SwIfIndex, vni, true); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := client.SetInterfaceL2Bridge(ctx, extra.SwIfIndex, vni, false); err != nil {
				t.Error(err)
			}
		})
		if err := client.SetInterfaceUp(ctx, extra.SwIfIndex); err != nil {
			t.Fatal(err)
		}
	}

	// The only interface in the host namespace besides lo is the test TAP.
	tap := createTap(ns)
	vpp("set", "interface", "state", tap, "up")
	vpp("set", "interface", "l2", "bridge", tap, "10010")
	t.Cleanup(func() { vpp("set", "interface", "l3", tap) })
	host, peer := controlIP(index), controlIP(hubPeer)
	run("ip", "-n", ns, "addr", "add", host+"/29", "dev", "lan0")
	run("ip", "-n", ns, "link", "set", "lan0", "up")
	t.Log(vpp("show", "bridge-domain", "10010", "detail"))

	commands := make(chan string)
	go func() {
		defer close(commands)
		in := bufio.NewScanner(os.Stdin)
		for in.Scan() {
			commands <- in.Text()
		}
	}()
	barrier := func(stage string) {
		t.Helper()
		fmt.Println(stage)
		select {
		case cmd := <-commands:
			if cmd != stage {
				t.Fatalf("controller disconnected or aborted at %s", stage)
			}
		case <-time.After(45 * time.Second):
			t.Fatalf("controller timed out at %s", stage)
		}
	}
	barrier("READY")
	for _, size := range []string{"56", "1422"} {
		out := run("ip", "netns", "exec", ns, "ping", "-M", "do", "-c", "3", "-i", "0.2", "-W", "1", "-s", size, peer)
		t.Log(out)
		if !strings.Contains(out, "3 packets transmitted, 3 received") {
			t.Fatal("overlay packet loss")
		}
	}
	fib := vpp("show", "l2fib", "bd_id", "10010")
	t.Log(fib)
	if !strings.Contains(fib, "vxlan_tunnel") || !strings.Contains(fib, tap) {
		t.Fatal("missing access or tunnel MAC in VPP L2 FIB")
	}
	if os.Getenv("ARCA_EVPN_LAB") == "1" {
		p.testEVPNControlPlane(t, ns, nodes, index, access, routedTap, run, barrier)
		barrier("ISOLATED")
		if index == 0 {
			// Recreate just the dynamic VNI while the control transport and
			// FRR sessions remain live. The worker must discard stale reads.
			static := cfg.Clone()
			delete(static.Protocols.EVPN.VNIs, 10020)
			if err := p.ApplyChanges(ctx, engine.ComputeDiff(cfg, static)); err != nil {
				t.Fatal(err)
			}
			links := run("ip", "-n", ns, "-br", "link")
			if strings.Contains(links, "arb10020") || strings.Contains(links, "ara10020") || strings.Contains(links, "arv10020") {
				t.Fatalf("orphaned Linux EVPN interfaces: %s", links)
			}
			vpp("set", "interface", "state", access, "up")
			if err := p.ApplyChanges(ctx, engine.ComputeDiff(static, cfg)); err != nil {
				t.Fatal(err)
			}
		}
		deadline := time.Now().Add(20 * time.Second)
		for strings.Count(vpp("show", "vxlan", "tunnel"), "vni 10020 ") != len(nodes)-1 {
			if time.Now().After(deadline) {
				t.Fatal("dynamic tunnels did not recover")
			}
			time.Sleep(250 * time.Millisecond)
		}
		barrier("REJOINED")
		out := run("ip", "netns", "exec", tenant, "ping", "-M", "do", "-s", "1422", "-c", "3", "-i", "0.2", "-W", "1", tenantIP(hubPeer))
		t.Log(out)
		if !strings.Contains(out, "3 packets transmitted, 3 received") {
			t.Fatal("packet loss after VNI re-creation")
		}
		if index != 0 {
			for !strings.Contains(vpp("show", "l2fib", "bd_id", "10020"), tenantMAC(0)) {
				if time.Now().After(deadline) {
					t.Fatal("remote MAC did not return after VNI re-creation")
				}
				time.Sleep(250 * time.Millisecond)
			}
		}
	}
	barrier("VERIFIED")
}

const tenant = "arca-vxlan-tenant"

func controlIP(i int) string { return fmt.Sprintf("192.0.2.%d", i+1) }
func tenantIP(i int) string  { return fmt.Sprintf("198.51.100.%d", i+1) }
func tenantMAC(i int) string { return fmt.Sprintf("02:00:00:00:20:%02x", i+1) }

// Use the isolated TAP link as a transport for two disposable FRR instances.
// A second TAP pair carries tenant traffic over dynamically learned VTEPs.
func (p *VPPPlugin) testEVPNControlPlane(t *testing.T, ns string, nodes []string, index int, access, routedTap string, run func(string, ...string) string, barrier func(string)) {
	t.Helper()
	dir, err := os.MkdirTemp("/run/frr", "arca-lab-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})
	space := filepath.Base(dir)
	var neighbors []frr.BGPNeighbor
	var peers []int
	for i := range nodes {
		if i != index {
			peers = append(peers, i)
			neighbors = append(neighbors, frr.BGPNeighbor{IP: controlIP(i), RemoteAS: 65000})
		}
	}
	bgp, err := frr.GenerateBGPConfig(&frr.BGPConfig{
		ASN: 65000, RouterID: controlIP(index),
		Neighbors: neighbors,
		EVPN: &frr.EVPNConfig{FreezeDuplicates: true, VNIs: []frr.EVPNVNI{
			{VNI: 10020, Type: "l2", BridgeDomain: "br20"},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	ip := func(args ...string) {
		run("ip", append([]string{"-n", ns}, args...)...)
	}
	ip("link", "set", "lo", "up")
	ip("addr", "add", nodes[index]+"/32", "dev", "lo")
	for _, i := range peers {
		ip("route", "add", nodes[i]+"/32", "via", controlIP(i))
	}
	zebra := ""
	if os.Getenv("ARCA_EVPN_IRB") == "1" {
		ip("link", "add", "BLUE", "type", "vrf", "table", "20010")
		ip("link", "set", "BLUE", "up")
		vrf := p.prepareIRB(t, ns, dir, nodes, index, routedTap, run)
		ip("link", "add", "probe5", "type", "dummy")
		ip("link", "set", "probe5", "master", "BLUE", "up")
		if index != 0 {
			ip("addr", "add", "172.24.0.1/32", "dev", "probe5")
		}
		zebra, vrf, _ = strings.Cut(vrf, "router bgp")
		bgp += "!\nrouter bgp" + vrf + fmt.Sprintf("router bgp 65000 vrf BLUE\n bgp router-id %s\n", controlIP(index))
		bgp += " address-family ipv4 unicast\n  maximum-paths ibgp 2\n"
		if index != 0 {
			bgp += "  network 172.24.0.1/32\n"
		}
		bgp += " exit-address-family\n"
	}
	bin := "/usr/lib/frr"
	if _, err := os.Stat(filepath.Join(bin, "zebra")); os.IsNotExist(err) {
		bin = "/usr/libexec/frr"
	}
	_, mgmtErr := os.Stat(filepath.Join(bin, "mgmtd"))
	mgmt := zebra != "" && mgmtErr == nil
	if mgmt {
		zebra = ""
	}
	for name, content := range map[string]string{
		"bgpd.conf": bgp, "zebra.conf": zebra, "vtysh.conf": "", "frr.conf": "",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	run("chown", "frr:frr", dir)
	startDaemon := func(daemon string) func() {
		conf := filepath.Join(dir, daemon+".conf")
		cmd := exec.Command("ip", "netns", "exec", ns, filepath.Join(bin, daemon),
			"-N", space, "-f", conf, "-P", "0", "--log", "stdout")
		if daemon == "mgmtd" {
			cmd = exec.Command("ip", "netns", "exec", ns, filepath.Join(bin, daemon), "-N", space, "-P", "0", "--log", "stdout")
		}
		// Without mgmtd, FRR 10 logs repeated state notifications. Keep
		// diagnostics out of the SSH barrier protocol and show only on error.
		log, err := os.CreateTemp("", "arca-"+daemon+"-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			defer os.Remove(log.Name())
			defer log.Close()
			if t.Failed() {
				buf := make([]byte, 2048)
				n, _ := log.ReadAt(buf, 0)
				t.Logf("%s: %s", daemon, buf[:n])
			}
		})
		cmd.Stdout, cmd.Stderr = log, log
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		stop := func() {
			if cmd.ProcessState != nil {
				return
			}
			_ = cmd.Process.Signal(os.Interrupt)
			timer := time.AfterFunc(3*time.Second, func() { _ = cmd.Process.Kill() })
			defer timer.Stop()
			_ = cmd.Wait()
		}
		t.Cleanup(stop)
		deadline := time.Now().Add(5 * time.Second)
		for {
			// A stopped daemon may leave its old socket behind.
			conn, err := net.DialTimeout("unix", filepath.Join(dir, daemon+".vty"), 200*time.Millisecond)
			if err == nil {
				conn.Close()
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("no %s socket in %s", daemon, dir)
			}
			time.Sleep(100 * time.Millisecond)
		}
		return stop
	}
	if mgmt {
		startDaemon("mgmtd")
	}
	startDaemon("zebra")
	if mgmt {
		t.Log(run("ip", "netns", "exec", ns, "vtysh", "--vty_socket", dir, "--config_dir", dir,
			"-c", "configure terminal", "-c", "vrf BLUE", "-c", "vni 20010", "-c", "exit-vrf", "-c", "end"))
	}
	stopBGP := startDaemon("bgpd")
	show := func(command string) string {
		return run("ip", "netns", "exec", ns, "vtysh", "--vty_socket", dir, "--config_dir", dir, "-c", command)
	}
	await := func(command, want string, present bool) {
		t.Helper()
		deadline := time.Now().Add(20 * time.Second)
		for {
			out := show(command)
			if strings.Contains(out, want) == present {
				t.Log(out)
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s: want %q present=%t, got %s", command, want, present, out)
			}
			time.Sleep(500 * time.Millisecond)
		}
	}
	const routes = "show bgp l2vpn evpn route"
	if os.Getenv("ARCA_EVPN_IRB") == "1" {
		t.Log(show("show evpn vni 20010 json"))
		for _, i := range peers {
			await(routes, fmt.Sprintf("[5]:[0]:[24]:[172.23.%d.0]", i+1), true)
		}
		t.Log(show("show evpn rmac vni 20010 json"))
		t.Log(show("show ipv6 route vrf BLUE json"))
		t.Log(show("show ip route vrf BLUE json"))
		barrier("TYPE5")
	}
	awaitVPP := func(query func() string, match func(string) bool) {
		t.Helper()
		deadline := time.Now().Add(12 * time.Second)
		for {
			out := query()
			if match(out) {
				t.Log(out)
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("VPP did not converge: %s", out)
			}
			time.Sleep(250 * time.Millisecond)
		}
	}
	tunnels := func() string { return run("vppctl", "show", "vxlan", "tunnel") }
	l2fib := func() string { return run("vppctl", "show", "l2fib", "bd_id", "10020") }
	imet := func(i int) string { return "[3]:[0]:[32]:[" + nodes[i] + "]" }
	for _, i := range peers {
		await(routes, imet(i), true)
		await("show evpn vni 10020", nodes[i], true)
	}
	reads := make(chan bool)
	p.startReconciliation(t.Context(), nil, func(ctx context.Context, vni int, src netip.Addr) (frr.EVPNState, error) {
		state, err := frr.QueryEVPNState(vni, src, func(command string) ([]byte, error) {
			return exec.CommandContext(ctx, "ip", "netns", "exec", ns, "vtysh",
				"--vty_socket", dir, "--config_dir", dir, "-d", "zebra", "-c", command).Output()
		})
		select {
		case reads <- err == nil:
		default:
		}
		return state, err
	})
	t.Cleanup(p.stopReconciliation)
	awaitVPP(tunnels, func(out string) bool { return strings.Count(out, "vni 10020 ") == len(peers) })
	barrier("IMET")
	if routedTap != "" && access == routedTap {
		// Deliberately reuse customer VLAN 20. Only the exact TPID/VID
		// stacks may reach either VNI, including during MAC learning.
		run("ip", "netns", "exec", tenant, "python3", "-c", `
import socket, sys
s=socket.socket(socket.AF_PACKET,socket.SOCK_RAW)
s.bind(("trunk0",0))
for i,tags in enumerate(["","81000015","88a8012c81000015","88a8012d81000014","8100012c81000014","81000014","88a8012c81000014"]):
    src=bytes.fromhex("0200ee99")+bytes([int(sys.argv[1]),i])
    s.send(b"\xff"*6+src+bytes.fromhex(tags+"88b5")+bytes(48))
`, fmt.Sprint(index))
		prefix := fmt.Sprintf("02:00:ee:99:%02x:", index)
		qinq := func() string { return run("vppctl", "show", "l2fib", "bd_id", fmt.Sprint(11001+index)) }
		awaitVPP(l2fib, func(out string) bool { return strings.Contains(out, prefix+"05") })
		awaitVPP(qinq, func(out string) bool { return strings.Contains(out, prefix+"06") })
		if strings.Count(l2fib(), prefix) != 1 || strings.Count(qinq(), prefix) != 1 {
			t.Fatalf("unexpected VLAN classification: %s\n%s", l2fib(), qinq())
		}
		t.Log("VLAN 20 and QinQ 300/20 isolated; five unmatched stacks rejected")
	}
	if routedTap != "" {
		t.Run("SymmetricIRB", func(t *testing.T) {
			p.testSymmetricIRB(t, ns, dir, nodes, index, run, barrier)
		})
		if t.Failed() {
			t.FailNow()
		}
	}
	mac := tenantMAC(index)
	run("ip", "-n", tenant, "addr", "add", tenantIP(index)+"/29", "dev", "lan0")
	run("ip", "-n", tenant, "link", "set", "lan0", "up")
	barrier("ACCESS")
	run("ip", "netns", "exec", tenant, "ping", "-c", "1", "-W", "2", tenantIP(peers[0]))
	for _, i := range peers {
		other := tenantMAC(i)
		await(routes, "[2]:[0]:[48]:["+other+"]", true)
		await("show evpn mac vni 10020", other, true)
		awaitVPP(l2fib, func(out string) bool {
			for _, line := range strings.Split(out, "\n") {
				if strings.Contains(line, other) && strings.Contains(line, "vxlan_tunnel") && !strings.Contains(line, "*") {
					return strings.Contains(out, mac)
				}
			}
			return false
		})
		fdb := run("ip", "netns", "exec", ns, "bridge", "fdb", "show", "dev", "ara10020")
		if !strings.Contains(fdb, mac) || strings.Contains(fdb, other) {
			t.Fatalf("unexpected local advertisements: %s", fdb)
		}
	}
	barrier("MAC")
	ping := func(i int) {
		out := run("ip", "netns", "exec", tenant, "ping", "-M", "do", "-c", "3", "-i", "0.2", "-W", "1", "-s", "1422", tenantIP(i))
		t.Log(out)
		if !strings.Contains(out, "3 packets transmitted, 3 received") {
			t.Fatal("dynamic VXLAN packet loss")
		}
	}
	for _, i := range peers {
		ping(i)
	}
	barrier("FORWARDED")
	if len(nodes) == 3 {
		const moving = "02:00:00:00:20:ab"
		movingMAC, _ := net.ParseMAC(moving)
		key := [6]byte(movingMAC)
		probe := func(mode string, sender int, ready, done string) {
			cmd := exec.CommandContext(t.Context(), "ip", "netns", "exec", tenant,
				"python3", "-u", "-c", frameProbe, mode, fmt.Sprint(index), moving, tenantMAC(index))
			out, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			in, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			cmd.Stderr = os.Stderr
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() {
				in.Close()
				if cmd.ProcessState == nil {
					_ = cmd.Process.Kill()
					_ = cmd.Wait()
				}
			}()
			lines := bufio.NewScanner(out)
			if !lines.Scan() || lines.Text() != "ready" {
				t.Fatal("capture failed")
			}
			barrier(ready)
			if index == sender {
				fmt.Fprintln(in, "send")
			} else {
				fmt.Fprintln(in, "receive")
			}
			for lines.Scan() {
				t.Log(mode, lines.Text())
			}
			if err := cmd.Wait(); err != nil {
				t.Fatal(err)
			}
			barrier(done)
		}
		// Inspect the actual VPP bridge, including SHG 1 on both tunnel ports.
		p.mu.Lock()
		v := p.evpnSync[10020]
		bd := evpnBridgeDomain(v.plan)
		bd.Tag, bd.AgeMinutes = v.tag, 5
		inv, err := p.client.(evpnInspector).InspectEVPN(t.Context(), bd, v.local, v.accessPort())
		p.mu.Unlock()
		if err != nil || inv == nil || len(inv.Tunnels) != 2 {
			t.Fatalf("unexpected split horizon membership: %+v %v", inv, err)
		}
		probe("bum", 0, "BUM", "FLOODED")
		checkOwner := func(owner int) {
			await(routes, moving, true)
			awaitVPP(l2fib, func(out string) bool {
				if strings.Count(out, moving) != 1 {
					return false
				}
				p.mu.RLock()
				v := p.evpnSync[10020]
				advertised, remote := v.access.advertised[key], v.macs[key]
				p.mu.RUnlock()
				if index == owner {
					return advertised && !remote.IsValid() && strings.Contains(run("ip", "netns", "exec", ns, "bridge", "fdb", "show", "dev", "ara10020"), moving)
				}
				return !advertised && remote == netip.MustParseAddr(nodes[owner])
			})
		}
		checkOwner(0)
		barrier("LEARNED")
		if index == 0 {
			run("vppctl", "l2fib", "del", moving, "10020")
		}
		await(routes, moving, false)
		awaitVPP(l2fib, func(out string) bool { return !strings.Contains(out, moving) })
		barrier("RELEASED")
		if index == 1 {
			run("ip", "netns", "exec", tenant, "python3", "-c", frameProbe, "move", "1", moving, tenantMAC(index))
		}
		checkOwner(1)
		barrier("MOVED")
		probe("unicast", 2, "UNICAST", "DELIVERED")
		// B still advertises the MAC. Only a tenant frame on A may
		// trigger this move; do not modify either FDB or notify zebra.
		if index == 0 {
			run("ip", "netns", "exec", tenant, "python3", "-c", frameProbe, "move", "0", moving, tenantMAC(index))
		}
		checkOwner(0)
		if index == 2 {
			awaitVPP(func() string { return show("show evpn mac vni 10020") }, func(table string) bool {
				for _, line := range strings.Split(table, "\n") {
					if strings.Contains(line, moving) && strings.Contains(line, nodes[0]) && strings.HasSuffix(strings.TrimSpace(line), "0/1") {
						return true
					}
				}
				return false
			})
		}
		barrier("PREEMPTED")
		probe("return", 2, "RETURN", "RETURNED")
		if os.Getenv("ARCA_EVPN_MOBILITY") == "1" {
			// Keep all IMET routes up. Alternate the same source across
			// A/B until zebra detects excessive mobility, then go quiet.
			seen := false
			for n := 1; n <= 6; n++ {
				if n >= 5 && index < 2 {
					run("ip", "netns", "exec", tenant, "python3", "-c", frameProbe, "conflict", fmt.Sprint(index), moving, tenantMAC(index))
				} else if index == n%2 {
					run("ip", "netns", "exec", tenant, "python3", "-c", frameProbe, "move", fmt.Sprint(index), moving, tenantMAC(index))
				}
				time.Sleep(6500 * time.Millisecond)
				p.mu.RLock()
				v := p.evpnSync[10020]
				dup, local, dst := v.duplicates[key], v.access.advertised[key], v.macs[key]
				p.mu.RUnlock()
				t.Logf("MOVE %d duplicate=%v local=%v remote=%v", n, dup, local, dst)
				if index == 2 {
					var table struct {
						MACs map[string]struct{ RemoteSequence int }
					}
					data := show("show evpn mac vni 10020 json")
					want := min(n+1, 4)
					if json.Unmarshal([]byte(data), &table) != nil || table.MACs[moving].RemoteSequence != want || dst.String() != nodes[(want-1)%2] {
						t.Fatalf("move %d: expected sequence %d, got %s via %s", n, want, data, dst)
					}
					t.Logf("move %d: sequence %d via %s", n, want, dst)
				}
				if dup {
					seen = true
					if dst.IsValid() {
						t.Fatal("duplicate retained remote MAC")
					}
				}
				if n <= 3 {
					checkOwner(n % 2)
				} else if index == 0 && !dup {
					t.Fatal("expected duplicate freeze during conflict")
				}
				ping(peers[0])
				barrier(fmt.Sprintf("MOVE%d", n))
			}
			if index == 0 && !seen {
				t.Fatal("zebra did not signal duplicate MAC")
			}
			deadline := time.Now().Add(40 * time.Second)
			for {
				p.mu.RLock()
				dup := p.evpnSync[10020].duplicates[key]
				p.mu.RUnlock()
				if !dup {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("duplicate flag did not clear")
				}
				time.Sleep(500 * time.Millisecond)
			}
			barrier("THAW")
			if index == 0 {
				run("ip", "netns", "exec", tenant, "python3", "-c", frameProbe, "move", "0", moving, tenantMAC(index))
			}
			checkOwner(0)
			barrier("RELEARNED")
			probe("return", 2, "THAWPROBE", "THAWDELIVERED")
		}
	}
	if os.Getenv("ARCA_EVPN_STABILITY") == "1" {
		var probe *exec.Cmd
		var stats bytes.Buffer
		started := time.Now()
		if index != 0 {
			// Let ping wait for the final reply. SIGINT can classify a
			// request still in flight as lost on both hosts at the barrier.
			probe = exec.CommandContext(t.Context(), "ip", "netns", "exec", tenant, "ping",
				"-D", "-O", "-c", "400", "-M", "do", "-s", "1422", "-i", "0.1", "-W", "1", tenantIP(3-index))
			probe.Stdout, probe.Stderr = &stats, &stats
			if err := probe.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if probe.ProcessState == nil {
					_ = probe.Process.Kill()
					_ = probe.Wait()
				}
			})
		}
		barrier("PROBING")
		// Make only the lab zebra VTY socket unreachable. Its BGP and
		// kernel connections remain live, so no withdrawal is warranted.
		socket := filepath.Join(dir, "zebra.vty")
		if err := os.Rename(socket, socket+".offline"); err != nil {
			t.Fatal(err)
		}
		waitRead := func(success bool) {
			timer := time.NewTimer(10 * time.Second)
			defer timer.Stop()
			for {
				select {
				case ok := <-reads:
					if ok == success {
						return
					}
				case <-timer.C:
					t.Fatalf("expected zebra read success=%t", success)
				}
			}
		}
		waitRead(false)
		waitRead(false)
		if strings.Count(tunnels(), "vni 10020 ") != 2 {
			t.Fatal("lost tunnels during zebra outage")
		}
		for _, i := range peers {
			if !strings.Contains(l2fib(), tenantMAC(i)) {
				t.Fatal("lost remote MAC during zebra outage")
			}
			ping(i)
		}
		barrier("BLIND")
		if err := os.Rename(socket+".offline", socket); err != nil {
			t.Fatal(err)
		}
		waitRead(true)
		barrier("READABLE")
		for cycle := range 4 {
			start := time.Now()
			if index == 0 {
				if cycle == 0 {
					stopBGP()
				} else {
					ip("link", "set", "arv10020", "down")
				}
			} else {
				await(routes, imet(0), false)
				awaitVPP(tunnels, func(out string) bool {
					return strings.Count(out, "vni 10020 ") == 1 && !strings.Contains(l2fib(), tenantMAC(0))
				})
				if !strings.Contains(l2fib(), tenantMAC(3-index)) {
					t.Fatal("unrelated MAC withdrawn")
				}
				t.Logf("STABILITY cycle=%d withdrawn=%s", cycle, time.Since(start))
			}
			barrier(fmt.Sprintf("DOWN%d", cycle))
			start = time.Now()
			if index == 0 {
				if cycle == 0 {
					startDaemon("bgpd")
				} else {
					ip("link", "set", "arv10020", "up")
				}
			}
			for _, i := range peers {
				await(routes, imet(i), true)
				await(routes, tenantMAC(i), true)
			}
			awaitVPP(tunnels, func(out string) bool {
				fib := l2fib()
				return strings.Count(out, "vni 10020 ") == 2 &&
					strings.Contains(fib, tenantMAC(peers[0])) && strings.Contains(fib, tenantMAC(peers[1]))
			})
			t.Logf("STABILITY cycle=%d recovered=%s", cycle, time.Since(start))
			barrier(fmt.Sprintf("UP%d", cycle))
			if index != 0 {
				ping(0)
			} else {
				ping(1)
			}
			barrier(fmt.Sprintf("CHECKED%d", cycle))
		}
		if probe != nil {
			finishedEarly := time.Since(started) >= 399*100*time.Millisecond
			err := probe.Wait()
			if finishedEarly || err != nil || !strings.Contains(stats.String(), "400 packets transmitted, 400 received") {
				t.Fatalf("incomplete continuous probe: %v: %s", err, stats.String())
			}
			_, summary, _ := strings.Cut(stats.String(), "ping statistics ---")
			t.Logf("STABILITY continuous: %s", summary)
		}
		barrier("STABLE")
	}
	if index == 0 {
		run("vppctl", "set", "interface", "state", access, "down")
	}
	await(routes, tenantMAC(0), false)
	await("show evpn mac vni 10020", tenantMAC(0), false)
	await(routes, imet(0), true)
	awaitVPP(l2fib, func(out string) bool {
		return !strings.Contains(out, tenantMAC(0)) && strings.Contains(out, tenantMAC(1))
	})
	barrier("WITHDRAW")
	if index == 0 {
		ip("link", "set", "arv10020", "down")
	} else {
		await(routes, imet(0), false)
		await("show evpn vni 10020", nodes[0], false)
		awaitVPP(tunnels, func(out string) bool {
			return strings.Count(out, "vni 10020 ") == len(peers)-1 && strings.Contains(out, "vni 10010 ")
		})
		if len(nodes) == 3 {
			await(routes, imet(3-index), true)
			ping(3 - index)
		}
	}
}

// Count only marked Ethernet frames delivered to the tenant TAP, including
// unknown unicast. A second copy via the third VTEP violates split horizon.
const frameProbe = `
import socket, struct, sys, time
mode, node, mobile, local = sys.argv[1:]
def mac(s):
    return bytes.fromhex(s.replace(':', ''))
s = socket.socket(socket.AF_PACKET, socket.SOCK_RAW, socket.htons(3))
s.bind(('lan0', 0))
s.setsockopt(263, 1, struct.pack('IHH8s', socket.if_nametoindex('lan0'), 1, 0, b''))
def send(dst, src, tag):
    s.send(mac(dst)+mac(src)+b'\x88\xb5arca-lab-'+tag+bytes(40))
if mode == 'conflict':
    for _ in range(10):
        send('ff:ff:ff:ff:ff:ff', mobile, b'x')
        time.sleep(0.05)
    sys.exit()
if mode == 'move':
    send('ff:ff:ff:ff:ff:ff', mobile, b'x')
    sys.exit()
print('ready')
if input() == 'send':
    if mode == 'bum':
        for dst, tag in zip(['ff:ff:ff:ff:ff:ff','02:00:00:00:20:fe','01:00:5e:01:02:03'], [b'b',b'u',b'm']):
            send(dst, mobile, tag)
    else:
        send(mobile, local, b'k')
counts = [0]*4
end = time.monotonic()+1.5
while time.monotonic()<end:
    s.settimeout(max(0.001,end-time.monotonic()))
    try:
        data, addr = s.recvfrom(2048)
    except socket.timeout:
        break
    if addr[2]!=socket.PACKET_OUTGOING and data[12:23]==b'\x88\xb5arca-lab-':
        counts[b'bumk'.index(data[23])] += 1
print('broadcast/unknown/multicast/known:', counts)
expected = [1,1,1,0] if mode=='bum' and node!='0' else [0,0,0,int((mode,node) in [('unicast','1'),('return','0')])]
sys.exit(counts != expected)
`
