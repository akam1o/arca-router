package grpc

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/akam1o/arca-router/internal/engine"
	"github.com/akam1o/arca-router/internal/model"
	sbfrr "github.com/akam1o/arca-router/internal/southbound/frr"
	"github.com/akam1o/arca-router/internal/store/sqlite"
	"github.com/akam1o/arca-router/pkg/config"
	googlegrpc "google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
)

func TestSQLiteSessionHistoryRoundTrip(t *testing.T) {
	ctx := t.Context()
	parse := func(text string) (*model.RouterConfig, error) {
		cfg, err := config.NewParser(strings.NewReader(text)).Parse()
		if err != nil {
			return nil, err
		}
		return model.FromLegacyConfig(cfg), nil
	}
	st, err := sqlite.NewFromPath(filepath.Join(t.TempDir(), "config.db"), sqlite.WithLegacyTextParser(parse))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	base, err := parse("set system host-name initial")
	if err != nil {
		t.Fatal(err)
	}
	first, err := st.SaveCommit(ctx, model.NewSnapshot(base, 1, "alice", "initial"))
	if err != nil {
		t.Fatal(err)
	}
	eng := engine.NewEngine(nil, testLogger())
	eng.InitializeRunning(base, 1)
	srv := NewServer(eng, st, testLogger())
	srv.SetConfigTextParser(parse)
	c := operationalClient(t, srv)
	id, err := c.CreateSession(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.AcquireLock(ctx, id, "alice"); err != nil {
		t.Fatal(err)
	}
	if err := c.EditCandidate(ctx, id, "set system host-name discarded"); err != nil {
		t.Fatal(err)
	}
	if err := c.Discard(ctx, id); err != nil {
		t.Fatal(err)
	}
	if diff, changed, err := c.Diff(ctx, id); err != nil || changed {
		t.Fatalf("discard left edits: %q, %v", diff, err)
	}
	if err := c.ReplaceCandidateWithBase(ctx, id, "set system host-name second", 1); err != nil {
		t.Fatal(err)
	}
	second, version, err := c.Commit(ctx, id, "alice", "rename")
	if err != nil || version != 2 || second == first {
		t.Fatalf("commit: %s v%d, %v", second, version, err)
	}
	third, version, err := c.Rollback(ctx, id, first, "alice", "restore")
	if err != nil || version != 3 || third == first || third == second {
		t.Fatalf("rollback: %s v%d, %v", third, version, err)
	}
	if text, v, err := c.GetRunningUnredacted(ctx); err != nil || v != 3 || !strings.Contains(text, "host-name initial") {
		t.Fatalf("running after rollback: %q v%d, %v", text, v, err)
	}
	page, err := c.ListHistory(ctx, 2, 0)
	if err != nil || len(page) != 2 || page[0].CommitID != third || !page[0].IsRollback || page[1].CommitID != second || page[1].IsRollback {
		t.Fatalf("latest history: %+v, %v", page, err)
	}
	page, err = c.ListHistory(ctx, 2, 2)
	if err != nil || len(page) != 1 || page[0].CommitID != first {
		t.Fatalf("earliest history: %+v, %v", page, err)
	}
	if err := c.ReleaseLock(ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.Rollback(ctx, id, second, "alice", ""); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("unlocked rollback: %v", err)
	}
	if err := c.CloseSession(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := c.AcquireLock(ctx, id, "alice"); status.Code(err) != codes.NotFound {
		t.Fatalf("closed session lock: %v", err)
	}
}

// Exercise the public client, protobuf adapters and server without host sockets.
func operationalClient(t *testing.T, srv *Server) *Client {
	t.Helper()
	lis := bufconn.Listen(1 << 20)
	done := make(chan error, 1)
	go func() { done <- srv.Serve(lis) }()
	t.Cleanup(func() {
		srv.Stop()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	conn, err := googlegrpc.NewClient("passthrough:///router",
		googlegrpc.WithTransportCredentials(insecure.NewCredentials()),
		googlegrpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return lis.DialContext(ctx)
		}))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	client, err := clientFromConn(ctx, conn, "router")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client
}

func checkTelemetryStream(t *testing.T, c *Client, want map[string]string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var paths []string
	for path := range want {
		paths = append(paths, path)
	}
	stream, err := c.SubscribeTelemetry(ctx, paths, 0, true)
	if err != nil {
		t.Fatal(err)
	}
	for i := range len(paths) {
		e, err := stream.Recv()
		if err != nil {
			t.Fatalf("event %d: %v", i, err)
		}
		value, ok := want[e.Path]
		if !ok || e.Sequence != uint64(i+1) || e.Timestamp.IsZero() || e.PayloadBytes != len(e.JSONPayload) || e.PayloadSchema == "" || !json.Valid([]byte(e.JSONPayload)) || !strings.Contains(e.JSONPayload, value) {
			t.Errorf("expected %q in snapshot: %+v", value, e)
		}
		delete(want, e.Path)
	}
	if _, err := stream.Recv(); err != io.EOF {
		t.Errorf("expected EOF, got %v", err)
	}
}

func TestOperationalStateRoundTrip(t *testing.T) {
	eng := engine.NewEngine(nil, testLogger())
	eng.InitializeRunning(&model.RouterConfig{
		System: &model.SystemConfig{HostName: "edge"},
		RoutingInstances: map[string]*model.RoutingInstance{"blue": {
			InstanceType: "vrf", RouteDistinguisher: "65000:100", VRFImport: []string{"blue-in"},
			VRFTargetExport: []string{"target:65000:200"}, Interfaces: []string{"eth0"},
		}},
	}, 1)
	srv := NewServer(eng, &fakeStore{}, testLogger())
	const packets = 1<<40 + 3
	srv.SetInterfaceStateCollector(&fakeInterfaceStateCollector{states: map[string]*model.InterfaceState{
		"eth0": {
			Name: "eth0", Speed: 10_000_000_000, IPv6TableID: 100,
			Counters: &model.InterfaceCounters{RxPackets: packets},
			Queues: &model.InterfaceQueues{
				Rx: []model.InterfaceRxQueue{{QueueID: 2, WorkerID: 4, Mode: "adaptive"}},
				Tx: []model.InterfaceTxQueue{{QueueID: 3, Shared: true, Threads: []uint32{0, 4}}},
			},
		},
		"eth1": {Name: "eth1"},
	}})
	at := time.Unix(1700000042, 123456789).UTC()
	srv.SetLCPReconciliationSource(fakeLCPReconciliationSource{info: LCPReconciliationInfo{
		LastRun: at, PairCount: 3, Inconsistencies: []string{"missing pair"},
	}})
	srv.SetHAStatusSource(fakeHAStatusSource{info: HAStatusInfo{
		Configured: true, ClusterNodes: 2, FRRBFDLastCheck: at, FRRBFDDownPeers: 1, FRRBFDIssues: []string{"peer down"},
	}})
	srv.SetBFDOperationalSource(fakeBFDOperationalSource{status: sbfrr.BFDOperationalStatus{
		LastRun: at, ConfiguredPeers: 1, DownPeers: 1,
		Peers: []sbfrr.BFDPeerOperationalStatus{{Peer: "192.0.2.1", Status: "down", Diagnostic: "expired", RxFailPackets: 7}},
	}})
	c := operationalClient(t, srv)
	ctx := t.Context()
	checkTelemetryStream(t, c, map[string]string{
		"/interfaces": "1099511627779", "/routing-instances": "blue-in", "/bfd": "expired", "/ha": "peer down", "/lcp": "missing pair",
	})
	if info, err := c.GetSystemInfo(ctx); err != nil || info.Hostname != "edge" || info.Version != "unknown" {
		t.Fatalf("system: %+v, %v", info, err)
	}
	srv.SetVersion("1.8.0")
	srv.started = time.Now().Add(-90 * time.Second)
	if info, err := c.GetSystemInfo(ctx); err != nil || info.Version != "1.8.0" || info.UptimeSecs < 90 || info.UptimeSecs > 150 {
		t.Fatalf("system: %+v, %v", info, err)
	}
	instances, err := c.GetRoutingInstances(ctx)
	if err != nil || len(instances) != 1 || instances[0].IPv6TableID != 100 ||
		!slices.Equal(instances[0].ImportPolicies, []string{"blue-in"}) ||
		!slices.Equal(instances[0].ExportTargets, []string{"target:65000:200"}) {
		t.Fatalf("instances: %+v, %v", instances, err)
	}
	ports, err := c.GetInterfaces(ctx, "eth0")
	if err != nil || len(ports) != 1 || ports[0].Name != "eth0" {
		t.Fatalf("filtered interfaces: %+v, %v", ports, err)
	}
	p := ports[0]
	if p.Speed != 10_000_000_000 || p.RxPackets != packets || p.IPv6TableID != 100 ||
		len(p.RxQueues) != 1 || p.RxQueues[0].WorkerID != 4 || p.RxQueues[0].Mode != "adaptive" ||
		len(p.TxQueues) != 1 || !p.TxQueues[0].Shared || !slices.Equal(p.TxQueues[0].Threads, []uint32{0, 4}) {
		t.Fatalf("lost interface state: %+v", p)
	}
	lcp, err := c.GetLCPReconciliation(ctx)
	if err != nil || !lcp.LastRun.Equal(at) || lcp.PairCount != 3 || !slices.Equal(lcp.Inconsistencies, []string{"missing pair"}) {
		t.Fatalf("LCP: %+v, %v", lcp, err)
	}
	ha, err := c.GetHAStatus(ctx)
	if err != nil || !ha.Configured || ha.ClusterNodes != 2 || !ha.FRRBFDLastCheck.Equal(at) ||
		ha.FRRBFDDownPeers != 1 || !slices.Equal(ha.FRRBFDIssues, []string{"peer down"}) {
		t.Fatalf("HA: %+v, %v", ha, err)
	}
	bfd, err := c.GetBFDStatus(ctx)
	if err != nil || !bfd.LastRun.Equal(at) || bfd.DownPeers != 1 || len(bfd.Peers) != 1 ||
		bfd.Peers[0].Diagnostic != "expired" || bfd.Peers[0].RxFailPackets != 7 {
		t.Fatalf("BFD: %+v, %v", bfd, err)
	}
}

func TestFRRClientRoundTrip(t *testing.T) {
	orig := runOperationalVtyshCommand
	t.Cleanup(func() { runOperationalVtyshCommand = orig })
	runOperationalVtyshCommand = func(_ context.Context, cmd string) (string, error) {
		switch cmd {
		case "show ip route json":
			return `{"192.0.2.0/24":[{"protocol":"connected","selected":true}]}`, nil
		case "show ipv6 route json":
			return `{"2001:db8::/64":[{"protocol":"bgp","selected":true,"metric":20,"nexthops":[{"ip":"fe80::1","interfaceName":"eth0","active":true}]}]}`, nil
		case "show bgp summary json":
			return `{"ipv6Unicast":{"peers":{"2001:db8::1":{"remoteAs":4200000000,"state":"Established","pfxRcd":42}}}}`, nil
		case "show ip ospf neighbor json":
			return `{"neighbors":{"10.0.0.2":[{"ifaceAddress":"192.0.2.2","ifaceName":"eth0","state":"Full/DR"}]}}`, nil
		case "show ipv6 ospf6 neighbor json":
			return `{"neighbors":[{"neighborId":"10.0.0.3","linkLocalAddress":"fe80::1","interfaceName":"eth0","state":"Full","role":"Backup","duration":"00:01:05"}]}`, nil
		case "show bgp summary", "show bgp neighbor 192.0.2.1", "show bgp ipv6 unicast neighbors 2001:db8::1 routes",
			"show ipv6 ospf6 neighbor", "show vrrp", "show bfd peer 192.0.2.1 counters":
			return cmd, nil
		default:
			return "", fmt.Errorf("unexpected command %q", cmd)
		}
	}
	c := operationalClient(t, NewServer(engine.NewEngine(nil, testLogger()), &fakeStore{}, testLogger()))
	ctx := t.Context()
	checkTelemetryStream(t, c, map[string]string{"/routing/bgp/neighbors": "4200000000", "/routing/ospf/neighbors": "10.0.0.2", "/routing/ospf3/neighbors": "10.0.0.3"})
	routes, err := c.GetRoutes(ctx, "", "bgp")
	if err != nil || len(routes) != 1 || routes[0].Prefix != "2001:db8::/64" ||
		routes[0].NextHop != "fe80::1" || routes[0].Metric != 20 || !routes[0].Active {
		t.Fatalf("routes: %+v, %v", routes, err)
	}
	bgp, err := c.GetBGPNeighbors(ctx)
	if err != nil || len(bgp) != 1 || bgp[0].PeerAS != 4200000000 || bgp[0].PrefixReceived != 42 {
		t.Fatalf("BGP peers: %+v, %v", bgp, err)
	}
	ospf, err := c.GetOSPFNeighbors(ctx, addressFamilyIPv6)
	if err != nil || len(ospf) != 1 || ospf[0].Role != "Backup" || ospf[0].UptimeSecs != 65 {
		t.Fatalf("OSPF peers: %+v, %v", ospf, err)
	}
	for want, call := range map[string]func() (string, error){
		"show bgp summary":                                   func() (string, error) { return c.GetBGPSummaryText(ctx) },
		"show bgp neighbor 192.0.2.1":                        func() (string, error) { return c.GetBGPNeighborText(ctx, "192.0.2.1") },
		"show bgp ipv6 unicast neighbors 2001:db8::1 routes": func() (string, error) { return c.GetBGPRoutesText(ctx, "2001:db8::1", "routes") },
		"show ipv6 ospf6 neighbor":                           func() (string, error) { return c.GetOSPFNeighborsText(ctx, addressFamilyIPv6) },
		"show vrrp":                                          func() (string, error) { return c.GetVRRPText(ctx) },
		"show bfd peer 192.0.2.1 counters":                   func() (string, error) { return c.GetBFDText(ctx, "192.0.2.1", false, true) },
	} {
		if got, err := call(); err != nil || got != want {
			t.Errorf("%s: got %q, %v", want, got, err)
		}
	}
	if _, err := c.GetBFDText(ctx, "", true, true); err == nil {
		t.Error("accepted incompatible BFD flags")
	}
}
