package vpp

import (
	"encoding/json"
	"net/netip"
	"strings"
	"testing"
)

func TestVRRPMirrorOwnership(t *testing.T) {
	// iproute2 6.1 omits pref when show is scoped to that preference.
	const dump = `[{"protocol":"arp","kind":"flower","chain":0},
	{"protocol":"arp","kind":"flower","chain":0,"options":{
	"handle":2815033354,"keys":{"eth_type":"arp","arp_tip":"10.42.1.1","arp_op":"request"},
	"skip_hw":true,"not_in_hw":true,"actions":[{"order":1,"kind":"mirred",
	"mirred_action":"mirror","direction":"ingress","to_dev":"ge0-0-0",
	"control_action":{"type":"pipe"},"index":1,"ref":1,"bind":1}]}}]`
	a := vrrpAccess{tap: "ge0-0-0", vrid: 10, vip: netip.MustParseAddr("10.42.1.1")}
	for _, tc := range []struct {
		name, before, after string
	}{
		{"owned", "", ""},
		{"other handle", "2815033354", "2815033355"},
		{"different VIP", "10.42.1.1", "10.42.1.2"},
		{"other target", "ge0-0-0", "ge0-0-1"},
		{"other chain", `"chain":0`, `"chain":1`},
		{"extra selector", `"arp_op"`, `"arp_sip":"10.42.1.2","arp_op"`},
		{"redirect", "mirror", "redirect"},
		{"drop", "pipe", "drop"},
		{"egress", "ingress", "egress"},
		{"hardware", "true", "false"},
		{"shared priority", `}]}}]`, `}]}},{"protocol":"arp","kind":"flower","options":{"handle":2}}]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var rows []arpFilter
			if err := json.Unmarshal([]byte(strings.ReplaceAll(dump, tc.before, tc.after)), &rows); err != nil {
				t.Fatal(err)
			}
			if a.owns(rows) != (tc.name == "owned") {
				t.Fatalf("unexpected ownership for %s", tc.name)
			}
		})
	}
}
