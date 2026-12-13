package frr

import (
	"strings"
	"testing"
)

func TestFlowSpecSnapshot(t *testing.T) {
	const snapshot = `{"vrfName":"default","totalRoutes":1,"routes":{"to 203.0.113.3/32 from 192.0.2.0/24 proto = 17  dstp = 443 /18":{"paths":[{"valid":true,"bestpath":{"overall":true},"extendedCommunity":{"string":"FS:rate 0.000000"},"peer":{"peerId":"192.0.2.2"}}]}}}`
	read := func(s string, want int) {
		t.Helper()
		terms, err := decodeFlowSpec([]byte(s), "192.0.2.2")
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
