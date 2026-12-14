package vpp

import (
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/akam1o/arca-router/internal/engine"
	"github.com/akam1o/arca-router/internal/model"
	"github.com/akam1o/arca-router/pkg/config"
	"github.com/akam1o/arca-router/pkg/frr"
	pkgvpp "github.com/akam1o/arca-router/pkg/vpp"
)

// TestEVPNMultihomingLab runs inside each isolated leaf. The supervisor
// supplies AF_PACKET ports, matching Linux control links and FRR daemons.
func TestEVPNMultihomingLab(t *testing.T) {
	node := os.Getenv("ARCA_MH_NODE")
	if node == "" {
		t.Skip("requires scripts/evpn-mh-lab.py")
	}
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	_, err := os.Stat("/run/private-mh")
	check(err)
	i, err := strconv.Atoi(node)
	check(err)
	ctx := t.Context()
	client := pkgvpp.NewGovppClientWithOptions(pkgvpp.GovppClientOptions{SocketPath: "/run/vpp/api.sock"})
	p := NewVPPPlugin(client, nil, slog.Default().With("leaf", i))
	check(p.Init(ctx))
	defer func() { check(p.Close()) }()
	ports, err := client.ListInterfaces(ctx)
	check(err)
	for _, port := range ports {
		switch port.Name {
		case "host-uplink":
			p.ifaceIndex["ge-0/0/0"] = port.SwIfIndex
		case "host-edge":
			p.ifaceIndex["ge-0/0/1"] = port.SwIfIndex
		}
	}
	local := "192.0.2." + node
	text := fmt.Sprintf(`set routing-options autonomous-system 65000
set routing-options router-id %[1]s
set interfaces ge-0/0/0 unit 0 family inet address %[1]s/24
set interfaces ge-0/0/1 description customer
set protocols evpn vni 10100 type l2
set protocols evpn vni 10100 bridge-domain TENANT
set protocols evpn vni 10100 source-interface ge-0/0/0
set protocols evpn vni 10100 source-address %[1]s
`, local)
	if i == 3 {
		text += "set protocols evpn vni 10100 access-interface ge-0/0/1\n"
	} else {
		text += fmt.Sprintf(`set interfaces ge-0/0/1 ether-options 802.3ad ae0
set interfaces ae0 aggregated-ether-options lacp active
set protocols evpn vni 10100 access-interface ae0
set protocols evpn vni 10100 esi 03:02:00:00:00:00:01:00:00:64
set protocols evpn vni 10100 redundancy-mode %s
set protocols evpn vni 10100 df-preference %d
`, os.Getenv("ARCA_MH_MODE"), 600-i*100)
	}
	cfg, err := config.NewParser(strings.NewReader(text)).Parse()
	check(err)
	check(cfg.Validate())
	after := model.FromLegacyConfig(cfg)
	check(after.Validate())
	before := after.Clone()
	before.Protocols.EVPN = nil
	delete(before.Interfaces, "ae0")
	before.Interfaces["ge-0/0/1"].Aggregate = ""
	diff := engine.ComputeDiff(before, after)
	replay := os.Getenv("ARCA_MH_REPLAY") == "1"
	p.SetEVPNStartupRecovery(replay)
	check(p.ValidateChanges(ctx, diff))
	check(p.ApplyChanges(ctx, diff))
	p.SetEVPNStartupRecovery(false)
	if replay && !p.evpnSync[10100].resumed {
		t.Fatal("did not adopt live VNI")
	}
	router, err := frr.GenerateFRRConfig(cfg)
	check(err)
	for j := 1; j <= 3; j++ {
		if j != i {
			router.BGP.Neighbors = append(router.BGP.Neighbors, frr.BGPNeighbor{IP: fmt.Sprintf("192.0.2.%d", j), RemoteAS: 65000})
		}
	}
	conf, err := frr.GenerateFRRConfigFile(router)
	check(err)
	for _, peer := range router.BGP.Neighbors {
		line := "neighbor " + peer.IP + " remote-as 65000"
		conf = strings.Replace(conf, line, line+"\n neighbor "+peer.IP+" timers 1 3\n neighbor "+peer.IP+" timers connect 1", 1)
	}
	if !replay {
		check(os.WriteFile("/etc/frr/frr.conf", []byte("evpn mh startup-delay 0\n"+conf), 0600))
		out, err := exec.CommandContext(ctx, "vtysh", "-f", "/etc/frr/frr.conf").CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s\n%s", err, out, conf)
		}
	}
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	for {
		p.syncEVPN(ctx, frr.ReadEVPNState)
		v := p.evpnSync[10100]
		status := fmt.Sprintf("df=%t tunnels=%d remote=%d advertised=%d\n", v.df, len(v.tunnels), len(v.macs), len(v.access.advertised))
		check(os.WriteFile("/run/vpp/status.new", []byte(status), 0600))
		check(os.Rename("/run/vpp/status.new", "/run/vpp/status"))
		if _, err := os.Stat("/run/vpp/stop"); err == nil {
			check(p.ApplyChanges(ctx, engine.ComputeDiff(after, before)))
			return
		}
		<-ticker.C
	}
}
