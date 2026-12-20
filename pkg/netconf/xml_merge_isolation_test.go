package netconf

import (
	"bytes"
	"strings"
	"testing"

	"github.com/akam1o/arca-router/pkg/config"
)

func TestConfigAndOperationalXPathScope(t *testing.T) {
	parse := func(expr string) *XPathFilter {
		t.Helper()
		f, err := ParseXPathFilter(expr)
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	port := &config.Interface{Description: "uplink"}
	state := &InterfaceOperationalState{AdminStatus: "up", OperStatus: "down", MAC: "02:00:00:00:00:01", QoSProfile: "wan", IPv4TableID: 7, IPv6TableID: 9}
	for key, value := range map[string]string{"admin-status": "up", "oper-status": "down", "phys-address": state.MAC, "qos-profile": "wan", "ipv4-table-id": "7", "ipv6-table-id": "9"} {
		f := parse("/interfaces/interface[description='uplink'][" + key + "='" + value + "']")
		if interfaceMatchesXPathPredicates(f, "eth0", port) || !interfaceStateMatchesXPathPredicates(f, "eth0", port, state) || interfaceStateMatchesXPathPredicates(f, "eth0", port, nil) {
			t.Errorf("state predicate %s", key)
		}
	}
	route := &config.StaticRoute{Prefix: "192.0.2.0/24", NextHop: "198.51.100.1", BFD: true, BFDProfile: "fast", BFDSource: "198.51.100.2", BFDMultihop: true}
	for _, base := range []string{"/routing/static-routes/route", "/routing-options/static/route"} {
		for key, value := range map[string]string{"bfd": "true", "bfd-profile": "fast", "bfd-source": route.BFDSource, "bfd-multihop": "true", "next-hop": route.NextHop} {
			f := parse(base + "[" + key + "='" + value + "']")
			if !staticRouteMatchesXPathPredicates(f, route) || staticRouteMatchesXPathPredicates(f, &config.StaticRoute{}) || staticRouteMatchesXPathPredicates(f, nil) {
				t.Errorf("route predicate %s %s", base, key)
			}
		}
	}
}

func TestMergePreservesOriginalXML(t *testing.T) {
	for _, tc := range []struct{ name, body, old, new string }{
		{"system", `<system><host-name>edge-VALUE</host-name><services><web-ui><port>800VALUE</port></web-ui></services></system>`, "1", "2"},
		{"interface", `<interfaces><interface><name>ae0</name><description>A &amp; B VALUE</description><unit><name>7</name><vlan-id>10VALUE</vlan-id><family><name>inet</name><input>filterVALUE</input><output>outVALUE</output><address>192.0.2.VALUE/24</address></family></unit></interface></interfaces>`, "1", "2"},
		{"routing", `<routing><router-id>192.0.2.VALUE</router-id><autonomous-system>6500VALUE</autonomous-system></routing><routing-instances><instance><name>blue</name><instance-type>vrf</instance-type><route-distinguisher>65000:VALUE</route-distinguisher></instance></routing-instances>`, "1", "2"},
		{"security", `<security><netconf><ssh><port>830VALUE</port></ssh></netconf><rate-limit><per-ip>VALUE</per-ip><per-user>10</per-user></rate-limit></security>`, "1", "2"},
		{"core", `<protocols><isis><net>49.0001.0000.0000.000VALUE.00</net><interface>ethVALUE</interface></isis><ldp><transport-address>192.0.2.VALUE</transport-address><interface>ethVALUE</interface></ldp><mpls><interface>ethVALUE</interface></mpls></protocols>`, "1", "2"},
		{"segments", `<protocols><segment-routing><locator>2001:db8:VALUE::/48</locator><local-sid><address>2001:db8:1::1</address><behavior>end</behavior></local-sid><local-label><label>16001</label><interface>ethVALUE</interface></local-label><policy><name>fast</name><binding-sid>17000</binding-sid><segment>1600VALUE</segment></policy><steering><prefix>192.0.2.0/24</prefix><policy>fast</policy></steering></segment-routing></protocols>`, "1", "2"},
		{"ospf", `<protocols><ospf><router-id>192.0.2.VALUE</router-id><area><name>0.0.0.0</name><interface><name>eth0</name><metric>VALUE</metric><priority>0</priority></interface></area></ospf><ospf3><router-id>192.0.2.VALUE</router-id></ospf3></protocols>`, "1", "2"},
		{"bfd", `<protocols><bfd><profile><name>fast</name><detect-multiplier>VALUE</detect-multiplier></profile><peer><address>192.0.2.1</address><profile>fast</profile><interface>ethVALUE</interface></peer></bfd></protocols>`, "3", "4"},
		{"evpn", `<protocols><evpn><vni><id>5000</id><type>l2</type><vlan-id>10VALUE</vlan-id><inner-vlan-id>20VALUE</inner-vlan-id><access-interface>ethVALUE</access-interface><df-preference>VALUE</df-preference></vni></evpn></protocols>`, "1", "2"},
		{"bgp", `<protocols><bgp><flowspec-peer>192.0.2.VALUE</flowspec-peer><flowspec-input>ethVALUE</flowspec-input><rpki-cache>192.0.2.VALUE:3323</rpki-cache><group><name>upstream</name><type>external</type><neighbor><ip>192.0.2.1</ip><peer-as>6500VALUE</peer-as></neighbor></group></bgp></protocols>`, "1", "2"},
		{"qos", `<class-of-service><forwarding-classes><forwarding-class><name>voice</name><queue>VALUE</queue></forwarding-class></forwarding-classes><traffic-control-profiles><traffic-control-profile><name>edge</name><policing-rate>VALUE000000</policing-rate><burst-size>VALUE0000</burst-size><mark-dscp>VALUE</mark-dscp></traffic-control-profile></traffic-control-profiles><interfaces><interface><name>eth0</name><output-traffic-control-profile>edge</output-traffic-control-profile></interface></interfaces></class-of-service>`, "1", "2"},
		{"firewall", `<firewall><filter><name>edge</name><family>inet</family><term><name>termVALUE</name><action>discard</action></term></filter></firewall>`, "1", "2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parse := func(val string) *config.Config {
				t.Helper()
				cfg, err := XMLToConfig([]byte("<config>"+strings.ReplaceAll(tc.body, "VALUE", val)+"</config>"), DefaultOpMerge)
				if err != nil {
					t.Fatal(err)
				}
				return cfg
			}
			xml := func(cfg *config.Config) []byte {
				t.Helper()
				data, err := ConfigToXML(cfg, nil)
				if err != nil {
					t.Fatal(err)
				}
				return data
			}
			base, edit := parse(tc.old), parse(tc.new)
			before := xml(base)
			merged, err := ApplyConfigEdit(base, edit, DefaultOpMerge)
			if err != nil {
				t.Fatal(err)
			}
			after := xml(merged)
			if bytes.Equal(after, before) {
				t.Fatalf("edit missing: %s", after)
			}
			if !bytes.Equal(xml(base), before) {
				t.Error("merge mutated original configuration")
			}
			round, err := XMLToConfig(after, DefaultOpMerge)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(xml(round), after) {
				t.Fatalf("unstable XML: %s", after)
			}
		})
	}
}
