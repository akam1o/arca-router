package netconf

import (
	"strings"
	"testing"

	"github.com/akam1o/arca-router/pkg/config"
)

func TestRPKICacheMerge(t *testing.T) {
	base, err := config.NewParser(strings.NewReader(`set protocols bgp rpki-cache 192.0.2.1:3323
set protocols bgp group WAN type external
set protocols bgp group WAN neighbor 192.0.2.2 peer-as 65002
`)).Parse()
	if err != nil {
		t.Fatal(err)
	}
	edit, err := XMLToConfig([]byte(`<config><protocols xmlns="`+ArcaConfigNS+`"><bgp><rpki-cache>127.0.0.1:3323</rpki-cache></bgp></protocols></config>`), DefaultOpMerge)
	if err != nil {
		t.Fatal(err)
	}
	next, err := ApplyConfigEdit(base, edit, DefaultOpMerge)
	if err != nil {
		t.Fatal(err)
	}
	data, err := ConfigToXML(next, nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := XMLToConfig(data, DefaultOpMerge)
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Replace(config.ToSetCommands(base), "192.0.2.1:3323", "127.0.0.1:3323", 1)
	if base.Protocols.BGP.RPKICache != "192.0.2.1:3323" || config.ToSetCommands(got) != want {
		t.Fatalf("cache update changed base or lost peers: %s", data)
	}
}
