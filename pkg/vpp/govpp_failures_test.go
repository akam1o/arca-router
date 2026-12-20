package vpp

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/akam1o/arca-router/pkg/vpp/binapi/dev"
	vppif "github.com/akam1o/arca-router/pkg/vpp/binapi/interface"
	"go.fd.io/govpp/adapter"
	"go.fd.io/govpp/adapter/mock"
	"go.fd.io/govpp/core"
)

func TestGovppConnectFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "api.sock")
	c := &govppClient{socketPath: path}
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Millisecond)
		defer cancel()
		if err := c.Connect(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("retry: %v", err)
		}
	})
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := c.Connect(t.Context()); err == nil || !strings.Contains(err.Error(), "not a socket") || c.APISocketPath() != path {
		t.Fatalf("regular file: %v", err)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestGovppCancelledAndDisconnectedWrites(t *testing.T) {
	c, a := transportFixture(t)
	_, ip, err := net.ParseCIDR("192.0.2.1/24")
	if err != nil {
		t.Fatal(err)
	}
	tunnel := VXLANRequest{VNI: 1, SourceAddress: net.ParseIP("192.0.2.1"), DestinationAddress: net.ParseIP("192.0.2.2")}
	check := func(ctx context.Context, cancelled bool) {
		t.Helper()
		_, create := c.CreateVXLAN(ctx, tunnel)
		_, table := c.GetInterfaceTable(ctx, 7, false)
		for op, err := range map[string]error{
			"up": c.SetInterfaceUp(ctx, 7), "down": c.SetInterfaceDown(ctx, 7),
			"address": c.SetInterfaceAddress(ctx, 7, ip), "remove address": c.DeleteInterfaceAddress(ctx, 7, ip),
			"mpls": c.SetMPLSInterface(ctx, 7, true), "add table": c.AddIPTable(ctx, IPTable{ID: 42}),
			"set table": c.SetInterfaceTable(ctx, 7, 42, true), "get table": table,
			"bridge": c.AddBridgeDomain(ctx, BridgeDomain{ID: 1}), "remove bridge": c.DeleteBridgeDomain(ctx, 1),
			"tunnel": create, "remove tunnel": c.DeleteVXLAN(ctx, tunnel), "attach": c.SetInterfaceL2Bridge(ctx, 7, 1, true),
			"pair": c.CreateLCPInterface(ctx, 7, "ge0-0-0"), "unpair": c.DeleteLCPInterface(ctx, 7),
		} {
			if err == nil || cancelled && !errors.Is(err, context.Canceled) || !cancelled && !strings.Contains(err.Error(), "not connected") {
				t.Errorf("%s: %v", op, err)
			}
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	check(ctx, true)
	if _, err := c.ListInterfaceCounters(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	check(t.Context(), false)
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.requests) != 0 {
		t.Fatal("sent request after cancellation")
	}
}

func TestGovppAVFDetachOnPortFailure(t *testing.T) {
	c, a := transportFixture(t)
	a.MockReply(&dev.DevAttachReply{DevIndex: 9})
	a.MockReply(&dev.DevCreatePortIfReply{Retval: -1, ErrorString: "queue unavailable"})
	a.MockReply(&dev.DevDetachReply{})
	got, err := c.CreateInterface(t.Context(), &CreateInterfaceRequest{Type: InterfaceTypeAVF, DeviceInstance: "0000:0A:00.1", NumRxQueues: 4})
	if got != nil || err == nil || !strings.Contains(err.Error(), "queue unavailable") {
		t.Fatalf("create: %+v %v", got, err)
	}
	var detach dev.DevDetach
	a.request(t, 2, &detach)
	if detach.DevIndex != 9 {
		t.Fatal(detach)
	}
}

func TestGovppSecondaryMAC(t *testing.T) {
	c, a := transportFixture(t)
	mac := [6]byte{0, 0, 0x5e, 0, 1, 42}
	for i, add := range []bool{true, false} {
		a.MockReply(&vppif.SwInterfaceAddDelMacAddressReply{})
		if err := c.SetSecondaryMAC(t.Context(), 7, mac, add); err != nil {
			t.Fatal(err)
		}
		var r vppif.SwInterfaceAddDelMacAddress
		a.request(t, i, &r)
		if r.Addr != mac || r.SwIfIndex != 7 || int(r.IsAdd) != 1-i {
			t.Fatal(r)
		}
	}
}

func TestGovppInterfaceWorkerCounters(t *testing.T) {
	stats := mock.NewStatsAdapter()
	stats.MockDir(&adapter.StatDir{Entries: []adapter.StatEntry{
		{StatIdentifier: adapter.StatIdentifier{Name: []byte(core.InterfaceStats_Rx)}, Data: adapter.CombinedCounterStat{{{0, 0}, {2, 1 << 33}}, {{0, 0}, {3, 100}}}},
		{StatIdentifier: adapter.StatIdentifier{Name: []byte(core.InterfaceStats_Drops)}, Data: adapter.SimpleCounterStat{{0, 2}, {0, 3}}},
	}})
	conn, err := core.ConnectStats(stats)
	if err != nil {
		t.Fatal(err)
	}
	c := &govppClient{statsConn: conn}
	t.Cleanup(c.closeStatsConnection)
	for range 2 {
		got, err := c.ListInterfaceCounters(t.Context())
		if err != nil || got[1] != (InterfaceCounters{RxPackets: 5, RxBytes: 1<<33 + 100, Drops: 5}) || got[0] != (InterfaceCounters{}) {
			t.Fatalf("worker totals: %+v %v", got, err)
		}
	}
}
