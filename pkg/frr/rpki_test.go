package frr_test

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/akam1o/arca-router/internal/engine"
	"github.com/akam1o/arca-router/internal/model"
	"github.com/akam1o/arca-router/pkg/config"
	"github.com/akam1o/arca-router/pkg/frr"
)

const edge = `set routing-options router-id 192.0.2.1
set routing-options autonomous-system 65001
set protocols bgp rpki-cache 127.0.0.1:3323
set protocols bgp group TRANSIT type external
set protocols bgp group TRANSIT neighbor 192.0.2.2 peer-as 65002
set protocols bgp group TRANSIT neighbor 2001:db8:1::2 peer-as 65002
set protocols bgp group TRANSIT import ROV
set policy-options policy-statement ROV term BAD from validation-state invalid
set policy-options policy-statement ROV term BAD then reject
set policy-options policy-statement ROV term GOOD from validation-state valid
set policy-options policy-statement ROV term GOOD then accept
set policy-options policy-statement ROV term OTHER from validation-state unknown
set policy-options policy-statement ROV term OTHER then accept
`

func renderEdge(t *testing.T) string {
	t.Helper()
	cfg, err := config.NewParser(strings.NewReader(edge)).Parse()
	if err != nil {
		t.Fatal(err)
	}
	if err = cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	m := model.FromLegacyConfig(cfg)
	if err = m.Validate(); err != nil {
		t.Fatal(err)
	}
	cloned := m.Clone()
	cloned.Protocols.BGP.RPKICache = "127.0.0.1:3324"
	if !engine.ComputeDiff(m, cloned).BGPChanged {
		t.Fatal("missed cache change")
	}
	round := m.Clone().ToLegacyConfig()
	if config.ToSetCommands(round) != config.ToSetCommands(cfg) {
		t.Fatal("lost RPKI configuration")
	}
	f, err := frr.GenerateFRRConfig(round)
	if err != nil {
		t.Fatal(err)
	}
	out, err := frr.GenerateFRRConfigFile(f)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestOriginValidation(t *testing.T) {
	out := renderEdge(t)
	for _, s := range []string{"rpki cache tcp 127.0.0.1 3323 preference 1", "neighbor 192.0.2.2 soft-reconfiguration inbound", "neighbor 192.0.2.2 route-map ROV in", "match rpki invalid", "match rpki valid", "match rpki notfound"} {
		if !strings.Contains(out, s) {
			t.Fatalf("missing %s in %s", s, out)
		}
	}
	for _, bad := range []string{strings.ReplaceAll(edge, "127.0.0.1:3323", "192.0.2.1:0"), strings.ReplaceAll(edge, "validation-state valid", "validation-state bogus"), strings.ReplaceAll(edge, "import ROV", "export ROV"), strings.ReplaceAll(edge, "set protocols bgp rpki-cache 127.0.0.1:3323\n", "")} {
		c, err := config.NewParser(strings.NewReader(bad)).Parse()
		if err == nil && c.Validate() == nil {
			t.Fatalf("accepted %s", bad)
		}
	}
}

func TestRPKILab(t *testing.T) {
	path := os.Getenv("ARCA_RPKI_LAB")
	if path == "" {
		t.Skip("set ARCA_RPKI_LAB to scripts/rpki-lab.py on a Linux FRR host")
	}
	if action := os.Getenv("ARCA_RPKI_ACTION"); action != "" {
		c, err := config.NewParser(strings.NewReader(edge)).Parse()
		if err != nil {
			t.Fatal(err)
		}
		f, err := frr.GenerateFRRConfig(c)
		if err != nil {
			t.Fatal(err)
		}
		switch action {
		case "apply":
			// Never write the host configuration from this helper.
			if _, err := os.Stat("/run/frr/arca-rpki-lab"); err != nil {
				t.Fatal(err)
			}
			content, err := frr.GenerateFRRConfigFile(f)
			if err != nil {
				t.Fatal(err)
			}
			if err := frr.NewFileApplier(nil).ApplyConfig(t.Context(), content, f); err != nil {
				t.Fatal(err)
			}
		case "refresh":
			if err := frr.RefreshOriginPolicies(t.Context(), f); err != nil {
				t.Fatal(err)
			}
		default:
			t.Fatal("unknown lab action")
		}
		return
	}
	if want := os.Getenv("ARCA_RPKI_EXPECT"); want != "" {
		got, err := frr.OriginValidation(t.Context(), os.Getenv("ARCA_RPKI_PREFIX"), 65002)
		if err != nil || got != want {
			t.Fatalf("validation = %s, %v; want %s", got, err, want)
		}
		return
	}
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("unshare", "--net", "--mount", "--propagation", "private", "--pid", "--fork", "--kill-child", "--mount-proc", "python3", path, bin)
	cmd.Stdin = strings.NewReader(edge)
	out, err := cmd.CombinedOutput()
	t.Log(string(out))
	if err != nil {
		t.Fatal(err)
	}
}
