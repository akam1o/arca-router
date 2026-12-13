package frr_test

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/akam1o/arca-router/internal/engine"
	"github.com/akam1o/arca-router/internal/model"
	"github.com/akam1o/arca-router/pkg/config"
	"github.com/akam1o/arca-router/pkg/frr"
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
	cmd := exec.CommandContext(t.Context(), "unshare", "--net", "--mount", "--propagation", "private", "--pid", "--fork", "--kill-child", "--mount-proc", "python3", "-u", path)
	cmd.Stdin = strings.NewReader(string(data))
	out, err := cmd.CombinedOutput()
	t.Log(string(out))
	if err != nil {
		t.Fatal(err)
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
