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
set forwarding-options ipfix source-address 192.0.2.1
set forwarding-options ipfix collector-address 192.0.2.2
set forwarding-options ipfix interface ge-0/0/0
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
	stats := func() uint64 {
		for _, line := range strings.Split(run("vppctl show interface "+tap), "\n") {
			fields := strings.Fields(line)
			if len(fields) >= 2 && fields[len(fields)-2] == "ip4" {
				var n uint64
				_, e := fmt.Sscan(fields[len(fields)-1], &n)
				must(e)
				return n
			}
		}
		t.Fatal(run("vppctl show interface " + tap))
		return 0
	}
	before := stats()
	result := run("ping -s 72 -i 0.1 -c 5 -W 1 198.51.100.2")
	if !strings.Contains(result, "5 received") {
		t.Fatal(result)
	}
	count := stats() - before
	_, err = ex.IpfixFlush(ctx, &ipfix_export.IpfixFlush{})
	must(err)
	must(sock.SetReadDeadline(time.Now().Add(13 * time.Second)))
	buf := make([]byte, 65535)
	var decoder ipfix.Decoder
	var sender string
	var packets, octets uint64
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
			if r.Ingress != index || r.Source != netip.MustParseAddr("192.0.2.2") {
				t.Fatal(r)
			}
			packets += r.Packets
			octets += r.Octets
		}
	}
	t.Logf("VPP ingress %d IPFIX %d packets %d octets", count, packets, octets)
	if count != 5 || packets != count || octets != 500 || decoder.Unresolved != 0 {
		t.Fatal("IPFIX mismatch")
	}
	must(p.ApplyChanges(ctx, engine.ComputeDiff(next, old)))
	must(p.ApplyChanges(ctx, add))
	must(p.RollbackChanges(ctx, add))

	// A conforming packet must be marked EF; packets over the token
	// budget must be dropped. Observe traffic at the far side of VPP.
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
