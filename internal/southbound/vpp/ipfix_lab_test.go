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

	"github.com/akam1o/arca-router/internal/ipfix"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/flowprobe"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/interface_types"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/ip_types"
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
	_, err = ex.SetIpfixExporter(ctx, &ipfix_export.SetIpfixExporter{CollectorAddress: ip_types.NewAddress(net.ParseIP("192.0.2.2")), SrcAddress: ip_types.NewAddress(net.ParseIP("192.0.2.1")), CollectorPort: 4739, TemplateInterval: 1, PathMtu: 1450})
	must(err)
	probe := flowprobe.NewServiceClient(conn)
	_, err = probe.FlowprobeSetParams(ctx, &flowprobe.FlowprobeSetParams{RecordFlags: flowprobe.FLOWPROBE_RECORD_FLAG_L3 | flowprobe.FLOWPROBE_RECORD_FLAG_L4, ActiveTimer: 0, PassiveTimer: 0})
	must(err)
	_, err = probe.FlowprobeInterfaceAddDel(ctx, &flowprobe.FlowprobeInterfaceAddDel{IsAdd: true, SwIfIndex: interface_types.InterfaceIndex(index), Which: flowprobe.FLOWPROBE_WHICH_IP4, Direction: flowprobe.FLOWPROBE_DIRECTION_RX})
	must(err)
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
	must(sock.SetReadDeadline(time.Now().Add(4 * time.Second)))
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
}
