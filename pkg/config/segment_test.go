package config_test

import (
	"strings"
	"testing"

	"github.com/akam1o/arca-router/internal/engine"
	"github.com/akam1o/arca-router/internal/model"
	"github.com/akam1o/arca-router/pkg/config"
)

const segments = `set interfaces ge-0/0/0 unit 0 family inet address 10.0.13.1/24
set interfaces ge-0/0/0 unit 0 family inet6 address 2001:db8:13::1/64
set protocols mpls interface ge-0/0/0
set protocols segment-routing locator 2001:db8:100::/48
set protocols segment-routing local-sid 2001:db8:100::1 behavior end
set protocols segment-routing local-label 16003 interface ge-0/0/0 next-hop 10.0.13.2 out-label 16003
set protocols segment-routing policy BLUE binding-sid 24001 segment-list 16003 16004
set protocols segment-routing policy GREEN binding-sid 2001:db8:100::10 source 2001:db8:13::1 segment-list 2001:db8:300::1 2001:db8:400::1
set protocols segment-routing steering 10.0.46.130/32 policy BLUE
set protocols segment-routing steering 2001:db8:46::130/128 policy GREEN
`

func TestSegmentRouting(t *testing.T) {
	cfg, err := config.NewParser(strings.NewReader(segments)).Parse()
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
	other := m.Clone()
	other.Protocols.SegmentRouting.Policies[0].Segments[1] = "16005"
	if d := engine.ComputeDiff(m, other); !d.HasChanges() || !d.SegmentRoutingChanged {
		t.Fatal("missed segment change")
	}
	if got := config.ToSetCommands(m.ToLegacyConfig()); !strings.Contains(got, segments[strings.Index(segments, "set protocols segment-routing"):]) {
		t.Fatal(got)
	}
}

func TestRejectInvalidSegments(t *testing.T) {
	for _, tc := range [][2]string{
		{"2001:db8:46::130/128", "2001:db8:300::/48"},
		{"300::1 2001:db8:400::1", "300::1 2001:db8:300::1"},
		{"300::1 2001:db8:400::1", "300::1 2001:db8:301::1 2001:db8:302::1 2001:db8:303::1 2001:db8:400::1"},
		{"24001", "16003"}, {"24001", "1048576"}, {"16003 16004", "16003 3"},
		{"16003 16004", "16004 16003"}, {"10.0.13.2", "10.0.14.2"},
		{"behavior end", "behavior end.dx2"}, {"100::1 behavior", "101::1 behavior"},
		{"100::10 source", "100::1 source"}, {"source 2001:db8:13::1", "source 2001:db8:13::2"},
		{"300::1 2001:db8:400::1", "100::10"}, {"policy GREEN\n", "policy BLUE\n"},
		{"10.0.46.130/32", "10.0.46.130/24"}, {"segment-list 16003 16004", "segment-list"},
		{"16003 16004", "16003" + strings.Repeat(" 16004", 16)},
	} {
		input := strings.Replace(segments, tc[0], tc[1], 1)
		cfg, err := config.NewParser(strings.NewReader(input)).Parse()
		if err == nil && cfg.Validate() == nil {
			t.Errorf("accepted replacement %q -> %q", tc[0], tc[1])
		}
	}
}
