package config

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestTrafficManagementConfig(t *testing.T) {
	const text = `set interfaces ge-0/0/0 unit 0 family inet address 192.0.2.1/24
set forwarding-options ipfix source-address 192.0.2.1
set forwarding-options ipfix collector-address 192.0.2.2
set forwarding-options ipfix interface ge-0/0/0
set interfaces ge-0/0/3 unit 0 family inet6 address 2001:db8:3::1/64
set interfaces ge-0/0/4 unit 0 family inet address 198.51.100.1/24
set interfaces ge-0/0/4 unit 0 family inet6 address 2001:db8:4::1/64
set forwarding-options ipfix interface ge-0/0/3 family inet6
set forwarding-options ipfix interface ge-0/0/4 family dual
set class-of-service traffic-control-profile WAN policing-rate 1000000
set class-of-service traffic-control-profile WAN burst-size 16000
set class-of-service traffic-control-profile WAN mark-dscp 0
set class-of-service interfaces ge-0/0/0 output-traffic-control-profile WAN
`
	cfg, err := NewParser(strings.NewReader(text)).Parse()
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	if cfg.IPFIX.Port != 4739 || cfg.ClassOfService.TrafficControlProfiles["WAN"].MarkDSCP != "0" {
		t.Fatal("incorrect defaults")
	}
	assertSetCommandRoundTrip(t, cfg)
	for _, bad := range []string{
		"set forwarding-options ipfix source-address 192.0.2.10",
		"set forwarding-options ipfix collector-address 224.0.0.1",
		"set forwarding-options ipfix collector-port 65536",
		"set forwarding-options ipfix interface ge-0/0/2",
		"set forwarding-options ipfix interface ge-0/0/3 family dual",
		"set forwarding-options ipfix interface ge-0/0/0 family inet6",
		"set forwarding-options ipfix interface ge-0/0/4 family unknown",
		"set class-of-service traffic-control-profile WAN policing-rate 1000001",
		"set class-of-service traffic-control-profile WAN burst-size 32",
		"set class-of-service traffic-control-profile WAN mark-dscp 64",
		"set interfaces ge-0/0/1 unit 0 vlan-id 42\nset interfaces ge-0/0/1 unit 0 family inet address 198.51.100.1/24\nset class-of-service interfaces ge-0/0/1 output-traffic-control-profile WAN",
	} {
		if c, e := NewParser(strings.NewReader(text + bad + "\n")).Parse(); e == nil && c.Validate() == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

func TestIPFIXLegacySnapshot(t *testing.T) {
	var f IPFIX
	if err := json.Unmarshal([]byte(`{"interface":"ge-0/0/0","collector-port":4740}`), &f); err != nil {
		t.Fatal(err)
	}
	copy := f.Clone()
	copy.Interfaces["ge-0/0/0"] = "dual"
	if f.Interfaces["ge-0/0/0"] != "inet" || f.Port != 4740 {
		t.Fatal(f)
	}
}

func TestHTBProfile(t *testing.T) {
	const base = `set interfaces ge-0/0/1 unit 0 family inet address 192.0.2.1/24
set class-of-service interfaces ge-0/0/1 output-traffic-control-profile WAN
set class-of-service traffic-control-profile WAN scheduler-map linux-htb-ef
`
	const rate = "set class-of-service traffic-control-profile WAN shaping-rate "
	for _, bad := range []string{"", rate + "999000", rate + "1000001", rate + "1000001000", rate + "4000000\nset class-of-service traffic-control-profile WAN policing-rate 2000000\nset class-of-service traffic-control-profile WAN burst-size 16000", rate + "4000000\nset interfaces ge-0/0/1 unit 0 vlan-id 20"} {
		cfg, err := NewParser(strings.NewReader(base + bad + "\n")).Parse()
		if err == nil && cfg.Validate() == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	cfg, err := NewParser(strings.NewReader(base + rate + "4000000\n")).Parse()
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	assertSetCommandRoundTrip(t, cfg)
}

func TestCustomHTBClasses(t *testing.T) {
	const profile = `set class-of-service traffic-control-profile EDGE scheduler-map linux-htb
set class-of-service traffic-control-profile EDGE shaping-rate 4000000
set class-of-service traffic-control-profile EDGE priority-rate 1600000
set class-of-service traffic-control-profile EDGE default-rate 1200000
set class-of-service traffic-control-profile EDGE priority-dscp 0
`
	cfg, err := NewParser(strings.NewReader(profile)).Parse()
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	assertSetCommandRoundTrip(t, cfg)
	for _, bad := range []string{"priority-dscp 64", "priority-rate 3000000", "default-rate 63000", "priority-rate 1000001", "scheduler-map linux-htb-ef"} {
		c, e := NewParser(strings.NewReader(profile + "set class-of-service traffic-control-profile EDGE " + bad + "\n")).Parse()
		if e == nil && c.Validate() == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}
