package frr

import (
	"strings"
	"testing"
)

func TestVPNLabelOwnership(t *testing.T) {
	installed, err := installedVPNLabels([]byte(`{
		"17":{"inLabel":17,"installed":true,"nexthops":[{"type":"LDP","outLabel":3,"installed":true,"interface":"ge0-0-0"}]},
		"81":{"inLabel":81,"installed":true,"nexthops":[{"type":"BGP","outLabel":3,"installed":true,"interface":"BLUE"}]},
		"83":{"inLabel":83,"installed":true,"nexthops":[{"type":"BGP","outLabel":3,"installed":true,"interface":"RED"}]}
	}`))
	if err != nil || len(installed) != 2 {
		t.Fatal(installed, err)
	}
	tables := map[string]VPNTable{"BLUE": {RD: "65000:100", ID: 100, Export: true}}
	const detail = `{"vrfName":"default","routes":{"routeDistinguishers":{"65000:100":{"2001:db8:1::/64":{"paths":[
		{"nhVrfName":"BLUE","valid":true,"sourced":true,"local":true,"bestpath":{"overall":true},"remoteLabel":81}
	]}}}}}`
	for _, bad := range []string{
		"{}\n",
		strings.Replace(detail, "65000:100", "65000:101", 1),
		strings.Replace(detail, "81", "83", 1),
		strings.Replace(detail, `"local":true`, `"local":false`, 1),
	} {
		s := VPNState{Labels: make(map[uint32]VPNLabel)}
		if err := s.addLocalLabels([]byte(bad), tables, installed, true); err != nil || len(s.Labels) != 0 {
			t.Fatal("accepted mismatched label", s, err)
		}
	}
	s := VPNState{Labels: make(map[uint32]VPNLabel)}
	if err := s.addLocalLabels([]byte(detail), tables, installed, true); err != nil || s.Labels[81] != (VPNLabel{100, true}) {
		t.Fatal(s, err)
	}
	if err := s.addLocalLabels([]byte(detail), tables, installed, false); err == nil {
		t.Fatal("accepted ambiguous label family")
	}
}

func TestVPNv6ResolvedPath(t *testing.T) {
	const rib = `{"2001:db8:3::/64":[{"prefix":"2001:db8:3::/64","protocol":"bgp","vrfName":"BLUE","selected":true,"failed":true,"table":100,"nexthops":[
		{"ip":"::ffff:192.0.2.3","vrf":"default","active":true,"recursive":true,"labels":[81]},
		{"ip":"10.0.12.2","interfaceName":"ge0-0-0","resolver":true,"vrf":"default","active":true,"labels":[17,81]}]}]}`
	paths, err := vpnPaths([]byte(rib), "BLUE", 100)
	if err != nil || len(paths) != 1 || paths[0].Transport != 17 || paths[0].Service != 81 || paths[0].NextHop.String() != "10.0.12.2" {
		t.Fatal(paths, err)
	}
	for _, bad := range []string{
		strings.Replace(rib, "BLUE", "RED", 1),
		strings.Replace(rib, "100", "101", 1),
		strings.Replace(rib, `"selected":true`, `"selected":false`, 1),
		strings.Replace(rib, "17,81", "17,3", 1),
		strings.Replace(rib, `"resolver":true`, `"resolver":false`, 1),
	} {
		if paths, err := vpnPaths([]byte(bad), "BLUE", 100); err != nil || len(paths) != 0 {
			t.Fatal(paths, err)
		}
	}
}
