package frr

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestFlowRatePrecedenceAndLimit(t *testing.T) {
	routes := map[string]json.RawMessage{}
	add := func(key string) {
		routes[key] = json.RawMessage(`{"paths":[{"valid":true,"bestpath":{"overall":true},"peer":{"peerId":"192.0.2.2"},"extendedCommunity":{"string":"FS:rate 8000.000000"}}]}`)
	}
	parse := func() (FlowSpec, error) {
		data, err := json.Marshal(map[string]any{"routes": routes, "vrfName": "default", "totalRoutes": len(routes)})
		if err != nil {
			t.Fatal(err)
		}
		return decodeFlowSpec(data, "192.0.2.2")
	}
	add("to 203.0.113.0/24/5")
	add("to 203.0.113.8/32/6")
	add("to 203.0.113.8/32 from 192.0.2.0/24/11")
	add("to 203.0.113.8/32 from 192.0.2.0/24 proto = 6 dstp = 80 /17")
	got, err := parse()
	if err != nil || len(got.Rates) != 4 || got.Rates[0].Match.DestinationPort != "80" || got.Rates[1].Match.Source == "" || got.Rates[2].Match.Destination != "203.0.113.8/32" || got.Rates[3].Match.Destination != "203.0.113.0/24" {
		t.Fatalf("wrong rate order: %+v %v", got, err)
	}
	for i := 0; i < 29; i++ {
		add(fmt.Sprintf("to 198.51.100.%d/32/6", i))
	}
	if _, err := parse(); err == nil {
		t.Fatal("accepted oversized rate chain")
	}
}

func TestFlowSpecSnapshot(t *testing.T) {
	const snapshot = `{"vrfName":"default","totalRoutes":1,"routes":{"to 203.0.113.3/32 from 192.0.2.0/24 proto = 17  dstp = 443 /18":{"paths":[{"valid":true,"bestpath":{"overall":true},"extendedCommunity":{"string":"FS:rate 0.000000"},"peer":{"peerId":"192.0.2.2"}}]}}}`
	read := func(s string, want int) {
		t.Helper()
		snapshot, err := decodeFlowSpec([]byte(s), "192.0.2.2")
		terms := snapshot.Discards
		if err != nil || len(terms) != want {
			t.Fatalf("decode %s: %+v %v", s, terms, err)
		}
		if want == 1 {
			r := terms[0]
			if r.Action != "discard" || r.Destination != "203.0.113.3/32" || r.Source != "192.0.2.0/24" || r.Protocol != "udp" || r.DestinationPort != "443" {
				t.Fatalf("widened match: %+v", r)
			}
		}
	}
	read(snapshot, 1)
	for rate, want := range map[string]uint32{"8000.000000": 64, "125124.000000": 1000, "7999.000000": 0, "NaN": 0, "100000.000000 FS:mark 1": 0, "12500000001.000000": 0} {
		got, err := decodeFlowSpec([]byte(strings.Replace(snapshot, "0.000000", rate, 1)), "192.0.2.2")
		if err != nil || len(got.Discards) != 0 || (want == 0 && len(got.Rates) != 0) || (want != 0 && (len(got.Rates) != 1 || got.Rates[0].Kbps != want)) {
			t.Fatalf("rate %s: %+v %v", rate, got, err)
		}
	}
	read(`{"vrfName":"default","totalRoutes":0,"routes":{}}`, 0)
	for old, next := range map[string]string{"192.0.2.2": "192.0.2.4", "overall\":true": "overall\":false", "valid\":true": "valid\":false", "0.000000": "123.000000", "dstp =": "dstp >", "/18": "/19", "proto = 17": "proto = 1"} {
		read(strings.Replace(snapshot, old, next, 1), 0)
	}
	for _, bad := range []string{`{}`, `{"vrfName":"default","totalRoutes":1,"routes":{}}`, snapshot[:len(snapshot)-2]} {
		if _, err := decodeFlowSpec([]byte(bad), "192.0.2.2"); err == nil {
			t.Errorf("accepted incomplete snapshot %s", bad)
		}
	}
}
