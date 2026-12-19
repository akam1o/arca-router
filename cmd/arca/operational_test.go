package main

import (
	"strings"
	"testing"
)

func TestConfigurationFilters(t *testing.T) {
	text := "set protocols bgp group a\nset protocols ospf area 0\nset interfaces ge0 description bgp\n"
	for cmd, want := range map[string]string{
		`display set | match "bgp|ospf" | except description | count`: "2",
		`match "protocols bgp"`: "set protocols bgp group a",
		`match missing|count`:   "0",
		`except bgp`:            "set protocols ospf area 0",
	} {
		got, err := filterConfiguration(text, splitPipeline(cmd))
		if err != nil || got != want {
			t.Errorf("%s: %q %v", cmd, got, err)
		}
	}
	for _, cmd := range []string{`match [`, `match "bad`, `count | match a`, `display xml`, `match`, `count |`, `except foo bar`} {
		if _, err := filterConfiguration(text, splitPipeline(cmd)); err == nil {
			t.Errorf("accepted %q", cmd)
		}
	}
}

func TestRunOperationalDispatch(t *testing.T) {
	client := &fakeInteractiveClient{}
	sh := interactiveShell{client: client, mode: modeConfiguration, sessionID: "s"}
	for _, cmd := range []string{"run show interfaces", "run show route", "run show bgp summary", "run show vrrp", "run show ospf neighbor", "run show ospf3 neighbor", "run show configuration | count", "show configuration | display set", "run ?", "show configuration | ?"} {
		if err := sh.processCommand(t.Context(), cmd); err != nil {
			t.Errorf("%s: %v", cmd, err)
		}
	}
	if sh.mode != modeConfiguration || sh.sessionID != "s" || client.getRunningCalls != 1 || client.getCandidateCalls != 1 {
		t.Fatal("unexpected session or configuration source")
	}
	for _, cmd := range []string{"run ping -c", "run traceroute bad", "run show commit", "run show vrrp extra", "run show bgp summary extra", "set system host-name a | count"} {
		if err := sh.processCommand(t.Context(), cmd); err == nil {
			t.Errorf("accepted %q", cmd)
		}
	}
	if got := splitPipeline(`set interfaces ge0 description "a|b"`); len(got) != 1 || !strings.Contains(got[0], "a|b") {
		t.Fatal(got)
	}
}
