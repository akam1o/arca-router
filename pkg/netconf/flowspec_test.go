package netconf

import (
	"strings"
	"testing"

	"github.com/akam1o/arca-router/internal/engine"
	"github.com/akam1o/arca-router/internal/model"
	"github.com/akam1o/arca-router/pkg/config"
)

func TestFlowSpecBinding(t *testing.T) {
	const base = `set routing-options autonomous-system 65001
set protocols bgp group FEED type external
set protocols bgp group FEED neighbor 192.0.2.2 peer-as 65002
set interfaces ge-0/0/0 unit 0 family inet address 198.51.100.1/24
set interfaces ge-0/0/0 unit 0 family inet filter input EDGE
set firewall family inet filter EDGE term rest then accept
`
	const binding = "set protocols bgp flowspec neighbor 192.0.2.2 input-interface ge-0/0/0"
	cfg, err := config.NewParser(strings.NewReader(base + binding + "\n")).Parse()
	if err != nil {
		t.Fatal(err)
	}
	m := model.FromLegacyConfig(cfg)
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"peer", "input"} {
		bad := m.Clone()
		if field == "peer" {
			bad.Protocols.BGP.FlowPeer = "192.0.2.9"
		} else {
			bad.Protocols.BGP.FlowInput = "ge-0/0/1"
		}
		if !engine.ComputeDiff(m, bad).BGPChanged || bad.Validate() == nil {
			t.Fatalf("invalid %s binding not detected", field)
		}
	}
	xml, err := ConfigToXML(m.Clone().ToLegacyConfig(), nil)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := XMLToConfig(xml, DefaultOpMerge)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(config.ToSetCommands(decoded), binding) {
		t.Fatalf("lost binding: %s", xml)
	}
}
