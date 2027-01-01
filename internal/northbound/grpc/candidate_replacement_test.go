package grpc

import (
	"strings"
	"testing"

	"github.com/akam1o/arca-router/internal/model"
	"github.com/akam1o/arca-router/internal/store"
	pkgconfig "github.com/akam1o/arca-router/pkg/config"
)

func TestCandidateReplacesSingleValuedSettings(t *testing.T) {
	const changes = `system configuration-database max-configurations|20|100
system services web-ui port|8080|8081
system services prometheus enabled|true|false
snmp listen-address|127.0.0.1|::1
snmp port|161|1161
snmp community|public authorization read-only|monitoring authorization read-only
system services netconf ssh port|830|1830
system services netconf ssh listen-address|127.0.0.1|::1
security rate-limit per-ip|5|10
system login user alice class|super-user|operator
system login user alice authentication encrypted-password|$argon2id$v=19$m=65536,t=3,p=4$c2FsdHNhbHRzYWx0c2FsdA$b25l|$argon2id$v=19$m=65536,t=3,p=4$c2FsdHNhbHRzYWx0c2FsdA$dHdv
chassis cluster enabled|true|false
chassis cluster node edge priority|1|2
interfaces ge-0/0/0 unit 0 family inet filter input|one|two
interfaces ge-0/0/0 unit 1 vlan-id|10|20
interfaces ge-0/0/0 gigether-options 802.3ad|ae0|ae1
routing-options router-id|192.0.2.1|192.0.2.2
routing-options static route 192.0.2.0/24 next-hop|198.51.100.1|198.51.100.2
routing-options static route 192.0.2.0/24 preference|5|10
routing-options static route 192.0.2.0/24 bfd-liveness-detection profile|slow|fast
routing-options static route 192.0.2.0/24 bfd-liveness-detection local-address|192.0.2.1|192.0.2.2
protocols bfd profile fast receive-interval|10|20
protocols bfd peer 192.0.2.1 profile|slow|fast
protocols segment-routing locator|2001:db8:1::/48|2001:db8:2::/48
protocols segment-routing local-sid 2001:db8::1|end|end.dt6
protocols isis net|49.0001.0000.0000.0001.00|49.0001.0000.0000.0002.00
protocols ldp transport-address|192.0.2.1|192.0.2.2
protocols vrrp group 5 priority|90|100
protocols ospf router-id|192.0.2.1|192.0.2.2
protocols ospf3 area 0 interface ge-0/0/0 priority|10|0
protocols bgp rpki-cache|192.0.2.1:3323|192.0.2.2:3323
protocols bgp group edge import|one|two
protocols bgp group edge neighbor 192.0.2.1 peer-as|65001|65002
routing-instances blue route-distinguisher|65000:10|65000:20
forwarding-options nat64 udp-timeout|60|300
forwarding-options ipfix collector-port|4739|9999
class-of-service forwarding-classes class voice queue-num|1|7
class-of-service traffic-control-profiles wan shaping-rate|1000000|2000000
class-of-service interfaces ge-0/0/0 output-traffic-control-profile|one|two
policy-options policy-statement export term a from protocol|ospf|bgp
policy-options policy-statement export term a then local-preference|100|200
policy-options policy-statement export term a then|accept|reject`
	for _, row := range strings.Split(changes, "\n") {
		v := strings.Split(row, "|")
		before := "set " + v[0] + " " + v[1]
		after := "set " + v[0] + " " + v[2]
		const other = "set system host-name edge"
		got, err := applyCandidateCommand(before+"\n"+other, after+"\n"+after)
		if err != nil || got != other+"\n"+after {
			t.Errorf("%s: %q %v", row, got, err)
		}
	}
}

func TestCandidatePreservesListsAndTermOrder(t *testing.T) {
	for _, base := range []string{"chassis cluster sync etcd endpoint", "protocols mpls interface", "routing-instances blue interface", "forwarding-options nat44 pool-address"} {
		a, b := "set "+base+" one", "set "+base+" two"
		got, err := applyCandidateCommand(a, b+"\n"+a)
		if err != nil || got != a+"\n"+b {
			t.Errorf("list %s: %q %v", base, got, err)
		}
	}
	const prefix = "set firewall family inet filter edge term "
	before := prefix + "web from destination-port 80\n" + prefix + "web then accept\n" + prefix + "default then discard"
	got, err := applyCandidateCommand(before, prefix+"web from destination-port 443")
	if err != nil || got != strings.Replace(before, "80", "443", 1) {
		t.Fatalf("reordered ACL: %q %v", got, err)
	}
}

func TestCandidateKeepsCurrentSyntax(t *testing.T) {
	const key = `"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIPHUoUFSiw26UW66VUP5/u7UUIBDKlQVTaqmE9/CM9bc alice@example"`
	const route = "set routing-options static route 192.0.2.0/24 "
	for _, tt := range []struct{ name, candidate, commands, want string }{
		{"old user statements", "set system login user alice class operator\nset system login user alice authentication ssh-rsa old",
			"set security users user alice role admin\nset security users user alice ssh-key " + key,
			"set system login user alice class super-user\nset system login user alice authentication ssh-ed25519 " + key},
		{"old user delete", "set system login user alice class operator\nset system login user bob class operator",
			"delete security users user alice", "set system login user bob class operator"},
		{"old route line replaces the route", route + "next-hop 198.51.100.1\n" + route + "preference 5\n" + route + "bfd-liveness-detection",
			route + "next-hop 198.51.100.2 distance 10", route + "next-hop 198.51.100.2\n" + route + "preference 10"},
		{"route statements are independent", route + "next-hop 198.51.100.1\n" + route + "preference 5",
			route + "next-hop 198.51.100.2 bfd-liveness-detection multihop",
			route + "preference 5\n" + route + "next-hop 198.51.100.2\n" + route + "bfd-liveness-detection multihop"},
		{"old route option delete", route + "next-hop 198.51.100.1\n" + route + "bfd-liveness-detection profile fast",
			"delete routing-options static route 192.0.2.0/24 bfd", route + "next-hop 198.51.100.1"},
		{"old snmp stanza stays off", "set system host-name edge", "set system services snmp community public",
			"set system host-name edge\nset snmp community public authorization read-only\nset snmp disable"},
		{"old snmp enable", "set snmp community public authorization read-only\nset snmp disable", "set system services snmp enabled true",
			"set snmp community public authorization read-only"},
		{"old snmp disable", "set snmp", "set system services snmp enabled false", "set snmp disable"},
		{"old netconf enable", "set system host-name edge", "set security netconf ssh enabled true\nset security netconf ssh port 830",
			"set system host-name edge\nset system services netconf ssh port 830"},
		{"container implied by its statements", "set snmp port 1161", "set snmp", "set snmp port 1161"},
		{"old delete", "set interfaces ge-0/0/0 gigether-options 802.3ad ae0\nset class-of-service forwarding-classes class voice queue-num 1",
			"delete interfaces ge-0/0/0 ether-options\ndelete class-of-service forwarding-class voice", ""},
		{"ospf options on one line", "set protocols ospf area 0 interface ge-0/0/0 metric 5",
			"set protocols ospf area 0 interface ge-0/0/0 bfd metric 10",
			"set protocols ospf area 0 interface ge-0/0/0 bfd-liveness-detection\nset protocols ospf area 0 interface ge-0/0/0 metric 10"},
		{"junos rollback retention", "set system configuration-database max-configurations 5", "set system max-configuration-rollbacks 9",
			"set system configuration-database max-configurations 10"},
		{"junos rpki session", "set protocols bgp rpki-cache 192.0.2.1:323", "set routing-options validation group rpki session 192.0.2.10 port 3323",
			"set protocols bgp rpki-cache 192.0.2.10:3323"},
		{"junos rpki delete", "set protocols bgp rpki-cache 192.0.2.1:323\nset system host-name edge", "delete routing-options validation",
			"set system host-name edge"},
		{"junos inet6 rib", route + "next-hop 198.51.100.1", "set routing-options rib inet6.0 static route 2001:db8::/32 next-hop 2001:db8::1 preference 7",
			route + "next-hop 198.51.100.1\nset routing-options static route 2001:db8::/32 next-hop 2001:db8::1\nset routing-options static route 2001:db8::/32 preference 7"},
		{"junos iso address", "set protocols isis net 49.0001.0000.0000.0001.00", "set interfaces lo0 unit 0 family iso address 49.0001.1921.6800.1001.00",
			"set protocols isis net 49.0001.1921.6800.1001.00"},
		{"junos filter without family", "set firewall family inet filter EDGE term a then accept",
			"set firewall filter EDGE term a then discard\ndelete firewall filter EDGE term a from",
			"set firewall family inet filter EDGE term a then discard"},
	} {
		got, err := applyCandidateCommand(tt.candidate, tt.commands)
		if err != nil || got != tt.want {
			t.Errorf("%s:\n%s\n%v, want\n%s", tt.name, got, err, tt.want)
		}
	}
}

// A password never stays in the candidate in clear text.
func TestCandidateHashesPlainTextPassword(t *testing.T) {
	for _, command := range []string{
		"set system login user alice authentication plain-text-password-value correct-horse-battery",
		`set system login user alice authentication plain-text-password-value "correct-horse battery"`,
		"set security users user alice password correct-horse-battery",
	} {
		got, err := applyCandidateCommand("set system login user alice authentication encrypted-password old", command)
		const want = `set system login user alice authentication encrypted-password "$argon2id$`
		if err != nil || !strings.HasPrefix(got, want) || strings.Contains(got, "\n") || strings.Contains(got, "correct-horse") {
			t.Errorf("%s: %q %v", command, got, err)
		}
	}
	// Only the interactive CLI can prompt.
	if _, err := applyCandidateCommand("", "set system login user alice authentication plain-text-password"); err == nil || !strings.Contains(err.Error(), "plain-text-password-value") {
		t.Errorf("prompt statement reached the candidate: %v", err)
	}
}

func TestCommitRecordConfigTextUsesCurrentSyntax(t *testing.T) {
	const stored = "set security netconf ssh port 8830"
	cfg, err := pkgconfig.NewParser(strings.NewReader(stored)).Parse()
	if err != nil {
		t.Fatal(err)
	}
	got, err := commitRecordConfigText(&store.CommitRecord{ConfigText: stored, Config: model.FromLegacyConfig(cfg)})
	if want := "set system services netconf ssh port 8830"; err != nil || strings.TrimSpace(got) != want {
		t.Fatalf("revision stored before 1.8: %q %v, want %q", got, err, want)
	}
	if got, err := commitRecordConfigText(&store.CommitRecord{ConfigText: stored}); err != nil || got != stored {
		t.Fatalf("revision without a model: %q %v", got, err)
	}
}
