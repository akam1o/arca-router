package grpc

import (
	"net/netip"
	"strings"
	"testing"

	apiv1 "github.com/akam1o/arca-router/api/v1"
	"github.com/akam1o/arca-router/internal/model"
	"github.com/akam1o/arca-router/pkg/config"
	"github.com/akam1o/arca-router/pkg/vpp"
)

func TestForwardingVRFAndOrderedACL(t *testing.T) {
	cfg := model.NewRouterConfig()
	cfg.Interfaces["ae0"] = &model.InterfaceConfig{Units: map[int]*model.Unit{
		7: {VLANID: 107, Family: map[string]*model.AddressFamily{"inet": {Input: "edge"}}},
	}}
	cfg.RoutingInstances = map[string]*model.RoutingInstance{"BLUE": {RouteDistinguisher: "65000:77", Interfaces: []string{"ae0.7"}}}
	cfg.Firewall = config.Firewall{"inet/edge": {
		{Name: "admin", Source: "192.0.2.0/24", Protocol: "tcp", DestinationPort: "22", Action: "accept"},
		{Name: "deny", Action: "discard"},
	}}
	req := &apiv1.GetForwardingPathRequest{Ingress: "ae0.7", Source: "192.0.2.5", Destination: "203.0.113.1"}
	q, err := parseForwardingQuery(cfg, req)
	if err != nil || q.table != 77 || q.vrf != "BLUE" {
		t.Fatalf("%+v %v", q, err)
	}
	if !strings.Contains(q.filter(cfg, req.Ingress, true, nil), "indeterminate") {
		t.Fatal("missing protocol must not fall through to deny")
	}
	port := uint32(22)
	req.Protocol, req.DestinationPort = "tcp", &port
	if got := q.filter(cfg, req.Ingress, true, nil); got != "edge term admin accept" {
		t.Fatal(got)
	}
	flow := []config.FilterTerm{{Name: "flow", Destination: "203.0.113.1/32", Action: "discard"}}
	if got := q.filter(cfg, req.Ingress, true, flow); got != "edge term flow discard" {
		t.Fatal(got)
	}
	port = 23
	if got := q.filter(cfg, req.Ingress, true, nil); got != "edge term deny discard" {
		t.Fatal(got)
	}
	req.Vrf = "default"
	if _, err := parseForwardingQuery(cfg, req); err == nil {
		t.Fatal("accepted conflicting VRF")
	}
	req.Vrf = ""
	req.Destination = "2001:db8::1"
	if _, err := parseForwardingQuery(cfg, req); err == nil {
		t.Fatal("accepted mixed families")
	}
}

func TestForwardingEffectiveMTU(t *testing.T) {
	cfg := model.NewRouterConfig()
	cfg.ClassOfService = &model.ClassOfServiceConfig{Interfaces: map[string]*model.CoSInterface{"ae1": {OutputTrafficControlProfile: "gold"}}}
	var out strings.Builder
	q := forwardingQuery{dst: netip.MustParseAddr("198.51.100.10")}
	q.egress(&out, cfg, vpp.ForwardingPath{Interface: "ae1", Action: "normal", MTU: 1500, Labels: []uint32{16003, 16004}, NeighborChecked: true}, 0)
	for _, want := range []string{"Effective MTU: 1492", "MPLS [16003 16004]", "unresolved", "QoS profile: gold"} {
		if !strings.Contains(out.String(), want) {
			t.Fatal(out.String())
		}
	}
	out.Reset()
	q.egress(&out, cfg, vpp.ForwardingPath{Interface: "ae1", Action: "normal", MTU: 1500, Labels: []uint32{3}}, 8)
	if !strings.Contains(out.String(), "Effective MTU: 1496") {
		t.Fatal(out.String())
	}
}
