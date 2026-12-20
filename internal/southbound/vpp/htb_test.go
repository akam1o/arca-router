package vpp

import (
	"errors"
	"slices"
	"testing"

	"github.com/akam1o/arca-router/pkg/config"
	pkgvpp "github.com/akam1o/arca-router/pkg/vpp"
)

func TestHTBPolicies(t *testing.T) {
	profile := pkgvpp.QoSProfile{ShapingRate: 8_000_000}
	if plan := htbPlan(profile); plan != (htbPolicy{}) {
		t.Fatalf("unmanaged scheduler requested HTB: %+v", plan)
	}
	profile.SchedulerMap = config.LinuxHTBEF
	if plan := htbPlan(profile); plan != (htbPolicy{8_000_000, 2_000_000, 2_000_000, 0xb8}) {
		t.Fatalf("EF allocation: %+v", plan)
	}
	profile.SchedulerMap = config.LinuxHTB
	profile.HTBClasses = config.HTBClasses{PriorityDSCP: "34", PriorityRate: 3_000_000, DefaultRate: 1_000_000}
	if plan := htbPlan(profile); plan != (htbPolicy{8_000_000, 3_000_000, 1_000_000, 0x88}) {
		t.Fatalf("custom allocation: %+v", plan)
	}
}

func TestDebian12HTBClasses(t *testing.T) {
	const dump = `class htb a7ca:1 root rate 1Gbit ceil 1Gbit burst 1600b
class htb a7ca:10 parent a7ca:1 leaf a710: prio 0 rate 250Mbit ceil 1Gbit burst 1600b
class fq_codel a710:1 parent a710:
class htb a7ca:20 parent a7ca:1 leaf a720: prio 7 rate 800Kbit ceil 1Gbit burst 1600b
class fq_codel a720:2 parent a720:`
	var rows []htbClass
	if err := parseTextClasses(dump, &rows); err != nil {
		t.Fatal(err)
	}
	want := []htbClass{
		{Class: "htb", Handle: "a7ca:1", Root: true, Rate: 125_000_000, Ceil: 125_000_000},
		{Class: "htb", Handle: "a7ca:10", Parent: "a7ca:1", Rate: 31_250_000, Ceil: 125_000_000},
		{Class: "htb", Handle: "a7ca:20", Parent: "a7ca:1", Rate: 100_000, Ceil: 125_000_000, Prio: 7},
	}
	if !slices.Equal(rows, want) {
		t.Fatalf("classes in bytes/s: %+v", rows)
	}
	for _, extra := range []string{
		"class htb 1:1 root rate 1Gbit ceil 1Gbit burst 1600b",
		"class htb a7ca:10 parent a7ca:1 leaf a710: prio 3 rate 1Mbit ceil 1Gbit burst 1600b",
		"class fq_codel ffff:1 parent ffff:",
	} {
		var got []htbClass
		if err := parseTextClasses(dump+"\n"+extra, &got); !errors.Is(err, errForeignHTB) {
			t.Errorf("unexpected class %q: %v", extra, err)
		}
	}
}
