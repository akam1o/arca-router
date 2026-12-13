//go:build linux && integration

package vpp

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/akam1o/arca-router/internal/engine"
	"github.com/akam1o/arca-router/internal/ipfix"
	"github.com/akam1o/arca-router/internal/model"
	"github.com/akam1o/arca-router/pkg/config"
	pkgvpp "github.com/akam1o/arca-router/pkg/vpp"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/ipfix_export"
	"go.fd.io/govpp"
)

func TestIPFIXLab(t *testing.T) {
	if os.Getenv("ARCA_IPFIX_LAB") != "1" {
		t.Skip("requires isolated IPFIX lab")
	}
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	run := func(s string) string {
		t.Helper()
		a := strings.Fields(s)
		b, e := exec.CommandContext(ctx, a[0], a[1:]...).CombinedOutput()
		if e != nil {
			t.Fatalf("%s: %v %s", s, e, b)
		}
		return strings.TrimSpace(string(b))
	}
	tap := run("vppctl create tap host-if-name flow0")
	run("vppctl set interface state " + tap + " up")
	run("vppctl set interface ip address " + tap + " 192.0.2.1/24")
	run("ip link set flow0 up")
	run("ip addr add 192.0.2.2/24 dev flow0")
	dst := run("vppctl create tap host-if-name flow1")
	run("vppctl set interface state " + dst + " up")
	run("vppctl set interface ip address " + dst + " 198.51.100.1/24")
	run("ip netns add destination")
	run("ip link set flow1 netns destination")
	run("ip -n destination link set flow1 up")
	run("ip -n destination addr add 198.51.100.2/24 dev flow1")
	run("ip -n destination route add default via 198.51.100.1")
	run("ip route add 198.51.100.0/24 via 192.0.2.1")
	run("vppctl set interface ip address " + tap + " 2001:db8:1::1/64")
	run("vppctl set interface ip address " + dst + " 2001:db8:2::1/64")
	run("ip -6 addr add 2001:db8:1::2/64 dev flow0 nodad")
	run("ip -n destination -6 addr add 2001:db8:2::2/64 dev flow1 nodad")
	run("ip -n destination -6 route add default via 2001:db8:2::1")
	run("ip -6 route add 2001:db8:2::/64 via 2001:db8:1::1")
	run("ping -6 -c 3 -W 1 2001:db8:2::2")
	run("ping -c 3 -W 1 198.51.100.2")
	var index uint32
	for _, line := range strings.Split(run("vppctl show interface "+tap), "\n") {
		if strings.HasPrefix(line, tap+" ") {
			_, err := fmt.Sscanf(line, "%s %d", &tap, &index)
			must(err)
		}
	}
	if index == 0 {
		t.Fatal("missing TAP")
	}
	sock, err := net.ListenPacket("udp4", "192.0.2.2:4739")
	must(err)
	defer sock.Close()
	conn, err := govpp.Connect("/run/vpp/api.sock")
	must(err)
	defer conn.Disconnect()
	ex := ipfix_export.NewServiceClient(conn)
	cfg, err := config.NewParser(strings.NewReader(`
set interfaces ge-0/0/0 unit 0 family inet address 192.0.2.1/24
set interfaces ge-0/0/0 unit 0 family inet6 address 2001:db8:1::1/64
set interfaces ge-0/0/1 unit 0 family inet address 198.51.100.1/24
set interfaces ge-0/0/1 unit 0 family inet6 address 2001:db8:2::1/64
set forwarding-options ipfix source-address 192.0.2.1
set forwarding-options ipfix collector-address 192.0.2.2
set forwarding-options ipfix interface ge-0/0/0 family dual
set forwarding-options ipfix interface ge-0/0/1 family dual
`)).Parse()
	must(err)
	must(cfg.Validate())
	next := model.FromLegacyConfig(cfg)
	old := next.Clone()
	old.IPFIX = nil
	c := pkgvpp.NewGovppClientWithOptions(pkgvpp.GovppClientOptions{SocketPath: "/run/vpp/api.sock", StatsSocketPath: "/run/vpp/stats.sock"})
	p := NewVPPPlugin(c, nil, testLogger())
	must(p.Init(ctx))
	defer p.Close()
	p.ifaceIndex["ge-0/0/0"] = index
	var egress uint32
	for _, line := range strings.Split(run("vppctl show interface "+dst), "\n") {
		if strings.HasPrefix(line, dst+" ") {
			_, err = fmt.Sscanf(line, "%s %d", &dst, &egress)
			must(err)
		}
	}
	if egress == 0 {
		t.Fatal("missing egress")
	}
	p.ifaceIndex["ge-0/0/1"] = egress
	add := engine.ComputeDiff(old, next)
	must(p.ValidateChanges(ctx, add))
	must(p.ApplyChanges(ctx, add))
	if err := p.ApplyChanges(ctx, add); err == nil {
		t.Fatal("overwrote existing exporter")
	}
	must(p.RollbackChanges(ctx, add))
	p.SetEVPNStartupRecovery(true)
	must(p.ApplyChanges(ctx, add))
	p.SetEVPNStartupRecovery(false)
	other := next.Clone()
	other.IPFIX.Port++
	change := engine.ComputeDiff(next, other)
	must(p.ApplyChanges(ctx, change))
	must(p.RollbackChanges(ctx, change))
	stats := func(port, family string) uint64 {
		for _, line := range strings.Split(run("vppctl show interface "+port), "\n") {
			fields := strings.Fields(line)
			if len(fields) >= 2 && fields[len(fields)-2] == family {
				var n uint64
				_, e := fmt.Sscan(fields[len(fields)-1], &n)
				must(e)
				return n
			}
		}
		t.Fatal(run("vppctl show interface " + port))
		return 0
	}
	before, reverse := stats(tap, "ip4"), stats(dst, "ip4")
	result := run("ping -s 72 -i 0.1 -c 5 -W 1 198.51.100.2")
	if !strings.Contains(result, "5 received") {
		t.Fatal(result)
	}
	count := stats(tap, "ip4") - before
	replies := stats(dst, "ip4") - reverse
	before6, reverse6 := stats(tap, "ip6"), stats(dst, "ip6")
	if result := run("ping -6 -s 52 -i 0.1 -c 5 -W 1 2001:db8:2::2"); !strings.Contains(result, "5 received") {
		t.Fatal(result)
	}
	count6, replies6 := stats(tap, "ip6")-before6, stats(dst, "ip6")-reverse6
	if count != 5 || replies != 5 || count6 != 5 || replies6 != 5 {
		t.Fatalf("VPP ingress IPv4 %d/%d IPv6 %d/%d", count, replies, count6, replies6)
	}
	_, err = ex.IpfixFlush(ctx, &ipfix_export.IpfixFlush{})
	must(err)
	must(sock.SetReadDeadline(time.Now().Add(13 * time.Second)))
	buf := make([]byte, 65535)
	var decoder ipfix.Decoder
	var sender string
	expected := map[netip.Addr]uint32{
		netip.MustParseAddr("192.0.2.2"):     index,
		netip.MustParseAddr("198.51.100.2"):  egress,
		netip.MustParseAddr("2001:db8:1::2"): index,
		netip.MustParseAddr("2001:db8:2::2"): egress,
	}
	packets, octets := map[netip.Addr]uint64{}, map[netip.Addr]uint64{}
	for {
		n, peer, e := sock.ReadFrom(buf)
		if errors.Is(e, os.ErrDeadlineExceeded) {
			break
		}
		must(e)
		if !peer.(*net.UDPAddr).IP.Equal(net.ParseIP("192.0.2.1")) {
			t.Fatal(peer)
		}
		if sender != "" && sender != peer.String() {
			t.Fatalf("exporter changed port: %s -> %s", sender, peer)
		}
		sender = peer.String()
		records, e := decoder.Decode(buf[:n])
		must(e)
		for _, r := range records {
			if r.Source.IsLinkLocalUnicast() {
				continue
			}
			if r.Ingress != expected[r.Source] {
				t.Fatal(r)
			}
			packets[r.Source] += r.Packets
			octets[r.Source] += r.Octets
		}
	}
	t.Logf("VPP ingress %d IPFIX %v packets %v octets unresolved %d", count, packets, octets, decoder.Unresolved)
	for src := range expected {
		if count != 5 || packets[src] != count || octets[src] != 500 || decoder.Unresolved != 0 {
			t.Fatal("IPFIX mismatch")
		}
	}
	mixed := next.Clone()
	mixed.IPFIX.Interfaces["ge-0/0/0"] = "inet"
	mixed.IPFIX.Interfaces["ge-0/0/1"] = "inet6"
	switchModes := engine.ComputeDiff(next, mixed)
	must(p.ApplyChanges(ctx, switchModes))
	single := mixed.Clone()
	delete(single.IPFIX.Interfaces, "ge-0/0/0")
	removeOne := engine.ComputeDiff(mixed, single)
	must(p.ApplyChanges(ctx, removeOne))
	must(p.RollbackChanges(ctx, removeOne))
	must(p.ApplyChanges(ctx, engine.ComputeDiff(mixed, next)))
	must(p.ApplyChanges(ctx, engine.ComputeDiff(next, old)))
	must(p.ApplyChanges(ctx, add))
	must(p.RollbackChanges(ctx, add))

	// A conforming packet must be marked EF; packets over the token
	// budget must be dropped. Observe traffic at the far side of VPP.
	qos, err := config.NewParser(strings.NewReader(`
set interfaces ge-0/0/1 unit 0 family inet address 198.51.100.1/24
set class-of-service traffic-control-profile WAN policing-rate 1000000
set class-of-service traffic-control-profile WAN burst-size 16000
set class-of-service traffic-control-profile WAN mark-dscp 46
set class-of-service interfaces ge-0/0/1 output-traffic-control-profile WAN
`)).Parse()
	must(err)
	must(qos.Validate())
	active := model.FromLegacyConfig(qos)
	base := active.Clone()
	base.ClassOfService = nil
	policy := engine.ComputeDiff(base, active)
	must(p.ApplyChanges(ctx, policy))
	p.SetEVPNStartupRecovery(true)
	must(p.ApplyChanges(ctx, policy))
	p.SetEVPNStartupRecovery(false)
	fast := active.Clone()
	fast.ClassOfService.TrafficControlProfiles["WAN"].PolicingRate *= 2
	update := engine.ComputeDiff(active, fast)
	must(p.ApplyChanges(ctx, update))
	must(p.RollbackChanges(ctx, update))
	receiver := exec.CommandContext(ctx, "ip", "netns", "exec", "destination", "python3", "-c", `
import socket
s=socket.socket(socket.AF_INET,socket.SOCK_DGRAM)
s.setsockopt(socket.IPPROTO_IP,socket.IP_RECVTOS,1)
s.bind(('198.51.100.2',9000))
s.settimeout(3)
print('ready',flush=True)
count=marked=0
while True:
    try:
        data,anc,_,_=s.recvmsg(1500,256)
    except socket.timeout:
        break
    count+=1
    marked+=any(t==socket.IP_TOS and b[0]>>2==46 for _,t,b in anc)
    s.settimeout(1)
print(count,marked)
`)
	out, err := receiver.StdoutPipe()
	must(err)
	receiver.Stderr = os.Stderr
	must(receiver.Start())
	var ready string
	_, err = fmt.Fscanln(out, &ready)
	must(err)
	if ready != "ready" {
		t.Fatal(ready)
	}
	tx, err := net.Dial("udp4", "198.51.100.2:9000")
	must(err)
	defer tx.Close()
	payload := make([]byte, 972)
	start := time.Now()
	for range 100 {
		for range 10 {
			_, err = tx.Write(payload)
			must(err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	elapsed := time.Since(start)
	var received, marked int
	_, err = fmt.Fscanln(out, &received, &marked)
	must(err)
	must(receiver.Wait())
	statsText := run("vppctl show policer")
	t.Log(statsText)
	if !strings.Contains(statsText, fmt.Sprintf("conform %d packets,", received)) || !strings.Contains(statsText, fmt.Sprintf("violate %d packets,", 1000-received)) {
		t.Fatal("policer accounting does not match destination")
	}
	t.Logf("sent 1000 received %d EF %d in %v", received, marked, elapsed)
	if received < 100 || received > 220 || received != marked {
		t.Fatal("unexpected policer results")
	}
	must(p.ApplyChanges(ctx, engine.ComputeDiff(active, base)))
	must(p.ApplyChanges(ctx, policy))
	must(p.RollbackChanges(ctx, policy))
	if strings.Contains(run("vppctl show policer"), "arca:out:") {
		t.Fatal("policer left after rollback")
	}
	if !strings.Contains(run("ping -s 972 -i 0.01 -c 30 -W 1 198.51.100.2"), "30 received") {
		t.Fatal("forwarding did not recover after removal")
	}
}
