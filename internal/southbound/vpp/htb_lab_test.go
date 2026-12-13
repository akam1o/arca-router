//go:build linux && integration

package vpp

import (
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/akam1o/arca-router/internal/engine"
	"github.com/akam1o/arca-router/internal/ipfix"
	"github.com/akam1o/arca-router/internal/model"
	"github.com/akam1o/arca-router/pkg/config"
	"github.com/akam1o/arca-router/pkg/device"
	pkgvpp "github.com/akam1o/arca-router/pkg/vpp"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/ipfix_export"
	"go.fd.io/govpp"
)

func TestHTBLab(t *testing.T) {
	if os.Getenv("ARCA_HTB_LAB") != "1" {
		t.Skip("requires isolated HTB lab")
	}
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	run := func(command string) string {
		t.Helper()
		args := strings.Fields(command)
		out, err := exec.CommandContext(ctx, args[0], args[1:]...).CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v %s", command, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	tap := run("vppctl create tap host-if-name src0")
	run("vppctl set interface state " + tap + " up")
	run("vppctl set interface ip address " + tap + " 192.0.2.1/24")
	run("ip link set src0 up")
	run("ip addr add 192.0.2.2/24 dev src0")
	run("ip addr add 192.0.2.3/24 dev src0")
	run("ip route add 198.51.100.0/24 via 192.0.2.1")
	run("ip netns add sink")
	run("ip link add name qos0 type veth peer name dst0 netns sink")
	run("ip link set qos0 up")
	run("ip -n sink link set dst0 up")
	run("ip -n sink addr add 198.51.100.2/24 dev dst0")
	run("ip -n sink route add default via 198.51.100.1")
	c := pkgvpp.NewGovppClientWithOptions(pkgvpp.GovppClientOptions{SocketPath: "/run/vpp/api.sock", StatsSocketPath: "/run/vpp/stats.sock"})
	const name = "ge-0/0/1"
	hw := device.PhysicalInterface{Name: name, PCI: "0000:00:03.0", Driver: "af_packet", QDisc: true}
	p := NewVPPPlugin(c, &device.HardwareConfig{Interfaces: []device.PhysicalInterface{hw}}, testLogger())
	must(p.Init(ctx))
	defer p.Close()
	port, err := c.CreateInterface(ctx, &pkgvpp.CreateInterfaceRequest{Type: pkgvpp.InterfaceTypeAFPacket, DeviceInstance: "qos0", Name: name, PCIAddress: hw.PCI, QDisc: true})
	must(err)
	p.ifaceIndex[name] = port.SwIfIndex
	run("vppctl set interface state host-qos0 up")
	run("vppctl set interface ip address host-qos0 198.51.100.1/24")
	run("vppctl set interface ip address " + tap + " 2001:db8:1::1/64")
	run("vppctl set interface ip address host-qos0 2001:db8:2::1/64")
	run("ip -6 addr add 2001:db8:1::2/64 dev src0 nodad")
	run("ip -6 addr add 2001:db8:1::3/64 dev src0 nodad")
	run("ip -6 route add 2001:db8:2::/64 via 2001:db8:1::1")
	run("ip -n sink -6 addr add 2001:db8:2::2/64 dev dst0 nodad")
	run("ip -n sink -6 route add default via 2001:db8:2::1")
	run("ping -c 3 -W 1 198.51.100.2")
	run("ping -6 -c 3 -W 1 2001:db8:2::2")
	var ingress uint32
	ports, err := c.ListInterfaces(ctx)
	must(err)
	for _, iface := range ports {
		if iface.Name == tap {
			ingress = iface.SwIfIndex
		}
	}
	if ingress == 0 {
		t.Fatal("missing TAP index")
	}
	p.ifaceIndex["ge-0/0/0"] = ingress
	sock, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP("192.0.2.2"), Port: 4739})
	must(err)
	defer sock.Close()
	must(sock.SetReadBuffer(4 << 20))
	conn, err := govpp.Connect("/run/vpp/api.sock")
	must(err)
	defer conn.Disconnect()
	ex := ipfix_export.NewServiceClient(conn)
	cfg, err := config.NewParser(strings.NewReader(`
set interfaces ge-0/0/0 unit 0 family inet address 192.0.2.1/24
set interfaces ge-0/0/0 unit 0 family inet6 address 2001:db8:1::1/64
set forwarding-options ipfix source-address 192.0.2.1
set forwarding-options ipfix collector-address 192.0.2.2
set forwarding-options ipfix interface ge-0/0/0 family dual
set interfaces ge-0/0/1 unit 0 family inet address 198.51.100.1/24
set class-of-service traffic-control-profile WAN shaping-rate 4000000
set class-of-service traffic-control-profile WAN scheduler-map linux-htb
set class-of-service traffic-control-profile WAN priority-dscp 26
set class-of-service traffic-control-profile WAN priority-rate 1600000
set class-of-service traffic-control-profile WAN default-rate 1200000
set class-of-service interfaces ge-0/0/1 output-traffic-control-profile WAN
`)).Parse()
	must(err)
	must(cfg.Validate())
	active := model.FromLegacyConfig(cfg)
	base := active.Clone()
	base.ClassOfService = nil
	base.IPFIX = nil
	add := engine.ComputeDiff(base, active)
	must(p.ValidateChanges(ctx, add))
	run("tc qdisc add dev qos0 root handle 1234: pfifo limit 20")
	if p.ApplyChanges(ctx, add) == nil || !strings.Contains(run("tc qdisc show dev qos0"), "1234:") {
		t.Fatal("foreign qdisc overwritten")
	}
	run("tc qdisc del dev qos0 root")
	must(p.ApplyChanges(ctx, add))
	p.SetEVPNStartupRecovery(true)
	must(p.ApplyChanges(ctx, add))
	p.SetEVPNStartupRecovery(false)
	faster := active.Clone()
	faster.ClassOfService.TrafficControlProfiles["WAN"].ShapingRate = 8000000
	change := engine.ComputeDiff(active, faster)
	must(p.ApplyChanges(ctx, change))
	must(p.RollbackChanges(ctx, change))
	must(sock.SetReadDeadline(time.Now().Add(26 * time.Second)))
	done := make(chan error, 1)
	go func() { done <- checkHTBExport(sock, ingress) }()
	// Both namespaces use the same monotonic clock. Timestamp at send
	// and receive to include queueing and forwarding in one-way delay.
	for _, dst := range []string{"198.51.100.2", "2001:db8:2::2"} {
		out, err := exec.CommandContext(ctx, "python3", "-c", competingTraffic, dst).CombinedOutput()
		t.Logf("%s: %s", dst, out)
		if err != nil {
			t.Log(run("tc -s qdisc show dev qos0"))
		}
		must(err)
	}
	_, err = ex.IpfixFlush(ctx, &ipfix_export.IpfixFlush{})
	must(err)
	must(<-done)
	t.Log("IPFIX: four sources × 4000 packets, IPv4 and IPv6 octets matched")
	must(p.ApplyChanges(ctx, engine.ComputeDiff(active, base)))
	if strings.Contains(run("tc qdisc show dev qos0"), "a7ca:") {
		t.Fatal("HTB tree survived removal")
	}
	run("ping -c 2 -W 1 198.51.100.2")
}

func checkHTBExport(sock *net.UDPConn, ingress uint32) error {
	sizes := map[string]uint64{"192.0.2.2": 1028, "192.0.2.3": 1028, "2001:db8:1::2": 1048, "2001:db8:1::3": 1048}
	counts := map[string]uint64{}
	var decoder ipfix.Decoder
	buf := make([]byte, 65535)
	for {
		n, _, err := sock.ReadFromUDP(buf)
		if errors.Is(err, os.ErrDeadlineExceeded) {
			break
		}
		if err != nil {
			return err
		}
		rows, err := decoder.Decode(buf[:n])
		if err != nil {
			return err
		}
		for _, r := range rows {
			src := r.Source.String()
			if size := sizes[src]; size == 0 || r.Octets != size*r.Packets {
				continue
			}
			if r.Ingress != ingress {
				return fmt.Errorf("unexpected ingress %d", r.Ingress)
			}
			counts[src] += r.Packets
		}
		if len(counts) == 4 && decoder.Unresolved == 0 {
			complete := true
			for src := range sizes {
				complete = complete && counts[src] >= 4000
			}
			if complete {
				if err := sock.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
					return err
				}
			}
		}
	}
	for src := range sizes {
		if counts[src] != 4000 || decoder.Unresolved != 0 {
			return fmt.Errorf("IPFIX counts %v unresolved %d", counts, decoder.Unresolved)
		}
	}
	return nil
}

const competingTraffic = `
import json,socket,struct,subprocess,sys,time
dst=sys.argv[1]
v6=':' in dst
def drops():
    rows=json.loads(subprocess.check_output(['tc','-j','-s','qdisc','show','dev','qos0']))
    return {r['handle']:r['drops'] for r in rows}
before=drops()
receiver="""
import socket,struct,time,sys
dst=sys.argv[1]
s=socket.socket(socket.AF_INET6 if ':' in dst else socket.AF_INET,socket.SOCK_DGRAM)
s.bind((dst,9000))
s.settimeout(1)
print('ready',flush=True)
delays=[[],[]]
while True:
    try: data,_=s.recvfrom(2048)
    except socket.timeout: break
    i,stamp=struct.unpack_from('!Bd',data)
    delays[i].append(1000*(time.monotonic()-stamp))
rates=[]
p95=[]
for label,values in zip(['AF31','BE'],delays):
    assert values
    rates.append(len(values)*8000/4/1e6)
    p95.append(sorted(values)[int(.95*len(values))])
    print('%s received %d lost %d payload %.3f Mbit/s p95 %.2f ms'%(label,len(values),4000-len(values),rates[-1],p95[-1]),flush=True)
assert 3.4<sum(rates)<4.4 and rates[0]>1.6*rates[1] and rates[1]>.75,rates
assert p95[0]<p95[1],p95
"""
with subprocess.Popen(['ip','netns','exec','sink',sys.executable,'-c',receiver,dst],stdout=subprocess.PIPE,text=True) as r:
    assert r.stdout.readline().strip()=='ready'
    sockets=[]
    for i,tos in enumerate((106,0)):
        s=socket.socket(socket.AF_INET6 if v6 else socket.AF_INET,socket.SOCK_DGRAM)
        s.bind((('2001:db8:1::' if v6 else '192.0.2.')+str(i+2),0))
        if v6: s.setsockopt(socket.IPPROTO_IPV6,socket.IPV6_TCLASS,tos)
        else: s.setsockopt(socket.IPPROTO_IP,socket.IP_TOS,tos)
        sockets.append(s)
    start=time.monotonic()
    for n in range(4000):
        time.sleep(max(0,start+n*.001-time.monotonic()))
        for i,s in enumerate(sockets):
            s.sendto(struct.pack('!Bd',i,time.monotonic())+bytes(991),(dst,9000))
    result=r.stdout.read()
    print(result,flush=True)
    assert r.wait()==0
    after=drops()
    for key,line in zip(['a710:','a720:'],result.splitlines()):
        assert after[key]-before[key]==int(line.split()[4]),(key,before,after,line)
`
