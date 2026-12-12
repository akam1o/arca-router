package frr

import (
	"net/netip"
	"strings"
	"testing"
)

func TestDualStackECMP(t *testing.T) {
	show := func(cmd string) ([]byte, error) {
		switch cmd {
		case "show evpn vni 20010 json":
			return []byte(`{"vni":20010,"type":"L3","tenantVrf":"BLUE","localVtepIp":"10.0.13.1","sviIntf":"br10","state":"Up","routerMac":"02:00:00:00:30:01"}`), nil
		case "show evpn rmac vni 20010 json":
			return []byte(`{"numRmacs":2,"02:00:00:00:30:02":{"routerMac":"02:00:00:00:30:02","vtepIp":"10.0.13.2"},"02:00:00:00:30:03":{"routerMac":"02:00:00:00:30:03","vtepIp":"10.0.14.2"}}`), nil
		case "show ip route vrf BLUE json":
			return []byte(`{"172.24.0.1/32":[{"prefix":"172.24.0.1/32","protocol":"bgp","selected":true,"installed":true,"table":10,"vrfName":"BLUE","nexthops":[{"ip":"10.0.13.2","interfaceName":"br10","active":true,"fib":true},{"ip":"10.0.14.2","interfaceName":"br10","active":true,"fib":true}]}]}`), nil
		case "show ipv6 route vrf BLUE json":
			return []byte(`{"2001:db8:2::/64":[{"prefix":"2001:db8:2::/64","protocol":"bgp","selected":true,"installed":true,"table":10,"vrfName":"BLUE","nexthops":[{"ip":"::ffff:a00:d02","interfaceName":"br10","active":true,"fib":true}]}]}`), nil
		}
		t.Fatal(cmd)
		return nil, nil
	}
	got, err := QueryL3VNI(20010, netip.MustParseAddr("10.0.13.1"), "BLUE", 10, show, true)
	if err != nil || len(got.Routes[netip.MustParsePrefix("172.24.0.1/32")]) != 2 || !got.Routes[netip.MustParsePrefix("2001:db8:2::/64")][netip.MustParseAddr("::ffff:10.0.13.2")] {
		t.Fatalf("%+v: %v", got, err)
	}
}

func TestL3VNIJoin(t *testing.T) {
	const info = `{"vni":20010,"type":"L3","tenantVrf":"BLUE","localVtepIp":"10.0.13.1","sviIntf":"br10","state":"Up","routerMac":"02:00:00:00:30:01"}`
	const macs = `{"numRmacs":1,"02:00:00:00:30:02":{"routerMac":"02:00:00:00:30:02","vtepIp":"10.0.13.2"}}`
	const rib = `{"172.23.2.0/24":[{"prefix":"172.23.2.0/24","protocol":"bgp","selected":true,"installed":true,"table":10,"vrfName":"BLUE","nexthops":[{"ip":"10.0.13.2","interfaceName":"br10","active":true,"fib":true}]}]}`
	for _, tc := range []struct {
		name, vni, routers, routes string
		want                       int
	}{
		{"10.x", info, macs, rib, 1},
		{"8.4", strings.ReplaceAll(info, "tenantVrf", "vrf"), macs, rib, 1},
		{"wrong VRF", info, macs, strings.ReplaceAll(rib, "BLUE", "RED"), -1},
		{"wrong table", info, macs, strings.ReplaceAll(rib, `"table":10`, `"table":11`), -1},
		{"ordinary BGP", info, macs, strings.ReplaceAll(rib, "br10", "eth0"), 0},
		{"missing RMAC", info, `{"numRmacs":0}`, rib, -1},
		{"empty RMAC with active path", info, "", rib, -1},
		{"drained", info, "", strings.ReplaceAll(rib, "bgp", "connected"), 0},
		{"partial", info, macs, `{}`, -1},
		{"withdraw", info, `{"numRmacs":0}`, strings.ReplaceAll(rib, "bgp", "connected"), 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state, err := QueryL3VNI(20010, netip.MustParseAddr("10.0.13.1"), "BLUE", 10, func(cmd string) ([]byte, error) {
				return []byte(map[string]string{"show evpn vni 20010 json": tc.vni, "show evpn rmac vni 20010 json": tc.routers, "show ip route vrf BLUE json": tc.routes}[cmd]), nil
			}, false)
			if tc.want < 0 {
				if err == nil {
					t.Fatal("accepted inconsistent snapshot")
				}
				return
			}
			if err != nil || len(state.Routes) != tc.want || len(state.Peers) != tc.want {
				t.Fatalf("%+v: %v", state, err)
			}
			if tc.want == 1 && !state.Routes[netip.MustParsePrefix("172.23.2.0/24")][netip.MustParseAddr("10.0.13.2")] {
				t.Fatal(state)
			}
		})
	}
}
