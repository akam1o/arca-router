package main

import (
	"net/netip"
	"testing"

	"github.com/akam1o/arca-router/internal/ipfix"
)

func TestTalkersSeparateOverlappingSources(t *testing.T) {
	table := talkerTable{}
	bindings := map[uint32]string{3: "BLUE"}
	r := ipfix.Record{Domain: 1, Ingress: 3, Source: netip.MustParseAddr("192.0.2.2"), Packets: 1, Octets: 100}
	add := func(r ipfix.Record) {
		t.Helper()
		if err := table.add(r, bindings); err != nil {
			t.Fatal(err)
		}
	}
	add(r)
	add(r)
	r.Source = netip.MustParseAddr("192.0.2.1")
	r.Octets = 150
	add(r)
	r.HasVRF = true
	add(r)
	r.Domain = 2
	add(r)
	r.Ingress = 4
	add(r)
	keys := table.ranked()
	if len(keys) != 5 || keys[0].vrf != "0" || keys[1].vrf != "BLUE" || keys[1].source.String() != "192.0.2.2" || table[keys[1]] != (volume{2, 200}) {
		t.Fatal(keys, table)
	}
}
