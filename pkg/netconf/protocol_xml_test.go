package netconf

import (
	"bytes"
	"strings"
	"testing"
)

func TestProtocolXMLRoundTrip(t *testing.T) {
	const input = `<config>
	<routing-instances><instance><name>blue</name><instance-type>vrf</instance-type>
	<route-distinguisher>65000:10</route-distinguisher><vrf-target>target:65000:10</vrf-target>
	<vrf-import>customer-in</vrf-import><vrf-export>customer-out</vrf-export><interface>eth0</interface>
	</instance></routing-instances>
	<protocols>
	<bfd><profile><name>fast</name><echo-mode>true</echo-mode><receive-interval>100</receive-interval><transmit-interval>150</transmit-interval></profile>
	<peer><address>192.0.2.2</address><local-address>192.0.2.1</local-address><vrf>blue</vrf><multihop>true</multihop><passive-mode>true</passive-mode><shutdown>true</shutdown></peer></bfd>
	<bgp><group><name>transit</name><type>external</type><inet-vpn>true</inet-vpn><inet6-vpn>true</inet6-vpn>
	<import>upstream-in</import><export>upstream-out</export>
	<neighbor><ip>198.51.100.2</ip><peer-as>4200000000</peer-as><description>A &amp; B</description>
	<local-address>198.51.100.1</local-address><bfd>true</bfd><bfd-profile>fast</bfd-profile></neighbor></group></bgp>
	<evpn><vni><id>5000</id><type>l2</type><bridge-domain>bd10</bridge-domain>
	<routing-instance>blue</routing-instance><gateway-address>10.0.0.1/24</gateway-address><gateway-address-v6>2001:db8::1/64</gateway-address-v6>
	<source-interface>lo0</source-interface><source-address>192.0.2.10</source-address>
	<esi>00:01:02:03:04:05:06:07:08:09</esi><redundancy-mode>all-active</redundancy-mode>
	<vrf-target-import>target:65000:11</vrf-target-import><vrf-target-export>target:65000:12</vrf-target-export>
	</vni></evpn>
	</protocols></config>`
	cfg, err := XMLToConfig([]byte(input), DefaultOpReplace)
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateConfig(cfg); err != nil {
		t.Fatal(err)
	}
	data, err := ConfigToXML(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Every leaf must survive even the first conversion, including escaped text.
	for _, line := range strings.Split(strings.ReplaceAll(input, "><", ">\n<"), "\n") {
		line = strings.TrimSpace(line)
		if strings.Contains(line, "</") && !strings.HasPrefix(line, "</") && !bytes.Contains(data, []byte(line)) {
			t.Errorf("lost %s", line)
		}
	}
	round, err := XMLToConfig(data, DefaultOpReplace)
	if err != nil {
		t.Fatal(err)
	}
	again, err := ConfigToXML(round, nil)
	if err != nil || !bytes.Equal(data, again) {
		t.Fatalf("unstable protocol XML: %v\n%s", err, again)
	}
}
