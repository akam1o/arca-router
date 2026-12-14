package frr_test

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"

	"github.com/akam1o/arca-router/internal/engine"
	"github.com/akam1o/arca-router/internal/model"
	south "github.com/akam1o/arca-router/internal/southbound/vpp"
	"github.com/akam1o/arca-router/pkg/config"
	"github.com/akam1o/arca-router/pkg/frr"
	"github.com/akam1o/arca-router/pkg/vpp"
)

const core = `set interfaces ge-0/0/0 unit 0 family inet address 192.0.2.1/30
set interfaces ge-0/0/1 unit 0 family inet address 198.51.100.1/32
set protocols mpls interface ge-0/0/0
set protocols isis net 49.0001.0000.0000.0001.00
set protocols isis interface ge-0/0/0
set protocols isis interface ge-0/0/1 passive
set protocols ldp transport-address 198.51.100.1
set protocols ldp interface ge-0/0/0
`

func TestCoreRouting(t *testing.T) {
	cfg, err := config.NewParser(strings.NewReader(core)).Parse()
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	m := model.FromLegacyConfig(cfg)
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	other := m.Clone()
	other.Protocols.ISIS.Passive[0] = "ge-0/0/2"
	other.Protocols.LDP.Interfaces[0] = "ge-0/0/2"
	diff := engine.ComputeDiff(m, other)
	if !diff.HasChanges() || !diff.ISISChanged || !diff.LDPChanged {
		t.Fatal("core changes not isolated or detected")
	}
	round := m.ToLegacyConfig()
	if config.ToSetCommands(round) != config.ToSetCommands(cfg) {
		t.Fatal("lost core configuration")
	}
	f, err := frr.GenerateFRRConfig(round)
	if err != nil {
		t.Fatal(err)
	}
	out, err := frr.GenerateFRRConfigFile(f)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"router isis CORE\n net 49.0001.0000.0000.0001.00",
		"interface ge0-0-0\n ip router isis CORE\n isis network point-to-point",
		"interface ge0-0-1\n ip router isis CORE\n isis passive",
		"mpls ldp\n router-id 198.51.100.1\n address-family ipv4\n  discovery transport-address 198.51.100.1\n  interface ge0-0-0\n  exit\n exit-address-family\nexit"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
}

// TestCoreLab runs real FRR daemons only on an explicitly selected Linux lab.
func TestCoreLab(t *testing.T) {
	path := os.Getenv("ARCA_CORE_LAB")
	if path == "" {
		t.Skip("set ARCA_CORE_LAB to scripts/core-lab.py on a disposable Linux host")
	}
	if os.Getenv("ARCA_CORE_SETUP") == "1" || os.Getenv("ARCA_CORE_SYNC") == "1" {
		setupCoreVPP(t)
		return
	}
	var configs []string
	for n, links := range [][]string{{"10.0.12.1/30"}, {"10.0.12.2/30", "10.0.23.1/30"}, {"10.0.23.2/30"}} {
		var b strings.Builder
		fmt.Fprintf(&b, "set system host-name r%d\nset protocols isis net 49.0001.0000.0000.%04d.00\n", n+1, n+1)
		fmt.Fprintf(&b, "set interfaces ge-0/0/2 unit 0 family inet address 192.0.2.%d/32\nset protocols isis interface ge-0/0/2 passive\nset protocols ldp transport-address 192.0.2.%d\n", n+1, n+1)
		for port, cidr := range links {
			fmt.Fprintf(&b, "set interfaces ge-0/0/%d unit 0 family inet address %s\n", port, cidr)
			for _, protocol := range []string{"isis", "ldp", "mpls"} {
				fmt.Fprintf(&b, "set protocols %s interface ge-0/0/%d\n", protocol, port)
			}
		}
		if os.Getenv("ARCA_CORE_VPN") == "1" && n != 1 {
			writeLabPE(&b, n+1)
		}
		cfg, err := config.NewParser(strings.NewReader(b.String())).Parse()
		if err != nil {
			t.Fatal(err)
		}
		if err := cfg.Validate(); err != nil {
			t.Fatal(err)
		}
		f, err := frr.GenerateFRRConfig(cfg)
		if err != nil {
			t.Fatal(err)
		}
		text, err := frr.GenerateFRRConfigFile(f)
		if err != nil {
			t.Fatal(err)
		}
		configs = append(configs, text)
	}
	data, err := json.Marshal(configs)
	if err != nil {
		t.Fatal(err)
	}
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "unshare", "--net", "--mount", "--propagation", "private", "--pid", "--fork", "--kill-child", "--mount-proc", "python3", "-u", path, bin)
	cmd.Stdin = strings.NewReader(string(data))
	out, err := cmd.CombinedOutput()
	t.Log(string(out))
	if err != nil {
		t.Fatal(err)
	}
}

func writeLabPE(b *strings.Builder, id int) {
	fmt.Fprintf(b, `set routing-options autonomous-system 65000
set routing-options router-id 192.0.2.%[1]d
set protocols bgp group CORE type internal
set protocols bgp group CORE family inet-vpn unicast
set protocols bgp group CORE family inet6-vpn unicast
set protocols bgp group CORE neighbor 192.0.2.%[2]d peer-as 65000
set protocols bgp group CORE neighbor 192.0.2.%[2]d local-address 192.0.2.%[1]d
`, id, 4-id)
	for i, vrf := range []string{"BLUE", "RED"} {
		fmt.Fprintf(b, `set interfaces ge-0/0/%[1]d unit 0 family inet address 10.100.%[2]d.1/24
set interfaces ge-0/0/%[1]d unit 0 family inet6 address 2001:db8:%[2]d::1/64
set routing-instances %[3]s instance-type vrf
set routing-instances %[3]s route-distinguisher 65000:%[4]d
set routing-instances %[3]s vrf-target target:65000:%[5]d
set routing-instances %[3]s interface ge-0/0/%[1]d
`, i+3, id, vrf, id*100+i, 100+i)
	}
}

func setupCoreVPP(t *testing.T) {
	if _, err := os.Stat("/run/arca-core-private"); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	c := vpp.NewGovppClientWithOptions(vpp.GovppClientOptions{SocketPath: "/run/vpp/api.sock", StatsSocketPath: "/run/vpp/stats.sock"})
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	id, err := strconv.Atoi(os.Getenv("ARCA_CORE_ID"))
	must(err)
	if os.Getenv("ARCA_CORE_SYNC") == "1" {
		var b strings.Builder
		b.WriteString("set protocols mpls interface ge-0/0/0\n")
		writeLabPE(&b, id)
		cfg, err := config.NewParser(strings.NewReader(b.String())).Parse()
		must(err)
		eng := engine.NewEngine(nil, nil)
		eng.InitializeRunning(model.FromLegacyConfig(cfg), 1)
		plugin := south.NewVPPPlugin(c, nil, nil)
		must(plugin.Init(ctx))
		defer func() { must(plugin.Close()) }()
		must(plugin.EnableVPNCheckpoints("/run/vpp/vpn.json"))
		plugin.StartReconciliation(ctx, eng)
		<-ctx.Done()
		return
	}
	must(c.Connect(ctx))
	defer func() { must(c.Close()) }()
	must(c.EnsureISISPunt(ctx))
	must(c.EnsureISISPunt(ctx))
	ports := [][]string{{"10.0.12.2/30"}, {"10.0.23.1/30"}, {"192.0.2.2/32"}}
	if id != 2 {
		uplink := map[int]string{1: "10.0.12.1/30", 3: "10.0.23.2/30"}[id]
		access := []string{fmt.Sprintf("10.100.%d.1/24", id), fmt.Sprintf("2001:db8:%d::1/64", id)}
		ports = [][]string{{uplink}, nil, {fmt.Sprintf("192.0.2.%d/32", id)}, access, access}
	}
	for port, addresses := range ports {
		if addresses == nil {
			continue
		}
		iface, err := c.CreateInterface(ctx, &vpp.CreateInterfaceRequest{
			Type: vpp.InterfaceTypeAFPacket, DeviceInstance: fmt.Sprintf("wire%d", port),
			Name: fmt.Sprintf("ge-0/0/%d", port), PCIAddress: fmt.Sprintf("0000:00:0%d.0", port+3),
		})
		must(err)
		idx := iface.SwIfIndex
		must(c.SetInterfaceUp(ctx, idx))
		host := fmt.Sprintf("ge0-0-%d", port)
		must(c.CreateLCPInterface(ctx, idx, host))
		if port >= 3 {
			vrf := []string{"BLUE", "RED"}[port-3]
			table := uint32(id*100 + port - 3)
			for _, ipv6 := range []bool{false, true} {
				must(c.AddIPTable(ctx, vpp.IPTable{ID: table, Name: vrf, IsIPv6: ipv6}))
				must(c.SetInterfaceTable(ctx, idx, table, ipv6))
			}
			must(exec.CommandContext(ctx, "ip", "link", "set", host, "master", vrf).Run())
		}
		for _, cidr := range addresses {
			ip, prefix, err := net.ParseCIDR(cidr)
			must(err)
			prefix.IP = ip
			must(c.SetInterfaceAddress(ctx, idx, prefix))
		}
		if port < 2 {
			must(c.SetMPLSInterface(ctx, idx, true))
		}
	}
}

func TestRejectInvalidCore(t *testing.T) {
	for _, edit := range [][2]string{
		{"0001.00\n", "0001.01\n"},
		{"transport-address 198.51.100.1", "transport-address 198.51.100.2"},
		{"set protocols mpls interface ge-0/0/0\n", ""},
		{"ge-0/0/1 passive", "ge-0/0/0 passive"},
	} {
		cfg, err := config.NewParser(strings.NewReader(strings.Replace(core, edit[0], edit[1], 1))).Parse()
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Validate() == nil || model.FromLegacyConfig(cfg).Validate() == nil {
			t.Errorf("accepted %v", edit)
		}
	}
}
