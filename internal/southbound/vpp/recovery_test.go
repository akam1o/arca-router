package vpp

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/akam1o/arca-router/internal/engine"
	"github.com/akam1o/arca-router/internal/model"
	"github.com/akam1o/arca-router/pkg/device"
	"github.com/akam1o/arca-router/pkg/frr"
	pkgvpp "github.com/akam1o/arca-router/pkg/vpp"
)

func TestReplayLCPPairOwnership(t *testing.T) {
	for _, state := range []string{"existing", "foreign", "created", "replaced"} {
		t.Run(state, func(t *testing.T) {
			ctx := t.Context()
			client := pkgvpp.NewMockClient()
			if err := client.Connect(ctx); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = client.Close() })
			const name = "ge-0/0/0"
			const linux = "ge0-0-0"
			iface, err := client.CreateInterface(ctx, &pkgvpp.CreateInterfaceRequest{Type: pkgvpp.InterfaceTypeAVF, Name: name})
			if err != nil {
				t.Fatal(err)
			}
			idx := iface.SwIfIndex
			p := NewVPPPlugin(client, nil, testLogger())
			p.lcpManager = pkgvpp.NewLCPStateManagerWithPersistence(client, filepath.Join(t.TempDir(), "pairs.json"))
			p.replayAccess = map[int]*evpnAccess{}
			p.replayPairs = map[uint32]string{}
			if state == "existing" || state == "foreign" {
				prior := linux
				if state == "foreign" {
					prior = "other0"
				}
				if err := client.CreateLCPInterface(ctx, idx, prior); err != nil {
					t.Fatal(err)
				}
				p.replayPairs[idx] = prior
			}
			var undo []func(context.Context) error
			err = p.adoptExistingInterface(ctx, name, idx, &undo)
			if state == "foreign" {
				if err == nil || !strings.Contains(err.Error(), "foreign") || len(undo) != 0 {
					t.Fatalf("foreign adoption: %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if state == "existing" || state == "foreign" {
				pair, err := client.GetLCPInterface(ctx, idx)
				if err != nil || pair.LinuxIfName != p.replayPairs[idx] || len(undo) != 0 {
					t.Fatalf("pre-existing pair: %+v %v", pair, err)
				}
				return
			}
			if len(undo) != 1 || !p.hasReplayPair(idx, linux) {
				t.Fatal("missing replay pair or undo")
			}
			if state == "replaced" {
				if err := client.DeleteLCPInterface(ctx, idx); err != nil {
					t.Fatal(err)
				}
				if err := client.CreateLCPInterface(ctx, idx, "other0"); err != nil {
					t.Fatal(err)
				}
				if err := undo[0](ctx); err == nil || !strings.Contains(err.Error(), "foreign") {
					t.Fatalf("undo: %v", err)
				}
				if pair, err := client.GetLCPInterface(ctx, idx); err != nil || pair.LinuxIfName != "other0" {
					t.Fatalf("replacement lost: %+v %v", pair, err)
				}
				return
			}
			for range 2 {
				if err := undo[0](ctx); err != nil {
					t.Fatal(err)
				}
			}
			if pairs, err := client.ListLCPInterfaces(ctx); err != nil || len(pairs) != 0 || p.hasReplayPair(idx, linux) {
				t.Fatalf("replay pair survived undo: %+v %v", pairs, err)
			}
		})
	}
}

func TestRecoveryNeighborScope(t *testing.T) {
	cfg := &model.RouterConfig{Interfaces: map[string]*model.InterfaceConfig{
		"ge-0/0/0": {Units: map[int]*model.Unit{0: {Family: map[string]*model.AddressFamily{
			"inet":  {Addresses: []string{"192.0.2.1/25"}},
			"inet6": {Addresses: []string{"2001:db8::1/64"}},
		}}}},
	}}
	for addr, want := range map[string]bool{
		"192.0.2.2": true, "2001:db8::2": true, "192.0.2.0": false, "192.0.2.127": false,
		"192.0.2.128": false, "2001:db8::1": false, "fe80::1": false,
	} {
		if connectedNeighbor(cfg, netip.MustParseAddr(addr)) != want {
			t.Errorf("unexpected recovery neighbor eligibility: %s", addr)
		}
	}
	cfg.RoutingInstances = map[string]*model.RoutingInstance{"blue": {Interfaces: []string{"ge-0/0/0.0"}}}
	if connectedNeighbor(cfg, netip.MustParseAddr("192.0.2.2")) {
		t.Fatal("probed a VRF neighbor in the default table")
	}
}

func TestEVPNResumeChecksLinuxOwnership(t *testing.T) {
	const links = `[
		{"ifname":"arb10020","ifalias":"owned","linkinfo":{"info_kind":"bridge"}},
		{"ifname":"ara10020","ifalias":"owned","master":"arb10020","linkinfo":{"info_kind":"dummy"}},
		{"ifname":"arv10020","ifalias":"owned","master":"arb10020","linkinfo":{"info_kind":"vxlan",
		 "info_data":{"id":10020,"local":"192.0.2.1","port":4789,"learning":false}}}
	]`
	p := NewVPPPlugin(pkgvpp.NewMockClient(), nil, testLogger())
	v := &dynamicVNI{plan: evpnVXLANPlan{vni: 10020}, local: netip.MustParseAddr("192.0.2.1"), tag: "owned"}
	input := links
	p.evpnCommand = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if args[0] != "-j" {
			t.Fatalf("unexpected mutation: %s %v", name, args)
		}
		if name == "ip" {
			return []byte(input), nil
		}
		return []byte(`[
			{"mac":"02:00:00:00:00:01","master":"arb10020","state":"static","flags":["extern_learn"]},
			{"mac":"02:00:00:00:00:02","master":"arb10020","state":"permanent"}
		]`), nil
	}
	for _, change := range [][2]string{
		{"owned", "foreign"},
		{"192.0.2.1", "192.0.2.2"},
		{"4789", "9999"},
		{"false", "true"},
		{"dummy", "veth"},
		{`"master":"arb10020"`, `"master":"other"`},
		{"[", `[{"ifname":"extra","master":"arb10020"},`},
	} {
		input = strings.Replace(links, change[0], change[1], 1)
		if err := p.resumeAccess(t.Context(), v); err == nil || v.access != nil {
			t.Fatalf("adopted conflicting Linux VNI: %v", change)
		}
	}
	input = links
	if err := p.resumeAccess(t.Context(), v); err != nil {
		t.Fatal(err)
	}
	if len(v.access.advertised) != 1 || !v.access.advertised[[6]byte{2, 0, 0, 0, 0, 1}] {
		t.Fatal("did not recover exactly the managed advertisement")
	}
}

type inventoryClient struct {
	*pkgvpp.MockClient
	inventory *pkgvpp.EVPNInventory
}

func (c *inventoryClient) InspectEVPN(context.Context, pkgvpp.BridgeDomain, netip.Addr, uint32) (*pkgvpp.EVPNInventory, error) {
	return c.inventory, nil
}

func TestEVPNResumeRequiresPersistedStartup(t *testing.T) {
	ctx := t.Context()
	client := &inventoryClient{MockClient: pkgvpp.NewMockClient()}
	p := NewVPPPlugin(client, nil, testLogger())
	if err := p.Init(ctx); err != nil {
		t.Fatal(err)
	}
	plan := evpnVXLANPlan{vni: 10020, bridgeID: 10020, dynamic: true,
		request: pkgvpp.VXLANRequest{VNI: 10020, SourceAddress: net.ParseIP("192.0.2.1")}}
	if err := p.addDynamicVNI(ctx, plan, nil); err != nil {
		t.Fatal(err)
	}
	peer := netip.MustParseAddr("192.0.2.2")
	mac := [6]byte{2, 0, 0, 0, 0, 2}
	want := frr.EVPNState{Peers: map[netip.Addr]bool{peer: true}, MACs: map[[6]byte]netip.Addr{mac: peer}}
	if err := p.reconcileEVPN(ctx, p.evpnSync[10020], want); err != nil {
		t.Fatal(err)
	}
	idx := p.evpnSync[10020].tunnels[peer].index
	client.inventory = &pkgvpp.EVPNInventory{Tunnels: map[netip.Addr]uint32{peer: idx}, MACs: want.MACs}
	next := NewVPPPlugin(client, nil, testLogger())
	if err := next.addDynamicVNI(ctx, plan, nil); err == nil || len(next.evpnSync) != 0 {
		t.Fatal("ordinary commit adopted pre-existing VNI")
	}
	next.SetEVPNStartupRecovery(true)
	if err := next.addDynamicVNI(ctx, plan, nil); err != nil {
		t.Fatal(err)
	}
	if err := next.Close(); err != nil {
		t.Fatal(err)
	}
	if err := client.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	if got, ok := client.EVPNMAC(10020, mac); !ok || got != idx {
		t.Fatal("failed startup tore down inherited forwarding state")
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestAPISocketWatchReplacement(t *testing.T) {
	t.Chdir(t.TempDir()) // sockaddr_un paths are limited on macOS.
	const path = "api.sock"
	watch := apiSocketWatch{path: path}
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if watch.replaced() {
		t.Fatal("regular file triggered recovery")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	first, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	closeListener := func(l net.Listener) {
		if err := l.Close(); err != nil {
			t.Errorf("close test listener: %v", err)
		}
	}
	defer closeListener(first)
	if !watch.replaced() || watch.replaced() {
		t.Fatal("expected exactly one signal for a live socket")
	}
	next, err := net.Listen("unix", path+".new")
	if err != nil {
		t.Fatal(err)
	}
	defer closeListener(next)
	if err := os.Rename(path+".new", path); err != nil {
		t.Fatal(err)
	}
	if !watch.replaced() || watch.replaced() {
		t.Fatal("missed atomic socket replacement or retriggered it")
	}
}

type restartClient struct {
	*pkgvpp.MockClient
	pid uint32
}

func TestReconciliationRetriesReplacement(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		client := &restartClient{MockClient: pkgvpp.NewMockClient(), pid: 101}
		p := NewVPPPlugin(client, nil, testLogger())
		if err := p.Init(ctx); err != nil {
			t.Fatal(err)
		}
		eng := engine.NewEngine([]engine.Plugin{p}, testLogger())
		if err := eng.ApplyInitial(ctx, model.NewRouterConfig(), 17); err != nil {
			t.Fatal(err)
		}
		p.StartReconciliation(ctx, eng)
		defer p.stopReconciliation()
		synctest.Wait()
		p.mu.Lock()
		client.pid = 102
		client.ListInterfacesError = errors.New("discovery unavailable")
		p.mu.Unlock()
		time.Sleep(3100 * time.Millisecond)
		synctest.Wait()
		p.mu.Lock()
		pid := p.vppPID
		client.ListInterfacesError = nil
		p.mu.Unlock()
		if status := p.RecoveryStatus(); status.ReplayFailures != 1 || status.ReplaySuccesses != 0 || pid != 101 {
			t.Fatalf("failed discovery published PID: %+v", status)
		}
		time.Sleep(3 * time.Second)
		synctest.Wait()
		status := p.RecoveryStatus()
		p.mu.RLock()
		pid = p.vppPID
		p.mu.RUnlock()
		if status.ReplayFailures != 1 || status.ReplaySuccesses != 1 || status.LastPIDToRestore != 3*time.Second || pid != 102 {
			t.Fatalf("retry: %+v", status)
		}
		if err := p.Close(); err != nil {
			t.Fatal(err)
		}
		client.pid = 103
		time.Sleep(6 * time.Second)
		if p.RecoveryStatus() != status {
			t.Fatal("reconciliation continued after close")
		}
	})
}

type neighborRecorder struct {
	*pkgvpp.MockClient
	targets []netip.Addr
}

func (c *neighborRecorder) ProbeNeighbor(ctx context.Context, target netip.Addr) error {
	if _, ok := ctx.Deadline(); !ok {
		return errors.New("unbounded probe")
	}
	c.targets = append(c.targets, target)
	return errors.New("ping plugin unavailable")
}

func TestWarmNeighborsContinuesAfterProbeFailure(t *testing.T) {
	client := &neighborRecorder{MockClient: pkgvpp.NewMockClient()}
	p := NewVPPPlugin(client, nil, testLogger())
	cfg := model.NewRouterConfig()
	cfg.Interfaces["eth0"] = &model.InterfaceConfig{Units: map[int]*model.Unit{0: {Family: map[string]*model.AddressFamily{
		"inet": {Addresses: []string{"192.0.2.1/24"}}, "inet6": {Addresses: []string{"2001:db8::1/64"}},
	}}}}
	first, last := netip.MustParseAddr("192.0.2.2"), netip.MustParseAddr("2001:db8::2")
	targets := []netip.Addr{first, netip.MustParseAddr("198.51.100.1"), last}
	p.SetRecoveryNeighbors(targets)
	targets[0] = last
	p.warmNeighbors(t.Context(), cfg)
	if len(client.targets) != 2 || client.targets[0] != first || client.targets[1] != last {
		t.Fatal(client.targets)
	}
}

func (c *restartClient) ProcessID(ctx context.Context) (uint32, error) {
	return c.pid, ctx.Err()
}

type staleProbeClient struct {
	*restartClient
	stale    bool
	qosReads int
}

func (c *staleProbeClient) ProcessID(ctx context.Context) (uint32, error) {
	if c.stale {
		c.stale = false
		probe, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		<-probe.Done()
		return 0, probe.Err()
	}
	return c.restartClient.ProcessID(ctx)
}

func (c *staleProbeClient) GetQoSCapabilities(ctx context.Context) (pkgvpp.QoSCapabilities, error) {
	c.qosReads++
	return c.MockClient.GetQoSCapabilities(ctx)
}

func TestMonitorAPIReportsStallWithoutReplaying(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client := &staleProbeClient{restartClient: &restartClient{MockClient: pkgvpp.NewMockClient(), pid: 101}}
		var log bytes.Buffer
		p := NewVPPPlugin(client, nil, slog.New(slog.NewTextHandler(&log, nil)))
		p.vppPID = client.pid
		client.stale = true
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan struct{})
		go func() {
			defer close(done)
			p.monitorAPI(ctx)
		}()
		synctest.Wait()
		time.Sleep(86 * time.Millisecond)
		cancel()
		<-done
		if got := p.RecoveryStatus(); got != (RecoveryStatus{APITimeouts: 1}) {
			t.Fatalf("unexpected stall counters: %+v", got)
		}
		if strings.Count(log.String(), "VPP API response timeout") != 1 ||
			!strings.Contains(log.String(), "VPP API responsive again") || p.vppPID != 101 || client.qosReads != 0 {
			t.Fatalf("unexpected same-PID recovery: %s", log.String())
		}
	})
}

func TestSocketReplacementBoundsOnlyStaleProbe(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		client := &staleProbeClient{restartClient: &restartClient{MockClient: pkgvpp.NewMockClient(), pid: 101}}
		p := NewVPPPlugin(client, nil, testLogger())
		if err := p.Init(ctx); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = p.Close() })
		eng := engine.NewEngine([]engine.Plugin{p}, testLogger())
		if err := eng.ApplyInitial(ctx, model.NewRouterConfig(), 17); err != nil {
			t.Fatal(err)
		}
		for _, pid := range []uint32{101, 102} {
			client.pid, client.stale, client.qosReads = pid, true, 0
			start := time.Now()
			if err := p.reconcileProcess(ctx, eng, true); err != nil {
				t.Fatal(err)
			}
			if elapsed := time.Since(start); elapsed != 50*time.Millisecond {
				t.Fatalf("stale API wait: %v", elapsed)
			}
			wantReads := 0
			if pid == 102 {
				wantReads = 1
			}
			if p.vppPID != pid || client.qosReads != wantReads {
				t.Fatalf("pid=%d, QoS reads=%d", p.vppPID, client.qosReads)
			}
			if got := p.RecoveryStatus(); got.ReplaySuccesses != uint64(wantReads) || got.ReplayFailures != 0 {
				t.Fatalf("unexpected reconnect counters: %+v", got)
			}
		}
	})
}

func TestStaticToDynamicVXLAN(t *testing.T) {
	ctx := t.Context()
	client := &restartClient{MockClient: pkgvpp.NewMockClient(), pid: 101}
	p := NewVPPPlugin(client, nil, testLogger())
	if err := p.Init(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	const port = "ge-0/0/0"
	p.ifaceIndex[port] = 42
	before := model.NewRouterConfig()
	before.Interfaces[port] = &model.InterfaceConfig{}
	static := before.Clone()
	static.Protocols = &model.ProtocolsConfig{EVPN: &model.EVPNConfig{VNIs: map[int]*model.EVPNVNI{
		10020: {VNI: 10020, Type: "l2", BridgeDomain: "lab", SourceInterface: port, SourceAddress: "192.0.2.1", RemoteVTEP: "192.0.2.2"},
	}}}
	if err := p.ApplyChanges(ctx, engine.ComputeDiff(before, static)); err != nil {
		t.Fatal(err)
	}
	if p.vppPID != client.pid || len(p.evpnSync) != 0 {
		t.Fatal("static VXLAN requires VPP monitoring only")
	}
	dynamic := static.Clone()
	dynamic.Protocols.EVPN.VNIs[10020].RemoteVTEP = ""
	if err := p.ApplyChanges(ctx, engine.ComputeDiff(static, dynamic)); err != nil {
		t.Fatal(err)
	}
	if p.vppPID != client.pid || p.evpnSync[10020] == nil {
		t.Fatal("dynamic VNI did not start monitoring")
	}
}

func TestRecoveryStatusConcurrentReplay(t *testing.T) {
	ctx := t.Context()
	client := &restartClient{MockClient: pkgvpp.NewMockClient(), pid: 101}
	p := NewVPPPlugin(client, nil, testLogger())
	if err := p.Init(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	eng := engine.NewEngine([]engine.Plugin{p}, testLogger())
	if err := eng.ApplyInitial(ctx, model.NewRouterConfig(), 17); err != nil {
		t.Fatal(err)
	}
	client.pid++
	done := make(chan error, 1)
	go func() { done <- p.ensureProcess(ctx, eng) }()
	for range 1000 {
		s := p.RecoveryStatus()
		if (s.ReplaySuccesses == 0) != s.LastRestore.IsZero() {
			t.Errorf("inconsistent recovery snapshot: %+v", s)
			break
		}
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := p.RecoveryStatus(); got.ReplaySuccesses != 1 {
		t.Fatalf("expected one successful replay: %+v", got)
	}
}

func TestLCPReplayFailureDoesNotPublishNewPID(t *testing.T) {
	ctx := t.Context()
	client := &restartClient{MockClient: pkgvpp.NewMockClient(), pid: 101}
	const port = "ge-0/0/0"
	p := NewVPPPlugin(client, &device.HardwareConfig{Interfaces: []device.PhysicalInterface{
		{Name: port, PCI: "0000:03:00.0", Driver: "avf"},
	}}, testLogger())
	if err := p.Init(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	cfg := model.NewRouterConfig()
	cfg.Interfaces[port] = &model.InterfaceConfig{}
	eng := engine.NewEngine([]engine.Plugin{p}, testLogger())
	if err := eng.ApplyInitial(ctx, cfg, 17); err != nil {
		t.Fatal(err)
	}
	old := p.lcpManager
	client.Reset()
	client.pid++
	if err := client.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	client.CreateLCPInterfaceError = errors.New("pair creation unavailable")
	client.ConnectError = errors.New("not listening")
	if err := p.ensureProcess(ctx, eng); err == nil || p.RecoveryStatus() != (RecoveryStatus{}) {
		t.Fatalf("reconnect affected replay metrics: %v, %+v", err, p.RecoveryStatus())
	}
	client.ConnectError = nil
	// Unlike the production client, the mock rejects Close while disconnected.
	if err := client.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	if err := p.ensureProcess(ctx, eng); err == nil || p.vppPID != 101 || p.lcpManager != old {
		t.Fatalf("published failed LCP replay: %v", err)
	}
	if got := p.RecoveryStatus(); got != (RecoveryStatus{ReplayFailures: 1}) {
		t.Fatalf("unexpected failure counters: %+v", got)
	}
	started := p.recoveryStarted
	client.CreateLCPInterfaceError = nil
	if err := p.ensureProcess(ctx, eng); err != nil {
		t.Fatal(err)
	}
	if pairs := p.lcpManager.List(); len(pairs) != 1 || pairs[0].LinuxIfName != "ge0-0-0" || p.vppPID != 102 {
		t.Fatalf("incomplete retry: PID=%d pairs=%v", p.vppPID, pairs)
	}
	got := p.RecoveryStatus()
	if got.ReplaySuccesses != 1 || got.ReplayFailures != 1 || got.LastRestore.IsZero() ||
		got.LastPIDToRestore != got.LastRestore.Sub(started) {
		t.Fatalf("unexpected retry measurements: %+v", got)
	}
	client.Reset()
	client.pid++
	if err := client.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	client.CreateLCPInterfaceError = errors.New("pair creation unavailable")
	if err := p.ensureProcess(ctx, eng); err == nil {
		t.Fatal("expected another replay failure")
	}
	got.ReplayFailures++
	if current := p.RecoveryStatus(); current != got {
		t.Fatalf("failed replay changed last success: %+v", current)
	}
}

func TestEVPNRecoveryRetriesIncompleteReplay(t *testing.T) {
	ctx := t.Context()
	client := &restartClient{MockClient: pkgvpp.NewMockClient(), pid: 101}
	const port = "ge-0/0/0"
	p := NewVPPPlugin(client, &device.HardwareConfig{Interfaces: []device.PhysicalInterface{
		{Name: port, PCI: "0000:03:00.0", Driver: "avf"},
	}}, testLogger())
	if err := p.Init(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	eng := engine.NewEngine([]engine.Plugin{p}, testLogger())
	cfg := model.NewRouterConfig()
	cfg.Interfaces[port] = &model.InterfaceConfig{}
	cfg.Protocols = &model.ProtocolsConfig{EVPN: &model.EVPNConfig{VNIs: map[int]*model.EVPNVNI{
		10020: {VNI: 10020, Type: "l2", BridgeDomain: "lab", SourceInterface: port, SourceAddress: "192.0.2.1"},
	}}}
	if err := eng.ApplyInitial(ctx, cfg, 17); err != nil {
		t.Fatal(err)
	}
	peer := netip.MustParseAddr("192.0.2.2")
	mac := [6]byte{2, 0, 0, 0, 0, 2}
	read := func(context.Context, int, netip.Addr) (frr.EVPNState, error) {
		return frr.EVPNState{Peers: map[netip.Addr]bool{peer: true}, MACs: map[[6]byte]netip.Addr{mac: peer}}, nil
	}
	p.syncEVPN(ctx, read)
	previous := p.evpnSync[10020]
	if _, ok := client.EVPNMAC(10020, mac); !ok {
		t.Fatal("initial MAC not programmed")
	}
	client.Reset()
	client.pid++
	if err := client.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	if err := eng.Apply(ctx, model.NewRouterConfig(), "test", "delete during restart"); err == nil {
		t.Fatal("commit allowed before VPP recovery")
	}
	client.AddBridgeDomainError = errors.New("bridge API not ready")
	if err := p.ensureProcess(ctx, eng); err == nil || p.evpnSync[10020] != previous || p.HealthCheck(ctx) == nil {
		t.Fatalf("published incomplete replay: %v", err)
	}
	start := p.recoveryStarted
	if start.IsZero() || p.recoveryPID != client.pid {
		t.Fatal("missing first observation of replacement PID")
	}
	client.AddBridgeDomainError = nil
	if err := p.ensureProcess(ctx, eng); err != nil {
		t.Fatal(err)
	}
	if p.recoveryStarted != start || p.recoveryPID != 0 {
		t.Fatal("recovery timing lost retry interval or remained active")
	}
	p.syncEVPN(ctx, read)
	if _, ok := client.EVPNMAC(10020, mac); !ok || p.evpnSync[10020] == previous {
		t.Fatal("unchanged FRR snapshot failed to repopulate new VPP")
	}
	if eng.RunningSnapshot().Version != 17 {
		t.Fatal("recovery changed the committed configuration version")
	}
}
