package config

import (
	"slices"
	"strings"
	"testing"
)

// junosStatements pairs each statement in its Junos form with the statement
// that arca-router keeps.
var junosStatements = [][2]string{
	{"system max-configuration-rollbacks 49", "system configuration-database max-configurations 50"},
	{"routing-options validation group rpki session 192.0.2.10 port 3323", "protocols bgp rpki-cache 192.0.2.10:3323"},
	{"routing-options rib inet6.0 static route 2001:db8:1::/48 next-hop 2001:db8::1", "routing-options static route 2001:db8:1::/48 next-hop 2001:db8::1"},
	{"routing-options rib inet.0 static route 203.0.113.0/24 next-hop 192.0.2.2 preference 20", "routing-options static route 203.0.113.0/24 next-hop 192.0.2.2\n" +
		"routing-options static route 203.0.113.0/24 preference 20"},
	{"interfaces lo0 unit 0 family iso address 49.0001.1921.6800.1001.00", "protocols isis net 49.0001.1921.6800.1001.00"},
	{"firewall filter EDGE term ssh from destination-port 22", "firewall family inet filter EDGE term ssh from destination-port 22"},
	{"firewall filter EDGE term ssh then accept", "firewall family inet filter EDGE term ssh then accept"},
}

func TestJunosFormParsesToCurrentSyntax(t *testing.T) {
	var junos, current strings.Builder
	for _, pair := range junosStatements {
		junos.WriteString(setLines(pair[0]))
		current.WriteString(setLines(pair[1]))

		got := canonicalSetLines(pair[0], func(...string) bool { return true })
		if want := strings.Split(strings.TrimSuffix(setLines(pair[1]), "\n"), "\n"); !slices.Equal(got, want) {
			t.Errorf("CanonicalSet(%s) =\n%s\nwant\n%s", pair[0], strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}
	serialize := func(text string) string {
		cfg, err := NewParser(strings.NewReader(text)).Parse()
		if err != nil {
			t.Fatalf("Parse() error = %v\n%s", err, text)
		}
		return ToSetCommands(cfg)
	}
	fromJunos := serialize(junos.String())
	if fromCurrent := serialize(current.String()); fromJunos != fromCurrent {
		t.Fatalf("Junos form serializes as\n%s\ncurrent syntax serializes as\n%s", fromJunos, fromCurrent)
	}
	for _, form := range []string{"max-configuration-rollbacks", "validation", " rib ", "iso", "interfaces lo0", "firewall filter"} {
		if strings.Contains(fromJunos, form) {
			t.Errorf("serialized configuration still uses %q:\n%s", form, fromJunos)
		}
	}
}

func TestJunosFormIsStrict(t *testing.T) {
	for _, text := range []string{
		"set system max-configuration-rollbacks 50",
		"set system max-configuration-rollbacks many",
		"set routing-options validation group rpki session 192.0.2.10",
		"set routing-options validation group rpki session 192.0.2.10 port 3323 hold-time 600",
		"set routing-options rib inet6.0 static route 203.0.113.0/24 next-hop 192.0.2.2",
		"set routing-options rib inet.0 static route 2001:db8:1::/48 next-hop 2001:db8::1",
		"set routing-options rib blue.inet.0 static route 203.0.113.0/24 next-hop 192.0.2.2",
		"set routing-options rib inet.0 aggregate route 203.0.113.0/24",
		"set interfaces lo0 unit 0 family iso",
		"set interfaces lo0 unit 0 family iso address",
		"set firewall filter EDGE",
	} {
		if _, err := NewParser(strings.NewReader(text)).Parse(); err == nil {
			t.Errorf("Parse(%q) succeeded", text)
		}
		// A statement that is not understood reaches the parser unchanged.
		path := strings.Fields(strings.TrimPrefix(text, "set "))
		if got := junosStatement(path, false); !slices.Equal(got, path) && path[0] != "firewall" {
			t.Errorf("junosStatement(%q) = %q", text, got)
		}
	}
}

func TestJunosFormDelete(t *testing.T) {
	for statement, want := range map[string]string{
		"system max-configuration-rollbacks":                           "system configuration-database max-configurations",
		"system max-configuration-rollbacks 10":                        "system configuration-database max-configurations",
		"routing-options validation":                                   "protocols bgp rpki-cache",
		"routing-options validation group rpki session 192.0.2.10":     "protocols bgp rpki-cache",
		"routing-options rib inet6.0 static route 2001:db8:1::/48":     "routing-options static route 2001:db8:1::/48",
		"routing-options rib inet6.0 static":                           "routing-options rib inet6.0 static",
		"interfaces lo0 unit 0 family iso":                             "protocols isis net",
		"interfaces lo0 unit 0 family iso address 49.0001.0000.0000.1": "protocols isis net",
		"interfaces lo0 unit 0 family inet":                            "interfaces lo0 unit 0 family inet",
		"firewall filter EDGE":                                         "firewall family inet filter EDGE",
		"firewall filter EDGE term ssh":                                "firewall family inet filter EDGE term ssh",
		"firewall family inet6 filter EDGE":                            "firewall family inet6 filter EDGE",
	} {
		var got []string
		for _, path := range CanonicalDelete(strings.Fields(statement)) {
			got = append(got, strings.Join(path, " "))
		}
		if strings.Join(got, "; ") != want {
			t.Errorf("CanonicalDelete(%s) = %s, want %s", statement, strings.Join(got, "; "), want)
		}
	}
}
