package config

import (
	"bytes"
	"os"
	"slices"
	"strings"
	"testing"
)

const testSSHKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIPHUoUFSiw26UW66VUP5/u7UUIBDKlQVTaqmE9/CM9bc alice@example"

// legacyStatements pairs each statement written before 1.8 with the
// statements that replace it.
func legacyStatements(t *testing.T) [][2]string {
	t.Helper()
	hash, err := NormalizePasswordForStorage("correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	const route = "routing-options static route 203.0.113.0/24 "
	const ospf = "protocols ospf area 0.0.0.0 interface ge-0/0/0 "
	return [][2]string{
		{`security users user alice password "` + hash + `"`, `system login user alice authentication encrypted-password "` + hash + `"`},
		{"security users user alice role admin", "system login user alice class super-user"},
		{"security users user bob role read-only", "system login user bob class read-only"},
		{`security users user bob ssh-key "` + testSSHKey + `"`, `system login user bob authentication ssh-ed25519 "` + testSSHKey + `"`},
		{"security netconf ssh enabled true", "system services netconf ssh"},
		{"security netconf ssh port 1830", "system services netconf ssh port 1830"},
		{"security netconf ssh listen-address 127.0.0.1", "system services netconf ssh listen-address 127.0.0.1"},
		{"system services snmp enabled true", "snmp"},
		{"system services snmp community monitoring", "snmp community monitoring authorization read-only"},
		{"system services snmp port 1161", "snmp port 1161"},
		{"interfaces ge-0/0/1 ether-options 802.3ad ae0", "interfaces ge-0/0/1 gigether-options 802.3ad ae0"},
		{"protocols bfd profile fast receive-interval 150", "protocols bfd profile fast receive-interval 150"},
		{route + "next-hop 192.0.2.2 bfd source 192.0.2.1 profile fast multi-hop", route + "next-hop 192.0.2.2\n" +
			route + "bfd-liveness-detection local-address 192.0.2.1\n" +
			route + "bfd-liveness-detection profile fast\n" +
			route + "bfd-liveness-detection multihop"},
		{"routing-options static route 198.51.100.0/24 next-hop 192.0.2.3 distance 20", "routing-options static route 198.51.100.0/24 next-hop 192.0.2.3\n" +
			"routing-options static route 198.51.100.0/24 preference 20"},
		{"routing-options static route 192.0.2.128/25 next-hop 192.0.2.4 bfd", "routing-options static route 192.0.2.128/25 next-hop 192.0.2.4\n" +
			"routing-options static route 192.0.2.128/25 bfd-liveness-detection"},
		{"protocols bgp group EBGP neighbor 192.0.2.2 bfd profile fast", "protocols bgp group EBGP neighbor 192.0.2.2 bfd-liveness-detection profile fast"},
		{ospf + "bfd profile fast metric 10 passive", ospf + "bfd-liveness-detection profile fast\n" + ospf + "metric 10\n" + ospf + "passive"},
		{"protocols ospf3 area 0.0.0.0 interface ge-0/0/0 bfd", "protocols ospf3 area 0.0.0.0 interface ge-0/0/0 bfd-liveness-detection"},
		{"class-of-service forwarding-class voice queue 5", "class-of-service forwarding-classes class voice queue-num 5"},
		{"class-of-service traffic-control-profile wan shaping-rate 1000000", "class-of-service traffic-control-profiles wan shaping-rate 1000000"},
	}
}

func setLines(statements string) string {
	var b strings.Builder
	for _, statement := range strings.Split(statements, "\n") {
		b.WriteString("set " + statement + "\n")
	}
	return b.String()
}

func canonicalSetLines(statement string, has func(...string) bool) []string {
	var lines []string
	for _, edit := range CanonicalSet(syntaxTokens("set "+statement), has) {
		if !edit.Delete {
			lines = append(lines, "set "+strings.Join(quoteWords(edit.Path), " "))
		}
	}
	return lines
}

func quoteWords(words []string) []string {
	quoted := make([]string, len(words))
	for i, word := range words {
		quoted[i] = EscapeValue(word)
	}
	return quoted
}

// The statements of the old and of the current syntax describe the same
// configuration, and the serializer writes only the current one.
func TestLegacySyntaxParsesToCurrentSyntax(t *testing.T) {
	var legacy, current strings.Builder
	for _, pair := range legacyStatements(t) {
		legacy.WriteString(setLines(pair[0]))
		current.WriteString(setLines(pair[1]))

		got := canonicalSetLines(pair[0], func(...string) bool { return true })
		if want := strings.Split(strings.TrimSuffix(setLines(pair[1]), "\n"), "\n"); !slices.Equal(got, want) {
			t.Errorf("CanonicalSet(%s) =\n%s\nwant\n%s", pair[0], strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
		for _, line := range got {
			again := canonicalSetLines(strings.TrimPrefix(line, "set "), func(...string) bool { return true })
			if !slices.Equal(again, []string{line}) {
				t.Errorf("CanonicalSet is not stable for %s: %q", line, again)
			}
		}
	}

	serialize := func(text string) string {
		cfg, err := NewParser(strings.NewReader(text)).Parse()
		if err != nil {
			t.Fatalf("Parse() error = %v\n%s", err, text)
		}
		out, err := ToSetCommandsWithError(cfg)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	fromLegacy := serialize(legacy.String())
	fromCurrent := serialize(current.String())
	if fromLegacy != fromCurrent {
		t.Fatalf("old syntax serializes as\n%s\ncurrent syntax serializes as\n%s", fromLegacy, fromCurrent)
	}
	if again := serialize(fromCurrent); again != fromCurrent {
		t.Fatalf("serialized configuration does not round-trip\n%s\n%s", fromCurrent, again)
	}
	for _, old := range []string{"security users", "security netconf", "system services snmp", " ether-options", " bfd\n", "forwarding-class ", "traffic-control-profile ", "distance", "multi-hop"} {
		if strings.Contains(fromLegacy, old) {
			t.Errorf("serialized configuration still uses %q:\n%s", old, fromLegacy)
		}
	}
	lines := strings.Split(strings.TrimSpace(fromCurrent), "\n")
	for _, line := range lines {
		for _, other := range lines {
			if strings.HasPrefix(other, line+" ") {
				t.Errorf("%q is written next to %q, which implies it", line, other)
			}
		}
	}
}

func TestPresenceStatements(t *testing.T) {
	serialize := func(text string) string {
		t.Helper()
		cfg, err := NewParser(strings.NewReader(text)).Parse()
		if err != nil {
			t.Fatalf("Parse(%q) error = %v", text, err)
		}
		return ToSetCommands(cfg)
	}
	enabled := func(text string) (snmp, netconf bool) {
		t.Helper()
		cfg, err := NewParser(strings.NewReader(text)).Parse()
		if err != nil {
			t.Fatalf("Parse(%q) error = %v", text, err)
		}
		if cfg.System != nil && cfg.System.Services != nil && cfg.System.Services.SNMP != nil {
			snmp = cfg.System.Services.SNMP.Enabled
		}
		if cfg.Security != nil && cfg.Security.NETCONF != nil && cfg.Security.NETCONF.SSH != nil {
			ssh := cfg.Security.NETCONF.SSH
			netconf = ssh.EnabledSet && ssh.Enabled
		}
		return snmp, netconf
	}
	for text, want := range map[string][2]bool{
		"set snmp\n":             {true, false},
		"set snmp community c\n": {true, false},
		"set snmp community c authorization read-only\n":                                      {true, false},
		"set snmp disable\nset snmp port 1161\n":                                              {false, false},
		"set snmp port 1161\nset snmp disable\n":                                              {false, false},
		"set system services snmp community c\n":                                              {false, false},
		"set system services snmp enabled true\n":                                             {true, false},
		"set system services netconf ssh\n":                                                   {false, true},
		"set system services netconf ssh port 830\n":                                          {false, true},
		"set system services netconf ssh disable\n":                                           {false, false},
		"set system services netconf ssh port 830\nset system services netconf ssh disable\n": {false, false},
		"set security netconf ssh enabled false\n":                                            {false, false},
	} {
		snmp, netconf := enabled(text)
		if snmp != want[0] || netconf != want[1] {
			t.Errorf("%q: snmp %t netconf %t, want %v", text, snmp, netconf, want)
		}
		out := serialize(text)
		if again := serialize(out); again != out {
			t.Errorf("%q does not round-trip: %q then %q", text, out, again)
		}
		if snmpAgain, netconfAgain := enabled(out); snmpAgain != snmp || netconfAgain != netconf {
			t.Errorf("%q changes meaning when written as %q", text, out)
		}
	}
	for text, want := range map[string]string{
		"set snmp\n":                               "set snmp\n",
		"set system services snmp community c\n":   "set snmp disable\nset snmp community c authorization read-only\n",
		"set security netconf ssh enabled false\n": "set system services netconf ssh disable\n",
		"set security netconf ssh enabled true\n":  "set system services netconf ssh\n",
	} {
		if got := serialize(text); got != want {
			t.Errorf("%q serializes as %q, want %q", text, got, want)
		}
	}
	for _, text := range []string{
		"set snmp community c authorization read-write",
		"set snmp bogus",
		"set system services netconf",
		"set system services netconf ssh bogus",
		"set system login user alice class root",
		"set system login user alice authentication encrypted-password secret",
		"set system login user alice authentication ssh-rsa \"" + testSSHKey + "\"",
		"set system login user alice authentication",
		"set system login",
		"set class-of-service forwarding-classes voice queue-num 1",
	} {
		if _, err := NewParser(strings.NewReader(text)).Parse(); err == nil {
			t.Errorf("Parse(%q) succeeded", text)
		}
	}
}

// testdata/stored-by-v1.7.0.conf is what v1.7.0 wrote for a configuration
// with users, NETCONF, SNMP, a LAG member, static routes, BFD bindings and
// class of service: the statements an upgraded router finds in its datastore.
func TestParsesConfigurationStoredByV17(t *testing.T) {
	stored, err := os.ReadFile("testdata/stored-by-v1.7.0.conf")
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile("testdata/stored-by-v1.7.0.golden")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := NewParser(bytes.NewReader(stored)).Parse()
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	got, err := ToSetCommandsWithError(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Fatalf("configuration stored by v1.7.0 serializes as\n%s\nwant\n%s", got, want)
	}
	again, err := NewParser(strings.NewReader(got)).Parse()
	if err != nil {
		t.Fatalf("Parse() of the current syntax error = %v", err)
	}
	if out := ToSetCommands(again); out != got {
		t.Fatalf("current syntax is not stable:\n%s\nwant\n%s", out, got)
	}
}

func TestCanonicalSetKeepsLegacyMeaning(t *testing.T) {
	absent := func(...string) bool { return false }
	present := func(...string) bool { return true }
	paths := func(edits []CandidateEdit) string {
		var out []string
		for _, edit := range edits {
			line := strings.Join(edit.Path, " ")
			if edit.Delete {
				line = "-" + line
			}
			out = append(out, line)
		}
		return strings.Join(out, "; ")
	}
	for _, tt := range []struct {
		statement string
		has       func(...string) bool
		want      string
	}{
		// The old SNMP stanza stayed off until it was enabled.
		{"system services snmp community c", absent, "snmp community c authorization read-only; snmp disable"},
		{"system services snmp community c", present, "snmp community c authorization read-only"},
		{"system services snmp enabled true", absent, "-snmp disable; snmp"},
		{"system services snmp enabled false", present, "snmp disable"},
		{"system services snmp enabled maybe", present, "snmp enabled maybe"},
		{"security netconf ssh enabled true", absent, "-system services netconf ssh disable; system services netconf ssh"},
		{"security netconf ssh enabled false", absent, "system services netconf ssh disable"},
		{"security users user alice password secret", absent, "system login user alice authentication plain-text-password-value secret"},
		{"security users user alice ssh-key ecdsa-sha2-nistp256", absent, "system login user alice authentication ssh-ecdsa ecdsa-sha2-nistp256"},
		{"security users user alice", absent, "system login user alice"},
		// The one-line form described the whole route.
		{"routing-options static route 0.0.0.0/0 next-hop 192.0.2.1 distance 5", absent, "-routing-options static route 0.0.0.0/0; routing-options static route 0.0.0.0/0 next-hop 192.0.2.1; routing-options static route 0.0.0.0/0 preference 5"},
		{"routing-options static route 0.0.0.0/0 next-hop 192.0.2.1", absent, "routing-options static route 0.0.0.0/0 next-hop 192.0.2.1"},
		{"routing-options static route 0.0.0.0/0 next-hop", absent, "routing-options static route 0.0.0.0/0 next-hop"},
		{"routing-options static route 0.0.0.0/0 profile fast", absent, "routing-options static route 0.0.0.0/0 profile fast"},
		{"protocols ospf area 0 interface ge-0/0/0 bogus", absent, "protocols ospf area 0 interface ge-0/0/0 bogus"},
		{"system host-name edge", absent, "system host-name edge"},
	} {
		if got := paths(CanonicalSet(strings.Fields(tt.statement), tt.has)); got != tt.want {
			t.Errorf("CanonicalSet(%s) = %s, want %s", tt.statement, got, tt.want)
		}
	}
}

func TestCanonicalDelete(t *testing.T) {
	for statement, want := range map[string]string{
		"security users user alice":                            "system login user alice",
		"security users":                                       "system login",
		"security users user alice role":                       "system login user alice class",
		"security users user alice role admin":                 "system login user alice class",
		"security users user alice password":                   "system login user alice authentication encrypted-password",
		"security users user alice ssh-key":                    "system login user alice authentication ssh-ed25519; system login user alice authentication ssh-ecdsa; system login user alice authentication ssh-rsa; system login user alice authentication ssh-dsa",
		"security netconf":                                     "system services netconf",
		"security netconf ssh port":                            "system services netconf ssh port",
		"security netconf ssh enabled":                         "system services netconf ssh disable",
		"system services snmp":                                 "snmp",
		"system services snmp community":                       "snmp community",
		"system services snmp enabled":                         "snmp disable",
		"interfaces ge-0/0/0 ether-options":                    "interfaces ge-0/0/0 gigether-options",
		"routing-options static route 0.0.0.0/0":               "routing-options static route 0.0.0.0/0",
		"routing-options static route 0.0.0.0/0 bfd":           "routing-options static route 0.0.0.0/0 bfd-liveness-detection",
		"routing-options static route 0.0.0.0/0 distance 5":    "routing-options static route 0.0.0.0/0 preference 5",
		"protocols bgp group G neighbor 192.0.2.1 bfd":         "protocols bgp group G neighbor 192.0.2.1 bfd-liveness-detection",
		"protocols ospf area 0 interface ge-0/0/0 bfd":         "protocols ospf area 0 interface ge-0/0/0 bfd-liveness-detection",
		"protocols ospf area 0 interface ge-0/0/0":             "protocols ospf area 0 interface ge-0/0/0",
		"class-of-service forwarding-class voice":              "class-of-service forwarding-classes class voice",
		"class-of-service forwarding-class":                    "class-of-service forwarding-classes class",
		"class-of-service traffic-control-profile wan":         "class-of-service traffic-control-profiles wan",
		"class-of-service traffic-control-profiles wan":        "class-of-service traffic-control-profiles wan",
		"snmp community public":                                "snmp community public",
		"system login user alice authentication":               "system login user alice authentication",
		"protocols bgp group G neighbor 192.0.2.1 description": "protocols bgp group G neighbor 192.0.2.1 description",
		"routing-options static route 0.0.0.0/0 bogus":         "routing-options static route 0.0.0.0/0 bogus",
		"protocols ospf3 area 0 interface ge-0/0/0 bogus":      "protocols ospf3 area 0 interface ge-0/0/0 bogus",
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

func TestLoginClassAndKeyStatements(t *testing.T) {
	for role, class := range map[string]string{"admin": "super-user", "operator": "operator", "read-only": "read-only", "custom": "custom"} {
		if got := LoginClassForRole(role); got != class {
			t.Errorf("LoginClassForRole(%s) = %s, want %s", role, got, class)
		}
	}
	if role, ok := RoleForLoginClass("super-user"); !ok || role != "admin" {
		t.Errorf("RoleForLoginClass(super-user) = %s %t", role, ok)
	}
	if _, ok := RoleForLoginClass("admin"); ok {
		t.Error("RoleForLoginClass(admin) accepted a role name")
	}
	for key, statement := range map[string]string{
		"ssh-ed25519 AAAA":                             "ssh-ed25519",
		"sk-ssh-ed25519@openssh.com AAAA":              "ssh-ed25519",
		"ecdsa-sha2-nistp256 AAAA":                     "ssh-ecdsa",
		"sk-ecdsa-sha2-nistp256@openssh.com AAAA":      "ssh-ecdsa",
		"ssh-rsa AAAA":                                 "ssh-rsa",
		"ssh-dss AAAA":                                 "ssh-dsa",
		`from="192.0.2.0/24" ecdsa-sha2-nistp384 AAAA`: "ssh-ecdsa",
		"unknown": "ssh-rsa",
	} {
		if got := SSHKeyStatement(key); got != statement {
			t.Errorf("SSHKeyStatement(%s) = %s, want %s", key, got, statement)
		}
	}
}
