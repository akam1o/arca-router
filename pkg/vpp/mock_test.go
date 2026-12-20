package vpp

import (
	"context"
	"net"
	"strings"
	"testing"

	"github.com/akam1o/arca-router/pkg/errors"
)

func TestMockEVPNBridgeLifecycle(t *testing.T) {
	ctx := t.Context()
	c := NewMockClient()
	if err := c.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	req := VXLANRequest{VNI: 16777215, SourceAddress: net.ParseIP("192.0.2.1"), DestinationAddress: net.ParseIP("192.0.2.2")}
	for _, bad := range []VXLANRequest{{VNI: 1}, {VNI: 1 << 24}, {VNI: 1, SourceAddress: req.SourceAddress, DestinationAddress: net.ParseIP("2001:db8::1")}, {VNI: 1, SourceAddress: req.SourceAddress, DestinationAddress: net.ParseIP("239.1.1.1"), MulticastInterfaceIndex: 9}} {
		if _, err := c.CreateVXLAN(ctx, bad); err == nil || c.VXLANExists(bad) {
			t.Fatalf("invalid tunnel: %+v", bad)
		}
	}
	tunnel, err := c.CreateVXLAN(ctx, req)
	if err != nil || !c.VXLANExists(req) {
		t.Fatalf("create: %v", err)
	}
	if _, err := c.CreateVXLAN(ctx, req); err == nil {
		t.Fatal("duplicate tunnel")
	}
	idx := tunnel.SwIfIndex
	mac := [6]byte{2, 0, 0, 0, 0, 1}
	if c.AttachEVPNTunnel(ctx, idx, 42) == nil || c.SetEVPNMAC(ctx, idx, 42, mac, true, false) == nil {
		t.Fatal("accepted absent bridge")
	}
	if err := c.AddBridgeDomain(ctx, BridgeDomain{ID: 42}); err != nil || !c.BridgeDomainExists(42) {
		t.Fatalf("bridge: %v", err)
	}
	if err := c.AttachEVPNTunnel(ctx, idx, 42); err != nil {
		t.Fatal(err)
	}
	if bd, ok := c.L2BridgeDomain(idx); !ok || bd != 42 {
		t.Fatal("missing bridge membership")
	}
	for _, add := range []bool{true, false, true} {
		if err := c.SetEVPNMAC(ctx, idx, 42, mac, add, false); err != nil {
			t.Fatal(err)
		}
		if got, ok := c.EVPNMAC(42, mac); ok != add || add && got != idx {
			t.Fatalf("MAC add=%t got %d %t", add, got, ok)
		}
	}
	if dynamic, err := c.LearnedMACs(ctx, idx, 42); err != nil || len(dynamic) != 0 {
		t.Fatalf("static MAC reported as learned: %v %v", dynamic, err)
	}
	if err := c.DeleteBridgeDomain(ctx, 42); err != nil {
		t.Fatal(err)
	}
	if _, ok := c.EVPNMAC(42, mac); ok || c.BridgeDomainExists(42) {
		t.Fatal("bridge state survived deletion")
	}
	if _, ok := c.L2BridgeDomain(idx); ok || !c.VXLANExists(req) {
		t.Fatal("bridge deletion must only detach the tunnel")
	}
	for range 2 {
		if err := c.DeleteVXLAN(ctx, req); err != nil || c.VXLANExists(req) {
			t.Fatalf("delete: %v", err)
		}
	}
	if _, err := c.GetInterface(ctx, idx); err == nil {
		t.Fatal("orphan tunnel interface")
	}
}

func TestMockInterfaceSnapshots(t *testing.T) {
	ctx := t.Context()
	c := NewMockClient()
	if err := c.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	if version, err := c.GetVersion(ctx); err != nil || !strings.HasPrefix(version, "26.10") {
		t.Fatalf("version: %s %v", version, err)
	}
	port, err := c.CreateInterface(ctx, &CreateInterfaceRequest{Type: InterfaceTypeAVF, Name: "eth0"})
	if err != nil {
		t.Fatal(err)
	}
	idx := port.SwIfIndex
	profile := QoSProfile{Name: "edge", Queues: []QoSQueue{{ForwardingClass: "voice", Queue: 7}}}
	if err := c.SetQoSProfile(ctx, idx, profile); err != nil {
		t.Fatal(err)
	}
	profile.Queues[0].Queue = 1
	c.SetInterfaceCounters(idx, InterfaceCounters{RxBytes: 1 << 40})
	for range 2 {
		got, ok := c.QoSProfile(idx)
		if !ok || len(got.Queues) != 1 || got.Queues[0].Queue != 7 {
			t.Fatalf("aliased profile: %+v", got)
		}
		got.Queues[0].Queue = 0
		counts, err := c.ListInterfaceCounters(ctx)
		if err != nil || counts[idx].RxBytes != 1<<40 {
			t.Fatalf("counters: %v %v", counts, err)
		}
		delete(counts, idx)
	}
	if err := c.ClearQoSProfile(ctx, idx); err != nil {
		t.Fatal(err)
	}
	if _, ok := c.QoSProfile(idx); ok {
		t.Fatal("profile still bound")
	}
	for _, enable := range []bool{true, false} {
		if err := c.SetMPLSInterface(ctx, idx, enable); err != nil || c.MPLSInterfaceEnabled(idx) != enable {
			t.Fatalf("MPLS %t: %v", enable, err)
		}
	}
	table := IPTable{ID: 42, Name: "blue"}
	if err := c.AddIPTable(ctx, table); err != nil {
		t.Fatal(err)
	}
	if err := c.SetInterfaceTable(ctx, idx, 42, true); err == nil {
		t.Fatal("IPv6 used IPv4 table")
	}
	for _, id := range []uint32{42, 0} {
		if err := c.SetInterfaceTable(ctx, idx, id, false); err != nil || c.InterfaceTableID(idx, false) != id {
			t.Fatalf("table %d: %v", id, err)
		}
	}
	if err := c.DeleteIPTable(ctx, table); err != nil || c.IPTableExists(42, false) {
		t.Fatalf("delete: %v", err)
	}
}

func TestMockClient_Connect(t *testing.T) {
	client := NewMockClient()
	ctx := context.Background()

	// First connection should succeed
	err := client.Connect(ctx)
	if err != nil {
		t.Fatalf("Connect() error = %v, want nil", err)
	}

	// Second connection should fail
	err = client.Connect(ctx)
	if err == nil {
		t.Error("Connect() expected error for duplicate connection, got nil")
	}

	// Close and reconnect should succeed
	if err := client.Close(); err != nil {
		t.Fatalf("Close() error = %v, want nil", err)
	}

	err = client.Connect(ctx)
	if err != nil {
		t.Fatalf("Reconnect() error = %v, want nil", err)
	}
}

func TestMockClient_ConnectError(t *testing.T) {
	client := NewMockClient()
	client.ConnectError = errors.New(
		errors.ErrCodeVPPConnection,
		"Mock connection error",
		"Test error",
		"Test action",
	)

	ctx := context.Background()
	err := client.Connect(ctx)
	if err == nil {
		t.Error("Connect() expected error, got nil")
	}
}

func TestMockClient_Close(t *testing.T) {
	client := NewMockClient()
	ctx := context.Background()

	// Close without connect should fail
	err := client.Close()
	if err == nil {
		t.Error("Close() expected error when not connected, got nil")
	}

	// Connect and close should succeed
	if err := client.Connect(ctx); err != nil {
		t.Fatalf("Connect() error = %v, want nil", err)
	}

	err = client.Close()
	if err != nil {
		t.Fatalf("Close() error = %v, want nil", err)
	}
}

func TestMockClient_CreateInterface(t *testing.T) {
	client := NewMockClient()
	ctx := context.Background()

	// Create without connect should fail
	_, err := client.CreateInterface(ctx, &CreateInterfaceRequest{Type: InterfaceTypeAVF})
	if err == nil {
		t.Error("CreateInterface() expected error when not connected, got nil")
	}

	// Connect
	if err := client.Connect(ctx); err != nil {
		t.Fatalf("Connect() error = %v, want nil", err)
	}

	// Create interface should succeed
	iface, err := client.CreateInterface(ctx, &CreateInterfaceRequest{
		Type:           InterfaceTypeAVF,
		DeviceInstance: "0000:00:04.0",
		NumRxQueues:    1,
		NumTxQueues:    1,
	})
	if err != nil {
		t.Fatalf("CreateInterface() error = %v, want nil", err)
	}

	if iface == nil {
		t.Fatal("CreateInterface() returned nil interface")
	}

	if iface.SwIfIndex == 0 {
		t.Error("SwIfIndex = 0, want non-zero")
	}

	if iface.Name == "" {
		t.Error("Name is empty, want non-empty")
	}

	if iface.AdminUp {
		t.Error("AdminUp = true, want false (initial state)")
	}
}

func TestMockClient_CreateInterfaceInvalidType(t *testing.T) {
	client := NewMockClient()
	ctx := context.Background()

	if err := client.Connect(ctx); err != nil {
		t.Fatalf("Connect() error = %v, want nil", err)
	}

	// Create with empty type should fail
	_, err := client.CreateInterface(ctx, &CreateInterfaceRequest{Type: ""})
	if err == nil {
		t.Error("CreateInterface() expected error for empty type, got nil")
	}

	// Create with invalid type should fail
	_, err = client.CreateInterface(ctx, &CreateInterfaceRequest{Type: "invalid"})
	if err == nil {
		t.Error("CreateInterface() expected error for invalid type, got nil")
	}
}

func TestMockClient_SetInterfaceUp(t *testing.T) {
	client := NewMockClient()
	ctx := context.Background()

	if err := client.Connect(ctx); err != nil {
		t.Fatalf("Connect() error = %v, want nil", err)
	}

	iface, err := client.CreateInterface(ctx, &CreateInterfaceRequest{Type: InterfaceTypeAVF})
	if err != nil {
		t.Fatalf("CreateInterface() error = %v, want nil", err)
	}

	// Set interface up
	err = client.SetInterfaceUp(ctx, iface.SwIfIndex)
	if err != nil {
		t.Fatalf("SetInterfaceUp() error = %v, want nil", err)
	}

	// Verify state
	updatedIface, err := client.GetInterface(ctx, iface.SwIfIndex)
	if err != nil {
		t.Fatalf("GetInterface() error = %v, want nil", err)
	}

	if !updatedIface.AdminUp {
		t.Error("AdminUp = false, want true")
	}

	if !updatedIface.LinkUp {
		t.Error("LinkUp = false, want true")
	}
}

func TestMockClient_SetInterfaceDown(t *testing.T) {
	client := NewMockClient()
	ctx := context.Background()

	if err := client.Connect(ctx); err != nil {
		t.Fatalf("Connect() error = %v, want nil", err)
	}

	iface, err := client.CreateInterface(ctx, &CreateInterfaceRequest{Type: InterfaceTypeAVF})
	if err != nil {
		t.Fatalf("CreateInterface() error = %v, want nil", err)
	}

	// Set up then down
	if err := client.SetInterfaceUp(ctx, iface.SwIfIndex); err != nil {
		t.Fatalf("SetInterfaceUp() error = %v, want nil", err)
	}

	err = client.SetInterfaceDown(ctx, iface.SwIfIndex)
	if err != nil {
		t.Fatalf("SetInterfaceDown() error = %v, want nil", err)
	}

	// Verify state
	updatedIface, err := client.GetInterface(ctx, iface.SwIfIndex)
	if err != nil {
		t.Fatalf("GetInterface() error = %v, want nil", err)
	}

	if updatedIface.AdminUp {
		t.Error("AdminUp = true, want false")
	}

	if updatedIface.LinkUp {
		t.Error("LinkUp = true, want false")
	}
}

func TestMockClient_ListInterfaceQueuePlacements(t *testing.T) {
	client := NewMockClient()
	ctx := context.Background()
	if err := client.Connect(ctx); err != nil {
		t.Fatalf("Connect() error = %v", err)
	}
	iface, err := client.CreateInterface(ctx, &CreateInterfaceRequest{Type: InterfaceTypeTap})
	if err != nil {
		t.Fatalf("CreateInterface() error = %v", err)
	}

	client.SetInterfaceQueuePlacements(iface.SwIfIndex, InterfaceQueuePlacements{
		Rx: []InterfaceRxQueuePlacement{
			{QueueID: 0, WorkerID: 1, Mode: "polling"},
		},
		Tx: []InterfaceTxQueuePlacement{
			{QueueID: 0, Shared: true, Threads: []uint32{0, 2}},
		},
	})

	placements, err := client.ListInterfaceQueuePlacements(ctx)
	if err != nil {
		t.Fatalf("ListInterfaceQueuePlacements() error = %v", err)
	}
	got := placements[iface.SwIfIndex]
	if len(got.Rx) != 1 || got.Rx[0].QueueID != 0 || got.Rx[0].WorkerID != 1 || got.Rx[0].Mode != "polling" {
		t.Fatalf("RX placements = %#v", got.Rx)
	}
	if len(got.Tx) != 1 || got.Tx[0].QueueID != 0 || !got.Tx[0].Shared || len(got.Tx[0].Threads) != 2 || got.Tx[0].Threads[1] != 2 {
		t.Fatalf("TX placements = %#v", got.Tx)
	}

	got.Tx[0].Threads[1] = 99
	placements, err = client.ListInterfaceQueuePlacements(ctx)
	if err != nil {
		t.Fatalf("ListInterfaceQueuePlacements() error = %v", err)
	}
	if placements[iface.SwIfIndex].Tx[0].Threads[1] != 2 {
		t.Fatal("ListInterfaceQueuePlacements() leaked internal thread slice")
	}
}

func TestMockClient_GetQoSCapabilities(t *testing.T) {
	client := NewMockClient()
	ctx := context.Background()

	caps, err := client.GetQoSCapabilities(ctx)
	if err != nil {
		t.Fatalf("GetQoSCapabilities() error = %v", err)
	}
	if !caps.MetadataBinding || caps.QueueScheduler || caps.Policer || caps.OperationalCounters {
		t.Fatalf("default QoS capabilities = %#v, want metadata binding only", caps)
	}

	client.SetQoSCapabilities(QoSCapabilities{
		MetadataBinding:     true,
		QueueScheduler:      true,
		Policer:             true,
		OperationalCounters: true,
		Diagnostics:         []string{"test diagnostic"},
	})
	caps, err = client.GetQoSCapabilities(ctx)
	if err != nil {
		t.Fatalf("GetQoSCapabilities() after SetQoSCapabilities error = %v", err)
	}
	if !caps.QueueScheduler || !caps.Policer || !caps.OperationalCounters || len(caps.Diagnostics) != 1 {
		t.Fatalf("QoS capabilities = %#v, want scheduler, policer, counters, diagnostic", caps)
	}
	caps.Diagnostics[0] = "mutated"
	caps, err = client.GetQoSCapabilities(ctx)
	if err != nil {
		t.Fatalf("GetQoSCapabilities() after mutation error = %v", err)
	}
	if caps.Diagnostics[0] != "test diagnostic" {
		t.Fatalf("QoS capabilities leaked diagnostics slice: %#v", caps.Diagnostics)
	}
}

func TestMockClient_GetInterfaceTable(t *testing.T) {
	client := NewMockClient()
	ctx := context.Background()
	if err := client.Connect(ctx); err != nil {
		t.Fatalf("Connect() error = %v", err)
	}
	iface, err := client.CreateInterface(ctx, &CreateInterfaceRequest{Type: InterfaceTypeTap})
	if err != nil {
		t.Fatalf("CreateInterface() error = %v", err)
	}
	for _, isIPv6 := range []bool{false, true} {
		if err := client.AddIPTable(ctx, IPTable{ID: 100, IsIPv6: isIPv6, Name: "BLUE"}); err != nil {
			t.Fatalf("AddIPTable(IPv6=%t) error = %v", isIPv6, err)
		}
		if err := client.SetInterfaceTable(ctx, iface.SwIfIndex, 100, isIPv6); err != nil {
			t.Fatalf("SetInterfaceTable(IPv6=%t) error = %v", isIPv6, err)
		}
		got, err := client.GetInterfaceTable(ctx, iface.SwIfIndex, isIPv6)
		if err != nil {
			t.Fatalf("GetInterfaceTable(IPv6=%t) error = %v", isIPv6, err)
		}
		if got != 100 {
			t.Fatalf("GetInterfaceTable(IPv6=%t) = %d, want 100", isIPv6, got)
		}
	}
}

func TestMockClient_SetInterfaceAddress(t *testing.T) {
	client := NewMockClient()
	ctx := context.Background()

	if err := client.Connect(ctx); err != nil {
		t.Fatalf("Connect() error = %v, want nil", err)
	}

	iface, err := client.CreateInterface(ctx, &CreateInterfaceRequest{Type: InterfaceTypeAVF})
	if err != nil {
		t.Fatalf("CreateInterface() error = %v, want nil", err)
	}

	// Add address
	_, ipnet, _ := net.ParseCIDR("192.168.1.1/24")
	err = client.SetInterfaceAddress(ctx, iface.SwIfIndex, ipnet)
	if err != nil {
		t.Fatalf("SetInterfaceAddress() error = %v, want nil", err)
	}

	// Verify address
	updatedIface, err := client.GetInterface(ctx, iface.SwIfIndex)
	if err != nil {
		t.Fatalf("GetInterface() error = %v, want nil", err)
	}

	if len(updatedIface.Addresses) != 1 {
		t.Fatalf("len(Addresses) = %d, want 1", len(updatedIface.Addresses))
	}

	if !updatedIface.Addresses[0].IP.Equal(ipnet.IP) {
		t.Errorf("Address IP = %v, want %v", updatedIface.Addresses[0].IP, ipnet.IP)
	}

	// Adding duplicate address should fail
	err = client.SetInterfaceAddress(ctx, iface.SwIfIndex, ipnet)
	if err == nil {
		t.Error("SetInterfaceAddress() expected error for duplicate address, got nil")
	}
}

func TestMockClient_DeleteInterfaceAddress(t *testing.T) {
	client := NewMockClient()
	ctx := context.Background()

	if err := client.Connect(ctx); err != nil {
		t.Fatalf("Connect() error = %v, want nil", err)
	}

	iface, err := client.CreateInterface(ctx, &CreateInterfaceRequest{Type: InterfaceTypeAVF})
	if err != nil {
		t.Fatalf("CreateInterface() error = %v, want nil", err)
	}

	// Add address
	_, ipnet, _ := net.ParseCIDR("192.168.1.1/24")
	if err := client.SetInterfaceAddress(ctx, iface.SwIfIndex, ipnet); err != nil {
		t.Fatalf("SetInterfaceAddress() error = %v, want nil", err)
	}

	// Delete address
	err = client.DeleteInterfaceAddress(ctx, iface.SwIfIndex, ipnet)
	if err != nil {
		t.Fatalf("DeleteInterfaceAddress() error = %v, want nil", err)
	}

	// Verify address removed
	updatedIface, err := client.GetInterface(ctx, iface.SwIfIndex)
	if err != nil {
		t.Fatalf("GetInterface() error = %v, want nil", err)
	}

	if len(updatedIface.Addresses) != 0 {
		t.Errorf("len(Addresses) = %d, want 0", len(updatedIface.Addresses))
	}

	// Deleting non-existent address should fail
	err = client.DeleteInterfaceAddress(ctx, iface.SwIfIndex, ipnet)
	if err == nil {
		t.Error("DeleteInterfaceAddress() expected error for non-existent address, got nil")
	}
}

func TestMockClient_GetInterface(t *testing.T) {
	client := NewMockClient()
	ctx := context.Background()

	if err := client.Connect(ctx); err != nil {
		t.Fatalf("Connect() error = %v, want nil", err)
	}

	// Get non-existent interface should fail
	_, err := client.GetInterface(ctx, 999)
	if err == nil {
		t.Error("GetInterface() expected error for non-existent interface, got nil")
	}

	// Create and get interface
	iface, err := client.CreateInterface(ctx, &CreateInterfaceRequest{Type: InterfaceTypeAVF})
	if err != nil {
		t.Fatalf("CreateInterface() error = %v, want nil", err)
	}

	retrievedIface, err := client.GetInterface(ctx, iface.SwIfIndex)
	if err != nil {
		t.Fatalf("GetInterface() error = %v, want nil", err)
	}

	if retrievedIface.SwIfIndex != iface.SwIfIndex {
		t.Errorf("SwIfIndex = %d, want %d", retrievedIface.SwIfIndex, iface.SwIfIndex)
	}
}

func TestMockClient_ListInterfaces(t *testing.T) {
	client := NewMockClient()
	ctx := context.Background()

	if err := client.Connect(ctx); err != nil {
		t.Fatalf("Connect() error = %v, want nil", err)
	}

	// List empty interfaces
	interfaces, err := client.ListInterfaces(ctx)
	if err != nil {
		t.Fatalf("ListInterfaces() error = %v, want nil", err)
	}

	if len(interfaces) != 0 {
		t.Errorf("len(interfaces) = %d, want 0", len(interfaces))
	}

	// Create interfaces
	for i := 0; i < 3; i++ {
		_, err := client.CreateInterface(ctx, &CreateInterfaceRequest{Type: InterfaceTypeAVF})
		if err != nil {
			t.Fatalf("CreateInterface() error = %v, want nil", err)
		}
	}

	// List interfaces
	interfaces, err = client.ListInterfaces(ctx)
	if err != nil {
		t.Fatalf("ListInterfaces() error = %v, want nil", err)
	}

	if len(interfaces) != 3 {
		t.Errorf("len(interfaces) = %d, want 3", len(interfaces))
	}
}

func TestMockClient_Reset(t *testing.T) {
	client := NewMockClient()
	ctx := context.Background()

	if err := client.Connect(ctx); err != nil {
		t.Fatalf("Connect() error = %v, want nil", err)
	}

	_, err := client.CreateInterface(ctx, &CreateInterfaceRequest{Type: InterfaceTypeAVF})
	if err != nil {
		t.Fatalf("CreateInterface() error = %v, want nil", err)
	}

	if err := client.EnsureLinuxVRF(ctx, "blue", 42); err != nil {
		t.Fatal(err)
	}
	if err := client.SetLinuxVRFMaster(ctx, "eth0", "blue"); err != nil {
		t.Fatal(err)
	}
	client.EnsureISISPuntError = context.DeadlineExceeded
	if client.LinuxVRFs["blue"] != 42 || client.LinuxVRFMasters["eth0"] != "blue" || client.EnsureISISPunt(ctx) != context.DeadlineExceeded {
		t.Fatal("missing pre-reset state")
	}

	// Reset
	client.Reset()

	// Connection should be closed
	interfaces, err := client.ListInterfaces(ctx)
	if err == nil {
		t.Error("ListInterfaces() expected error after reset, got nil")
	}
	if interfaces != nil {
		t.Error("ListInterfaces() expected nil interfaces after reset")
	}

	// Should be able to reconnect
	if err := client.Connect(ctx); err != nil {
		t.Fatalf("Connect() after reset error = %v, want nil", err)
	}

	// Interfaces should be empty
	interfaces, err = client.ListInterfaces(ctx)
	if err != nil {
		t.Fatalf("ListInterfaces() error = %v, want nil", err)
	}

	if len(interfaces) != 0 {
		t.Errorf("len(interfaces) = %d, want 0 after reset", len(interfaces))
	}
	if len(client.LinuxVRFs)+len(client.LinuxVRFMasters) != 0 {
		t.Errorf("VRF state survived reset: %v %v", client.LinuxVRFs, client.LinuxVRFMasters)
	}
	if err := client.EnsureISISPunt(ctx); err != nil {
		t.Errorf("IS-IS fault survived reset: %v", err)
	}
}

func TestMockClient_ErrorInjection(t *testing.T) {
	client := NewMockClient()
	ctx := context.Background()

	// Test various error injections
	testErr := errors.New(errors.ErrCodeVPPOperation, "Test error", "Test cause", "Test action")

	tests := []struct {
		name      string
		setup     func()
		operation func() error
	}{
		{
			name: "CreateInterfaceError",
			setup: func() {
				client.Reset()
				if err := client.Connect(ctx); err != nil {
					t.Fatalf("Connect failed: %v", err)
				}
				client.CreateInterfaceError = testErr
			},
			operation: func() error {
				_, err := client.CreateInterface(ctx, &CreateInterfaceRequest{Type: InterfaceTypeAVF})
				return err
			},
		},
		{
			name: "SetInterfaceUpError",
			setup: func() {
				client.Reset()
				if err := client.Connect(ctx); err != nil {
					t.Fatalf("Connect failed: %v", err)
				}
				iface, err := client.CreateInterface(ctx, &CreateInterfaceRequest{Type: InterfaceTypeAVF})
				if err != nil {
					t.Fatalf("CreateInterface failed: %v", err)
				}
				client.SetInterfaceUpError = testErr
				client.mu.Lock()
				client.interfaces[iface.SwIfIndex] = iface
				client.mu.Unlock()
			},
			operation: func() error {
				return client.SetInterfaceUp(ctx, 1)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.setup()
			err := tt.operation()
			if err == nil {
				t.Error("operation() expected error, got nil")
			}
		})
	}
}

func TestMockClient_ImmutabilityAfterSetAddress(t *testing.T) {
	client := NewMockClient()
	ctx := context.Background()

	if err := client.Connect(ctx); err != nil {
		t.Fatalf("Connect() error = %v, want nil", err)
	}

	iface, err := client.CreateInterface(ctx, &CreateInterfaceRequest{Type: InterfaceTypeAVF})
	if err != nil {
		t.Fatalf("CreateInterface() error = %v, want nil", err)
	}

	// Add address
	_, ipnet, _ := net.ParseCIDR("192.168.1.1/24")
	originalIP := ipnet.IP.String()
	originalMask := ipnet.Mask.String()

	if err := client.SetInterfaceAddress(ctx, iface.SwIfIndex, ipnet); err != nil {
		t.Fatalf("SetInterfaceAddress() error = %v, want nil", err)
	}

	// Try to mutate the address after adding
	ipnet.IP[3] = 99
	ipnet.Mask[3] = 0

	// Retrieve interface and verify address is unchanged
	updatedIface, err := client.GetInterface(ctx, iface.SwIfIndex)
	if err != nil {
		t.Fatalf("GetInterface() error = %v, want nil", err)
	}

	if len(updatedIface.Addresses) != 1 {
		t.Fatalf("len(Addresses) = %d, want 1", len(updatedIface.Addresses))
	}

	storedAddr := updatedIface.Addresses[0]
	if storedAddr.IP.String() != originalIP {
		t.Errorf("Address IP changed after external mutation: got %s, want %s", storedAddr.IP.String(), originalIP)
	}
	if storedAddr.Mask.String() != originalMask {
		t.Errorf("Address Mask changed after external mutation: got %s, want %s", storedAddr.Mask.String(), originalMask)
	}
}

func TestMockClient_CreateInterfaceNilRequest(t *testing.T) {
	client := NewMockClient()
	ctx := context.Background()

	if err := client.Connect(ctx); err != nil {
		t.Fatalf("Connect() error = %v, want nil", err)
	}

	// Create with nil request should fail
	_, err := client.CreateInterface(ctx, nil)
	if err == nil {
		t.Error("CreateInterface(nil) expected error, got nil")
	}
}
