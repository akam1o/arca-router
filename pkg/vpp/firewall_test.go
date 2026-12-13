package vpp

import (
	"testing"

	"github.com/akam1o/arca-router/pkg/config"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/acl_types"
)

func TestFlowOverlayOwnership(t *testing.T) {
	p := [2]FilterPolicy{{Name: "EDGE", Terms: []config.FilterTerm{{Name: "rest", Action: "accept"}}}}
	base, err := compileACL("ge-0/0/0", 0, p)
	if err != nil {
		t.Fatal(err)
	}
	p[0].Flow = []config.FilterTerm{{Name: "fs-1", Destination: "203.0.113.0/24", Action: "discard"}}
	live, err := compileACL("ge-0/0/0", 0, p)
	if err != nil {
		t.Fatal(err)
	}
	if live.rules[0].IsPermit != 0 || live.labels[1] != base.labels[0] || !recoverableFlow("ge-0/0/0", live.tag, live.rules, base.rules) {
		t.Fatalf("bad overlay: %+v", live)
	}
	if recoverableFlow("ge-0/0/1", live.tag, live.rules, base.rules) {
		t.Fatal("adopted another port's ACL")
	}
	live.rules[0].IsPermit = 1
	if recoverableFlow("ge-0/0/0", live.tag, live.rules, base.rules) {
		t.Fatal("adopted tampered ACL")
	}
}

func TestOrderedStatelessACL(t *testing.T) {
	p := [2]FilterPolicy{{Name: "edge", Terms: []config.FilterTerm{
		{Name: "https", Protocol: "tcp", DestinationPort: "443", Source: "192.0.2.0/24", Action: "accept"},
		{Name: "block", Protocol: "tcp", Action: "discard"},
	}}}
	acl, err := compileACL("ae0.7", 1, p)
	if err != nil {
		t.Fatal(err)
	}
	if len(acl.rules) != 4 || acl.labels[0] != "output/inet/edge/https" || acl.labels[1] != "output/inet/edge/block" {
		t.Fatalf("wrong order or labels: %+v", acl)
	}
	r := acl.rules[0]
	if r.IsPermit != acl_types.ACL_ACTION_API_PERMIT || r.Proto != 6 || r.SrcPrefix.String() != "192.0.2.0/24" || r.DstportOrIcmpcodeFirst != 443 || r.DstportOrIcmpcodeLast != 443 {
		t.Fatalf("invalid permit: %+v", r)
	}
	if acl.rules[1].IsPermit != 0 || acl.rules[2].IsPermit != 0 || acl.rules[2].Proto != 0 || acl.rules[3].SrcPrefix.String() != "::/0" || acl.rules[3].IsPermit != 1 {
		t.Fatalf("unsafe default actions: %+v", acl.rules)
	}
}
