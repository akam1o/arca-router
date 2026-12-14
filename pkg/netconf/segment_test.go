package netconf

import (
	"reflect"
	"strings"
	"testing"

	"github.com/akam1o/arca-router/pkg/config"
)

func TestSegmentXML(t *testing.T) {
	input := `set protocols segment-routing locator 2001:db8:100::/48
set protocols segment-routing local-sid 2001:db8:100::4 behavior end.dt6
set protocols segment-routing local-label 16004 lookup-inet
set protocols segment-routing local-label 16003 interface ge-0/0/0 next-hop 10.0.34.2 out-label pop
set protocols segment-routing policy PATH binding-sid 24001 segment-list 16003 16004
set protocols segment-routing steering 192.0.2.0/24 policy PATH
`
	cfg, err := config.NewParser(strings.NewReader(input)).Parse()
	if err != nil {
		t.Fatal(err)
	}
	data, err := ConfigToXML(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := XMLToConfig(data, DefaultOpMerge)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Protocols.SegmentRouting, cfg.Protocols.SegmentRouting) {
		t.Fatalf("lost paths: %s", data)
	}
	edit, err := XMLToConfig([]byte(`<config><protocols xmlns="`+ArcaConfigNS+`"><segment-routing><policy><name>PATH</name><binding-sid>24002</binding-sid><segment>16003</segment><segment>16005</segment></policy></segment-routing></protocols></config>`), DefaultOpMerge)
	if err != nil {
		t.Fatal(err)
	}
	merged, err := ApplyConfigEdit(got, edit, DefaultOpMerge)
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Replace(input, "24001 segment-list 16003 16004", "24002 segment-list 16003 16005", 1)
	if !strings.Contains(config.ToSetCommands(merged), want) {
		t.Fatalf("incorrect keyed replacement: %s", config.ToSetCommands(merged))
	}
}
