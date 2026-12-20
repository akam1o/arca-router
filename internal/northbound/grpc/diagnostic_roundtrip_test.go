package grpc

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"testing"

	apiv1 "github.com/akam1o/arca-router/api/v1"
	"github.com/akam1o/arca-router/internal/engine"
	"github.com/akam1o/arca-router/internal/model"
	"github.com/akam1o/arca-router/pkg/config"
	"github.com/akam1o/arca-router/pkg/vpp"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type diagnosticCollector struct {
	fakeInterfaceStateCollector
	err error
}

func (d *diagnosticCollector) NAT44State(_ context.Context, detail bool) (vpp.NAT44State, error) {
	s := vpp.NAT44State{Limit: 4096, UDPTimeout: 90, Pool: []vpp.NAT44Pool{{Address: "192.0.2.1", Active: 258, Packets: 1 << 34, Bytes: 1 << 42}}}
	if detail {
		s.Truncated = true
		s.Sessions = []vpp.NAT44Session{{Inside: "10.0.0.1:53", Outside: "192.0.2.1:5050", Remote: "203.0.113.1:53", Protocol: 17, Idle: 7, Packets: 1 << 33, Bytes: 1 << 40}}
	}
	return s, d.err
}

func (d *diagnosticCollector) NAT64State(_ context.Context, detail bool) (vpp.NAT64State, error) {
	s := vpp.NAT64State{UDPTimeout: 60, Pool: []vpp.NAT64Pool{{Address: "192.0.2.2", Bindings: 1 << 33, Sessions: 1 << 35}}}
	if detail {
		s.Truncated = true
		s.Sessions = []vpp.NAT64Session{{Inside: "[2001:db8::1]:1234", Translated: "192.0.2.2:5000", Remote: "203.0.113.1", Protocol: 6}}
	}
	return s, d.err
}

func TestNATStateRoundTrip(t *testing.T) {
	ctx := t.Context()
	srv := NewServer(engine.NewEngine(nil, testLogger()), &fakeStore{}, testLogger())
	srv.SetInterfaceStateCollector(&diagnosticCollector{})
	client := operationalClient(t, srv)
	for _, detail := range []bool{false, true} {
		a, err := client.GetNAT44(ctx, detail)
		if err != nil || a.SessionLimitPerThread != 4096 || a.UdpTimeout != 90 || len(a.Pool) != 1 || a.Pool[0].ActiveSessions != 258 || a.Pool[0].Packets != 1<<34 || a.Pool[0].Bytes != 1<<42 || a.Truncated != detail {
			t.Fatalf("NAT44: %v %v", a, err)
		}
		b, err := client.GetNAT64(ctx, detail)
		if err != nil || b.UdpTimeout != 60 || len(b.Pool) != 1 || b.Pool[0].Bindings != 1<<33 || b.Pool[0].Sessions != 1<<35 || b.Truncated != detail {
			t.Fatalf("NAT64: %v %v", b, err)
		}
		if !detail {
			if len(a.Sessions)+len(b.Sessions) != 0 {
				t.Fatal("summary returned sessions")
			}
			continue
		}
		if len(a.Sessions) != 1 || len(b.Sessions) != 1 {
			t.Fatal("missing session detail")
		}
		x, y := a.Sessions[0], b.Sessions[0]
		if x.Inside != "10.0.0.1:53" || x.Outside != "192.0.2.1:5050" || x.Remote != "203.0.113.1:53" || x.Protocol != 17 || x.IdleSeconds != 7 || x.Bytes != 1<<40 || x.Packets != 1<<33 {
			t.Fatal(x)
		}
		if y.Inside != "[2001:db8::1]:1234" || y.Translated != "192.0.2.2:5000" || y.RemoteAddress != "203.0.113.1" || y.Protocol != 6 {
			t.Fatal(y)
		}
	}
}

func TestNATStateFailureStatus(t *testing.T) {
	for _, tc := range []struct {
		cause error
		want  codes.Code
	}{
		{nil, codes.Unavailable}, {errors.New("private backend details"), codes.Unavailable},
		{context.Canceled, codes.Canceled}, {context.DeadlineExceeded, codes.DeadlineExceeded},
	} {
		srv := NewServer(engine.NewEngine(nil, testLogger()), &fakeStore{}, testLogger())
		if tc.cause != nil {
			srv.SetInterfaceStateCollector(&diagnosticCollector{err: tc.cause})
		}
		client := operationalClient(t, srv)
		a, err44 := client.GetNAT44(t.Context(), true)
		b, err64 := client.GetNAT64(t.Context(), true)
		if a != nil || b != nil {
			t.Fatal("partial response on failure")
		}
		for _, err := range []error{err44, err64} {
			if status.Code(err) != tc.want || strings.Contains(err.Error(), "private backend details") {
				t.Errorf("want %s: %v", tc.want, err)
			}
		}
	}
}

func (*diagnosticCollector) LookupForwarding(_ context.Context, table uint32, dst netip.Addr) (vpp.ForwardingRoute, error) {
	if table != 0 {
		return vpp.ForwardingRoute{}, fmt.Errorf("unexpected table %d", table)
	}
	switch dst.String() {
	case "203.0.113.5":
		return vpp.ForwardingRoute{Prefix: netip.MustParsePrefix("203.0.113.0/24")}, nil
	case "2001:db8::5":
		return vpp.ForwardingRoute{Prefix: netip.MustParsePrefix("2001:db8::/64")}, nil
	case "2001:db8:1::1":
		return vpp.ForwardingRoute{Prefix: netip.MustParsePrefix("2001:db8:1::/64"), Paths: []vpp.ForwardingPath{
			{Action: "normal", Interface: "eth1", Index: 7, MTU: 1500, NeighborChecked: true, NeighborMAC: "02:00:00:00:00:01", NoNeighborRoute: true},
			{Action: "normal", Index: ^uint32(0), Table: 42}, {Action: "normal", Index: 8}, {Action: "drop"},
		}}, nil
	default:
		return vpp.ForwardingRoute{}, errors.New("lookup failed")
	}
}

func (*diagnosticCollector) LookupSegmentLabel(_ context.Context, label uint32) ([]vpp.ForwardingPath, error) {
	if label != 16001 {
		return nil, fmt.Errorf("unexpected label %d", label)
	}
	return []vpp.ForwardingPath{{Action: "normal", Interface: "eth1", Index: 7, MTU: 1500, Labels: []uint32{3}, NextHop: netip.MustParseAddr("192.0.2.1")}}, nil
}

func (*diagnosticCollector) ForwardingFlowTerms(name string) []config.FilterTerm {
	if name == "eth0" {
		return []config.FilterTerm{{Name: "temporary", Action: "discard", Destination: "203.0.113.5/32"}}
	}
	return nil
}

func TestForwardingDiagnosticRoundTrip(t *testing.T) {
	orig := runOperationalVtyshCommand
	t.Cleanup(func() { runOperationalVtyshCommand = orig })
	runOperationalVtyshCommand = func(_ context.Context, cmd string) (string, error) {
		switch cmd {
		case "show ip route 203.0.113.5 json":
			return `{"203.0.113.0/24":[{"protocol":"bgp","metric":20,"selected":true,"nexthops":[{"ip":"192.0.2.1","interfaceName":"eth1","active":true}]}]}`, nil
		case "show ipv6 route 2001:db8::5 json":
			return "", errors.New("offline")
		default:
			return "{}", nil
		}
	}
	cfg := model.NewRouterConfig()
	cfg.Interfaces["eth0"] = &model.InterfaceConfig{Units: map[int]*model.Unit{0: {Family: map[string]*model.AddressFamily{"inet": {Input: "edge"}}}}}
	cfg.Interfaces["eth1"] = &model.InterfaceConfig{}
	cfg.Protocols = &model.ProtocolsConfig{SegmentRouting: &config.SegmentRoutingConfig{
		Policies: []config.SegmentPolicy{
			{Name: "labels", Segments: []string{"16001", "16002"}},
			{Name: "sids", Source: "2001:db8::1", Segments: []string{"2001:db8:1::1", "2001:db8:2::1"}},
		},
		Steering: []config.SegmentSteering{{Prefix: "203.0.113.0/24", Policy: "labels"}, {Prefix: "2001:db8::/64", Policy: "sids"}},
	}}
	eng := engine.NewEngine(nil, testLogger())
	eng.InitializeRunning(cfg, 1)
	srv := NewServer(eng, &fakeStore{}, testLogger())
	srv.SetInterfaceStateCollector(&diagnosticCollector{})
	c := operationalClient(t, srv)
	for _, tc := range []struct {
		src, dst, ingress string
		want              []string
	}{
		{"192.0.2.5", "203.0.113.5", "eth0", []string{"edge term temporary discard", "FRR: 203.0.113.0/24 bgp via 192.0.2.1 interface eth1", "SR-MPLS policy labels", "Effective MTU: 1496"}},
		{"2001:db8::1", "2001:db8::5", "", []string{"FRR: unavailable (offline)", "SRv6 policy sids", "First SID 2001:db8:1::1", "Effective MTU: 1420", "Neighbor has no FIB entry", "recursive table 42", "missing interface index 8", "drop preference"}},
	} {
		got, err := c.GetForwardingPath(t.Context(), &apiv1.GetForwardingPathRequest{Source: tc.src, Destination: tc.dst, Ingress: tc.ingress})
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range tc.want {
			if !strings.Contains(got, want) {
				t.Errorf("missing %q in %s", want, got)
			}
		}
	}
	if text, err := c.GetForwardingPath(t.Context(), &apiv1.GetForwardingPathRequest{Source: "192.0.2.5", Destination: "198.51.100.1"}); err == nil || text != "" {
		t.Fatalf("partial output: %q %v", text, err)
	}
}
