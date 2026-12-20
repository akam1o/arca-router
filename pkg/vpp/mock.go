package vpp

import (
	"context"
	"fmt"
	"net"
	"sync"

	"github.com/akam1o/arca-router/pkg/errors"
)

// MockClient is a mock implementation of the VPP Client interface for testing
type MockClient struct {
	mu              sync.RWMutex
	connected       bool
	interfaces      map[uint32]*Interface
	lcpInterfaces   map[uint32]*LCPInterface
	mplsInterfaces  map[uint32]bool
	ipTables        map[ipTableKey]IPTable
	interfaceTable  map[interfaceTableKey]uint32
	qosProfiles     map[uint32]QoSProfile
	bridgeDomains   map[uint32]BridgeDomain
	vxlanTunnels    map[vxlanTunnelKey]*Interface
	l2Bridge        map[uint32]uint32
	evpnMACs        map[uint32]map[[6]byte]uint32
	counters        map[uint32]InterfaceCounters
	queuePlacement  map[uint32]InterfaceQueuePlacements
	qosCapabilities QoSCapabilities
	nextIfIdx       uint32

	// LinuxVRFs records Linux VRF devices (name -> table ID) and
	// LinuxVRFMasters records interface VRF membership.
	LinuxVRFs       map[string]uint32
	LinuxVRFMasters map[string]string

	// Hooks for testing error scenarios
	ConnectError                error
	CreateInterfaceError        error
	SetInterfaceUpError         error
	SetInterfaceDownError       error
	SetInterfaceAddressError    error
	DeleteInterfaceAddressError error
	SetMPLSInterfaceError       error
	EnsureISISPuntError         error
	AddIPTableError             error
	DeleteIPTableError          error
	SetInterfaceTableError      error
	GetInterfaceTableError      error
	GetQoSCapabilitiesError     error
	SetQoSProfileError          error
	ClearQoSProfileError        error
	AddBridgeDomainError        error
	DeleteBridgeDomainError     error
	CreateVXLANError            error
	DeleteVXLANError            error
	SetInterfaceL2BridgeError   error
	ListInterfaceCountersError  error
	ListInterfaceQueuesError    error
	GetInterfaceError           error
	ListInterfacesError         error
	CreateLCPInterfaceError     error
	DeleteLCPInterfaceError     error
	GetLCPInterfaceError        error
	ListLCPInterfacesError      error
}

// NewMockClient creates a new mock VPP client
func NewMockClient() *MockClient {
	return &MockClient{
		interfaces:     make(map[uint32]*Interface),
		lcpInterfaces:  make(map[uint32]*LCPInterface),
		mplsInterfaces: make(map[uint32]bool),
		ipTables:       make(map[ipTableKey]IPTable),
		interfaceTable: make(map[interfaceTableKey]uint32),
		qosProfiles:    make(map[uint32]QoSProfile),
		bridgeDomains:  make(map[uint32]BridgeDomain),
		vxlanTunnels:   make(map[vxlanTunnelKey]*Interface),
		l2Bridge:       make(map[uint32]uint32),
		evpnMACs:       make(map[uint32]map[[6]byte]uint32),
		counters:       make(map[uint32]InterfaceCounters),
		queuePlacement: make(map[uint32]InterfaceQueuePlacements),
		qosCapabilities: QoSCapabilities{
			MetadataBinding: true,
		},
		nextIfIdx: 1, // Start from 1 (0 is reserved for local0)
	}
}

type ipTableKey struct {
	id     uint32
	isIPv6 bool
}

type interfaceTableKey struct {
	ifIndex uint32
	isIPv6  bool
}

type vxlanTunnelKey struct {
	vni                uint32
	source             string
	destination        string
	multicastIfIndex   uint32
	encapsulationTable uint32
	l3                 bool
}

// deepCopyInterface creates a deep copy of an Interface
func deepCopyInterface(iface *Interface) *Interface {
	if iface == nil {
		return nil
	}

	copy := &Interface{
		SwIfIndex:  iface.SwIfIndex,
		Name:       iface.Name,
		AdminUp:    iface.AdminUp,
		LinkUp:     iface.LinkUp,
		PCIAddress: iface.PCIAddress,
		QoSProfile: iface.QoSProfile,
	}

	// Deep copy MAC address
	if len(iface.MAC) > 0 {
		copy.MAC = make(net.HardwareAddr, len(iface.MAC))
		copyBytes(copy.MAC, iface.MAC)
	}

	// Deep copy addresses
	if len(iface.Addresses) > 0 {
		copy.Addresses = make([]*net.IPNet, len(iface.Addresses))
		for i, addr := range iface.Addresses {
			copy.Addresses[i] = deepCopyIPNet(addr)
		}
	}

	return copy
}

// deepCopyIPNet creates a deep copy of a net.IPNet
func deepCopyIPNet(ipnet *net.IPNet) *net.IPNet {
	if ipnet == nil {
		return nil
	}

	copy := &net.IPNet{
		IP:   make(net.IP, len(ipnet.IP)),
		Mask: make(net.IPMask, len(ipnet.Mask)),
	}

	copyBytes(copy.IP, ipnet.IP)
	copyBytes(copy.Mask, ipnet.Mask)

	return copy
}

// copyBytes copies bytes from src to dst
func copyBytes(dst, src []byte) {
	copy(dst, src)
}

// ipNetEqual compares two net.IPNet values for equality
func ipNetEqual(a, b *net.IPNet) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}

	// Compare IP addresses
	if !a.IP.Equal(b.IP) {
		return false
	}

	// Compare masks byte-wise
	if len(a.Mask) != len(b.Mask) {
		return false
	}
	for i := range a.Mask {
		if a.Mask[i] != b.Mask[i] {
			return false
		}
	}

	return true
}

// Connect establishes a mock connection to VPP
func (m *MockClient) Connect(ctx context.Context) error {
	// Check context cancellation
	if err := ctx.Err(); err != nil {
		return err
	}

	if m.ConnectError != nil {
		return m.ConnectError
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if m.connected {
		return errors.New(
			errors.ErrCodeVPPConnection,
			"Already connected to VPP",
			"VPP connection already established",
			"Close the existing connection before reconnecting",
		)
	}

	m.connected = true
	return nil
}

// Close closes the mock VPP connection
func (m *MockClient) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if !m.connected {
		return errors.New(
			errors.ErrCodeVPPConnection,
			"Not connected to VPP",
			"VPP connection not established",
			"Connect to VPP before closing",
		)
	}

	m.connected = false
	return nil
}

// CreateInterface creates a mock VPP interface
func (m *MockClient) CreateInterface(ctx context.Context, req *CreateInterfaceRequest) (*Interface, error) {
	// Check context cancellation
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// Validate request is not nil
	if req == nil {
		return nil, errors.New(
			errors.ErrCodeVPPOperation,
			"CreateInterfaceRequest is nil",
			"Request parameter must not be nil",
			"Provide a valid CreateInterfaceRequest",
		)
	}

	if m.CreateInterfaceError != nil {
		return nil, m.CreateInterfaceError
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if !m.connected {
		return nil, errors.New(
			errors.ErrCodeVPPConnection,
			"Not connected to VPP",
			"VPP connection not established",
			"Connect to VPP before creating interfaces",
		)
	}

	// Validate request
	if req.Type == "" {
		return nil, errors.New(
			errors.ErrCodeVPPOperation,
			"Interface type is required",
			"Interface type must be specified",
			"Specify a valid interface type (avf, rdma, af_packet, tap)",
		)
	}

	// Validate interface type
	validTypes := map[InterfaceType]bool{
		InterfaceTypeAVF:      true,
		InterfaceTypeRDMA:     true,
		InterfaceTypeAFPacket: true,
		InterfaceTypeTap:      true,
	}
	if !validTypes[req.Type] {
		return nil, errors.New(
			errors.ErrCodeVPPOperation,
			fmt.Sprintf("Invalid interface type: %s", req.Type),
			"Interface type must be one of: avf, rdma, af_packet, tap",
			"Use a valid interface type",
		)
	}

	// Create interface
	iface := &Interface{
		SwIfIndex: m.nextIfIdx,
		Name:      fmt.Sprintf("%s%d", req.Type, m.nextIfIdx),
		AdminUp:   false,
		LinkUp:    false,
		MAC:       net.HardwareAddr{0x00, 0x00, 0x00, 0x00, 0x00, byte(m.nextIfIdx)},
		Addresses: []*net.IPNet{},
	}

	// Store a copy to prevent external mutation
	m.interfaces[m.nextIfIdx] = deepCopyInterface(iface)
	m.nextIfIdx++

	// Return a copy to prevent external mutation
	return deepCopyInterface(iface), nil
}

// SetInterfaceUp sets a mock interface to admin up state
func (m *MockClient) SetInterfaceUp(ctx context.Context, ifIndex uint32) error {
	if m.SetInterfaceUpError != nil {
		return m.SetInterfaceUpError
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if !m.connected {
		return errors.New(
			errors.ErrCodeVPPConnection,
			"Not connected to VPP",
			"VPP connection not established",
			"Connect to VPP before setting interface state",
		)
	}

	iface, ok := m.interfaces[ifIndex]
	if !ok {
		return errors.New(
			errors.ErrCodeVPPOperation,
			fmt.Sprintf("Interface with index %d not found", ifIndex),
			"Interface does not exist",
			"Create the interface before setting its state",
		)
	}

	iface.AdminUp = true
	iface.LinkUp = true // In mock, link is always up when admin is up
	return nil
}

// SetInterfaceDown sets a mock interface to admin down state
func (m *MockClient) SetInterfaceDown(ctx context.Context, ifIndex uint32) error {
	if m.SetInterfaceDownError != nil {
		return m.SetInterfaceDownError
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if !m.connected {
		return errors.New(
			errors.ErrCodeVPPConnection,
			"Not connected to VPP",
			"VPP connection not established",
			"Connect to VPP before setting interface state",
		)
	}

	iface, ok := m.interfaces[ifIndex]
	if !ok {
		return errors.New(
			errors.ErrCodeVPPOperation,
			fmt.Sprintf("Interface with index %d not found", ifIndex),
			"Interface does not exist",
			"Create the interface before setting its state",
		)
	}

	iface.AdminUp = false
	iface.LinkUp = false
	return nil
}

// SetInterfaceAddress adds an IP address to a mock interface
func (m *MockClient) SetInterfaceAddress(ctx context.Context, ifIndex uint32, addr *net.IPNet) error {
	if m.SetInterfaceAddressError != nil {
		return m.SetInterfaceAddressError
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if !m.connected {
		return errors.New(
			errors.ErrCodeVPPConnection,
			"Not connected to VPP",
			"VPP connection not established",
			"Connect to VPP before setting interface address",
		)
	}

	iface, ok := m.interfaces[ifIndex]
	if !ok {
		return errors.New(
			errors.ErrCodeVPPOperation,
			fmt.Sprintf("Interface with index %d not found", ifIndex),
			"Interface does not exist",
			"Create the interface before setting its address",
		)
	}

	if addr == nil {
		return errors.New(
			errors.ErrCodeVPPOperation,
			"Address is nil",
			"IP address must not be nil",
			"Provide a valid IP address",
		)
	}

	// Check if address already exists
	for _, existing := range iface.Addresses {
		if ipNetEqual(existing, addr) {
			return errors.New(
				errors.ErrCodeVPPOperation,
				fmt.Sprintf("Address %s already exists on interface %d", addr.String(), ifIndex),
				"Address already configured",
				"Remove the existing address before adding a new one",
			)
		}
	}

	// Store a deep copy to prevent external mutation
	iface.Addresses = append(iface.Addresses, deepCopyIPNet(addr))
	return nil
}

// DeleteInterfaceAddress removes an IP address from a mock interface
func (m *MockClient) DeleteInterfaceAddress(ctx context.Context, ifIndex uint32, addr *net.IPNet) error {
	if m.DeleteInterfaceAddressError != nil {
		return m.DeleteInterfaceAddressError
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if !m.connected {
		return errors.New(
			errors.ErrCodeVPPConnection,
			"Not connected to VPP",
			"VPP connection not established",
			"Connect to VPP before deleting interface address",
		)
	}

	iface, ok := m.interfaces[ifIndex]
	if !ok {
		return errors.New(
			errors.ErrCodeVPPOperation,
			fmt.Sprintf("Interface with index %d not found", ifIndex),
			"Interface does not exist",
			"Interface must exist to delete its address",
		)
	}

	if addr == nil {
		return errors.New(
			errors.ErrCodeVPPOperation,
			"Address is nil",
			"IP address must not be nil",
			"Provide a valid IP address",
		)
	}

	// Find and remove address
	for i, existing := range iface.Addresses {
		if ipNetEqual(existing, addr) {
			iface.Addresses = append(iface.Addresses[:i], iface.Addresses[i+1:]...)
			return nil
		}
	}

	return errors.New(
		errors.ErrCodeVPPOperation,
		fmt.Sprintf("Address %s not found on interface %d", addr.String(), ifIndex),
		"Address not configured",
		"Address must be configured before it can be deleted",
	)
}

func (m *MockClient) EnsureISISPunt(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.EnsureISISPuntError
}

// SetMPLSInterface enables or disables MPLS forwarding on a mock interface.
func (m *MockClient) SetMPLSInterface(ctx context.Context, ifIndex uint32, enabled bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if m.SetMPLSInterfaceError != nil {
		return m.SetMPLSInterfaceError
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if !m.connected {
		return errors.New(
			errors.ErrCodeVPPConnection,
			"Not connected to VPP",
			"VPP connection not established",
			"Connect to VPP before setting MPLS interface state",
		)
	}
	if _, ok := m.interfaces[ifIndex]; !ok {
		return errors.New(
			errors.ErrCodeVPPOperation,
			fmt.Sprintf("Interface with index %d not found", ifIndex),
			"Interface does not exist",
			"Create the interface before setting MPLS interface state",
		)
	}

	if enabled {
		m.mplsInterfaces[ifIndex] = true
		return nil
	}
	delete(m.mplsInterfaces, ifIndex)
	return nil
}

// MPLSInterfaceEnabled reports whether MPLS is enabled on a mock interface.
func (m *MockClient) MPLSInterfaceEnabled(ifIndex uint32) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.mplsInterfaces[ifIndex]
}

// AddIPTable creates an IPv4 or IPv6 FIB table in the mock state.
func (m *MockClient) AddIPTable(ctx context.Context, table IPTable) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if m.AddIPTableError != nil {
		return m.AddIPTableError
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if !m.connected {
		return errors.New(
			errors.ErrCodeVPPConnection,
			"Not connected to VPP",
			"VPP connection not established",
			"Connect to VPP before adding IP tables",
		)
	}
	if table.ID == 0 {
		return errors.New(
			errors.ErrCodeVPPOperation,
			"IP table ID 0 is reserved",
			"Routing instances must use a non-default table",
			"Use a non-zero table ID",
		)
	}

	m.ipTables[ipTableKey{id: table.ID, isIPv6: table.IsIPv6}] = table
	return nil
}

// DeleteIPTable deletes an IPv4 or IPv6 FIB table from the mock state.
func (m *MockClient) DeleteIPTable(ctx context.Context, table IPTable) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if m.DeleteIPTableError != nil {
		return m.DeleteIPTableError
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if !m.connected {
		return errors.New(
			errors.ErrCodeVPPConnection,
			"Not connected to VPP",
			"VPP connection not established",
			"Connect to VPP before deleting IP tables",
		)
	}

	delete(m.ipTables, ipTableKey{id: table.ID, isIPv6: table.IsIPv6})
	return nil
}

// SetInterfaceTable binds an interface to an IPv4 or IPv6 FIB table in the mock state.
func (m *MockClient) SetInterfaceTable(ctx context.Context, ifIndex uint32, tableID uint32, isIPv6 bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if m.SetInterfaceTableError != nil {
		return m.SetInterfaceTableError
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if !m.connected {
		return errors.New(
			errors.ErrCodeVPPConnection,
			"Not connected to VPP",
			"VPP connection not established",
			"Connect to VPP before setting interface tables",
		)
	}
	if _, ok := m.interfaces[ifIndex]; !ok {
		return errors.New(
			errors.ErrCodeVPPOperation,
			fmt.Sprintf("Interface with index %d not found", ifIndex),
			"Interface does not exist",
			"Create the interface before setting its table",
		)
	}
	if tableID != 0 {
		if _, ok := m.ipTables[ipTableKey{id: tableID, isIPv6: isIPv6}]; !ok {
			return errors.New(
				errors.ErrCodeVPPOperation,
				fmt.Sprintf("IP table %d not found", tableID),
				"IP table does not exist",
				"Create the IP table before binding an interface",
			)
		}
	}

	m.interfaceTable[interfaceTableKey{ifIndex: ifIndex, isIPv6: isIPv6}] = tableID
	return nil
}

// GetInterfaceTable returns the IPv4 or IPv6 FIB table bound to a mock interface.
func (m *MockClient) GetInterfaceTable(ctx context.Context, ifIndex uint32, isIPv6 bool) (uint32, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if m.GetInterfaceTableError != nil {
		return 0, m.GetInterfaceTableError
	}

	m.mu.RLock()
	defer m.mu.RUnlock()

	if !m.connected {
		return 0, errors.New(
			errors.ErrCodeVPPConnection,
			"Not connected to VPP",
			"VPP connection not established",
			"Connect to VPP before getting interface tables",
		)
	}
	if _, ok := m.interfaces[ifIndex]; !ok {
		return 0, errors.New(
			errors.ErrCodeVPPOperation,
			fmt.Sprintf("Interface with index %d not found", ifIndex),
			"Interface does not exist",
			"Create the interface before getting its table",
		)
	}

	return m.interfaceTable[interfaceTableKey{ifIndex: ifIndex, isIPv6: isIPv6}], nil
}

// IPTableExists reports whether a mock IP table exists.
func (m *MockClient) IPTableExists(tableID uint32, isIPv6 bool) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	_, ok := m.ipTables[ipTableKey{id: tableID, isIPv6: isIPv6}]
	return ok
}

// InterfaceTableID returns the table bound to a mock interface.
func (m *MockClient) InterfaceTableID(ifIndex uint32, isIPv6 bool) uint32 {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.interfaceTable[interfaceTableKey{ifIndex: ifIndex, isIPv6: isIPv6}]
}

// GetQoSCapabilities reports mock class-of-service dataplane capabilities.
func (m *MockClient) GetQoSCapabilities(ctx context.Context) (QoSCapabilities, error) {
	if err := ctx.Err(); err != nil {
		return QoSCapabilities{}, err
	}
	if m.GetQoSCapabilitiesError != nil {
		return QoSCapabilities{}, m.GetQoSCapabilitiesError
	}

	m.mu.RLock()
	defer m.mu.RUnlock()
	return cloneQoSCapabilities(m.qosCapabilities), nil
}

// SetQoSCapabilities sets mock class-of-service dataplane capabilities.
func (m *MockClient) SetQoSCapabilities(capabilities QoSCapabilities) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.qosCapabilities = cloneQoSCapabilities(capabilities)
}

// SetQoSProfile binds output QoS policy intent to a mock interface.
func (m *MockClient) SetQoSProfile(ctx context.Context, ifIndex uint32, profile QoSProfile) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if m.SetQoSProfileError != nil {
		return m.SetQoSProfileError
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if !m.connected {
		return errors.New(
			errors.ErrCodeVPPConnection,
			"Not connected to VPP",
			"VPP connection not established",
			"Connect to VPP before setting QoS profiles",
		)
	}
	iface, ok := m.interfaces[ifIndex]
	if !ok {
		return errors.New(
			errors.ErrCodeVPPOperation,
			fmt.Sprintf("Interface with index %d not found", ifIndex),
			"Interface does not exist",
			"Create the interface before setting its QoS profile",
		)
	}

	m.qosProfiles[ifIndex] = cloneQoSProfile(profile)
	iface.QoSProfile = profile.Name
	return nil
}

// ClearQoSProfile removes output QoS policy intent from a mock interface.
func (m *MockClient) ClearQoSProfile(ctx context.Context, ifIndex uint32) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if m.ClearQoSProfileError != nil {
		return m.ClearQoSProfileError
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if !m.connected {
		return errors.New(
			errors.ErrCodeVPPConnection,
			"Not connected to VPP",
			"VPP connection not established",
			"Connect to VPP before clearing QoS profiles",
		)
	}
	iface, ok := m.interfaces[ifIndex]
	if !ok {
		return errors.New(
			errors.ErrCodeVPPOperation,
			fmt.Sprintf("Interface with index %d not found", ifIndex),
			"Interface does not exist",
			"Create the interface before clearing its QoS profile",
		)
	}

	delete(m.qosProfiles, ifIndex)
	iface.QoSProfile = ""
	return nil
}

// QoSProfile returns the mock QoS profile bound to an interface.
func (m *MockClient) QoSProfile(ifIndex uint32) (QoSProfile, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	profile, ok := m.qosProfiles[ifIndex]
	return cloneQoSProfile(profile), ok
}

func cloneQoSProfile(profile QoSProfile) QoSProfile {
	profile.Queues = append([]QoSQueue(nil), profile.Queues...)
	return profile
}

func cloneQoSCapabilities(capabilities QoSCapabilities) QoSCapabilities {
	capabilities.Diagnostics = append([]string(nil), capabilities.Diagnostics...)
	return capabilities
}

// AddBridgeDomain creates a mock bridge domain.
func (m *MockClient) AddBridgeDomain(ctx context.Context, bridge BridgeDomain) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if m.AddBridgeDomainError != nil {
		return m.AddBridgeDomainError
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if !m.connected {
		return errors.New(
			errors.ErrCodeVPPConnection,
			"Not connected to VPP",
			"VPP connection not established",
			"Connect to VPP before adding bridge domains",
		)
	}
	if bridge.ID == 0 {
		return errors.New(
			errors.ErrCodeVPPOperation,
			"Bridge domain ID 0 is reserved",
			"Bridge domain ID must be non-zero",
			"Use a non-zero bridge domain ID",
		)
	}
	m.bridgeDomains[bridge.ID] = bridge
	return nil
}

// DeleteBridgeDomain deletes a mock bridge domain.
func (m *MockClient) DeleteBridgeDomain(ctx context.Context, bridgeID uint32) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if m.DeleteBridgeDomainError != nil {
		return m.DeleteBridgeDomainError
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if !m.connected {
		return errors.New(
			errors.ErrCodeVPPConnection,
			"Not connected to VPP",
			"VPP connection not established",
			"Connect to VPP before deleting bridge domains",
		)
	}
	delete(m.bridgeDomains, bridgeID)
	delete(m.evpnMACs, bridgeID)
	for ifIndex, bdID := range m.l2Bridge {
		if bdID == bridgeID {
			delete(m.l2Bridge, ifIndex)
		}
	}
	return nil
}

// CreateVXLAN creates a mock VXLAN tunnel interface.
func (m *MockClient) CreateVXLAN(ctx context.Context, req VXLANRequest) (*Interface, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if m.CreateVXLANError != nil {
		return nil, m.CreateVXLANError
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if !m.connected {
		return nil, errors.New(
			errors.ErrCodeVPPConnection,
			"Not connected to VPP",
			"VPP connection not established",
			"Connect to VPP before creating VXLAN tunnels",
		)
	}
	if err := validateMockVXLANRequest(req); err != nil {
		return nil, err
	}
	key := vxlanKey(req)
	if _, exists := m.vxlanTunnels[key]; exists {
		return nil, errors.New(
			errors.ErrCodeVPPOperation,
			fmt.Sprintf("VXLAN tunnel VNI %d already exists", req.VNI),
			"VXLAN tunnel already configured",
			"Remove the existing VXLAN tunnel before adding it again",
		)
	}
	if req.DestinationAddress.IsMulticast() {
		if _, ok := m.interfaces[req.MulticastInterfaceIndex]; !ok {
			return nil, errors.New(
				errors.ErrCodeVPPOperation,
				fmt.Sprintf("Multicast interface with index %d not found", req.MulticastInterfaceIndex),
				"VXLAN multicast interface does not exist",
				"Create the source interface before creating the VXLAN tunnel",
			)
		}
	}
	iface := &Interface{
		SwIfIndex: m.nextIfIdx,
		Name:      fmt.Sprintf("vxlan_tunnel%d", req.VNI),
		MAC:       net.HardwareAddr{0x02, 0x00, byte(req.VNI >> 16), byte(req.VNI >> 8), byte(req.VNI), byte(m.nextIfIdx)},
		Addresses: []*net.IPNet{},
	}
	m.interfaces[m.nextIfIdx] = deepCopyInterface(iface)
	m.vxlanTunnels[key] = deepCopyInterface(iface)
	m.nextIfIdx++
	return deepCopyInterface(iface), nil
}

// DeleteVXLAN deletes a mock VXLAN tunnel interface.
func (m *MockClient) DeleteVXLAN(ctx context.Context, req VXLANRequest) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if m.DeleteVXLANError != nil {
		return m.DeleteVXLANError
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if !m.connected {
		return errors.New(
			errors.ErrCodeVPPConnection,
			"Not connected to VPP",
			"VPP connection not established",
			"Connect to VPP before deleting VXLAN tunnels",
		)
	}
	key := vxlanKey(req)
	iface, ok := m.vxlanTunnels[key]
	if !ok {
		return nil
	}
	delete(m.vxlanTunnels, key)
	delete(m.l2Bridge, iface.SwIfIndex)
	delete(m.interfaceTable, interfaceTableKey{ifIndex: iface.SwIfIndex, isIPv6: false})
	delete(m.interfaceTable, interfaceTableKey{ifIndex: iface.SwIfIndex, isIPv6: true})
	delete(m.interfaces, iface.SwIfIndex)
	return nil
}

func (m *MockClient) AttachEVPNTunnel(ctx context.Context, ifIndex, bridgeID uint32) error {
	return m.SetInterfaceL2Bridge(ctx, ifIndex, bridgeID, true)
}

func (m *MockClient) LearnedMACs(ctx context.Context, ifIndex, bridgeID uint32) (map[[6]byte]bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if bridgeID == 0 || m.l2Bridge[ifIndex] != bridgeID {
		return nil, fmt.Errorf("interface %d is not in bridge %d", ifIndex, bridgeID)
	}
	return map[[6]byte]bool{}, ctx.Err()
}

func (m *MockClient) SetEVPNMAC(ctx context.Context, ifIndex, bridgeID uint32, mac [6]byte, add, movable bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if bridgeID == 0 || m.l2Bridge[ifIndex] != bridgeID {
		return fmt.Errorf("interface %d is not in bridge %d", ifIndex, bridgeID)
	}
	if !add {
		delete(m.evpnMACs[bridgeID], mac)
		return nil
	}
	if m.evpnMACs[bridgeID] == nil {
		m.evpnMACs[bridgeID] = make(map[[6]byte]uint32)
	}
	m.evpnMACs[bridgeID][mac] = ifIndex
	return nil
}

func (m *MockClient) EVPNMAC(bridgeID uint32, mac [6]byte) (uint32, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	idx, ok := m.evpnMACs[bridgeID][mac]
	return idx, ok
}

// SetInterfaceL2Bridge attaches or detaches an interface to a mock bridge domain.
func (m *MockClient) SetInterfaceL2Bridge(ctx context.Context, ifIndex uint32, bridgeID uint32, enable bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if m.SetInterfaceL2BridgeError != nil {
		return m.SetInterfaceL2BridgeError
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if !m.connected {
		return errors.New(
			errors.ErrCodeVPPConnection,
			"Not connected to VPP",
			"VPP connection not established",
			"Connect to VPP before setting L2 bridge membership",
		)
	}
	if _, ok := m.interfaces[ifIndex]; !ok {
		return errors.New(
			errors.ErrCodeVPPOperation,
			fmt.Sprintf("Interface with index %d not found", ifIndex),
			"Interface does not exist",
			"Create the interface before setting L2 bridge membership",
		)
	}
	if !enable {
		delete(m.l2Bridge, ifIndex)
		return nil
	}
	if _, ok := m.bridgeDomains[bridgeID]; !ok {
		return errors.New(
			errors.ErrCodeVPPOperation,
			fmt.Sprintf("Bridge domain %d not found", bridgeID),
			"Bridge domain does not exist",
			"Create the bridge domain before adding member interfaces",
		)
	}
	m.l2Bridge[ifIndex] = bridgeID
	return nil
}

// BridgeDomainExists reports whether a mock bridge domain exists.
func (m *MockClient) BridgeDomainExists(bridgeID uint32) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	_, ok := m.bridgeDomains[bridgeID]
	return ok
}

// VXLANExists reports whether a mock VXLAN tunnel exists.
func (m *MockClient) VXLANExists(req VXLANRequest) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	_, ok := m.vxlanTunnels[vxlanKey(req)]
	return ok
}

// L2BridgeDomain returns the bridge domain attached to an interface.
func (m *MockClient) L2BridgeDomain(ifIndex uint32) (uint32, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	bdID, ok := m.l2Bridge[ifIndex]
	return bdID, ok
}

func validateMockVXLANRequest(req VXLANRequest) error {
	if req.VNI == 0 || req.VNI > 16777215 {
		return errors.New(
			errors.ErrCodeVPPOperation,
			fmt.Sprintf("Invalid VXLAN VNI %d", req.VNI),
			"VXLAN VNI must be between 1 and 16777215",
			"Use a valid VXLAN VNI",
		)
	}
	if req.SourceAddress == nil || req.DestinationAddress == nil {
		return errors.New(
			errors.ErrCodeVPPOperation,
			"VXLAN source and destination addresses are required",
			"VXLAN tunnels require source and destination addresses",
			"Set source-address and multicast-group for EVPN VNI",
		)
	}
	if (req.SourceAddress.To4() == nil) != (req.DestinationAddress.To4() == nil) {
		return errors.New(
			errors.ErrCodeVPPOperation,
			"VXLAN source and destination address families differ",
			"VXLAN tunnel endpoints must use the same address family",
			"Use source and multicast addresses from the same address family",
		)
	}
	return nil
}

func vxlanKey(req VXLANRequest) vxlanTunnelKey {
	return vxlanTunnelKey{
		vni:                req.VNI,
		source:             req.SourceAddress.String(),
		destination:        req.DestinationAddress.String(),
		multicastIfIndex:   req.MulticastInterfaceIndex,
		encapsulationTable: req.EncapsulationTable,
		l3:                 req.L3,
	}
}

// ListInterfaceCounters returns mock packet and byte counters by interface index.
func (m *MockClient) ListInterfaceCounters(ctx context.Context) (map[uint32]InterfaceCounters, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if m.ListInterfaceCountersError != nil {
		return nil, m.ListInterfaceCountersError
	}

	m.mu.RLock()
	defer m.mu.RUnlock()

	if !m.connected {
		return nil, errors.New(
			errors.ErrCodeVPPConnection,
			"Not connected to VPP",
			"VPP connection not established",
			"Connect to VPP before listing interface counters",
		)
	}

	counters := make(map[uint32]InterfaceCounters, len(m.counters))
	for ifIndex, value := range m.counters {
		counters[ifIndex] = value
	}
	return counters, nil
}

// SetInterfaceCounters sets mock counters for a VPP interface.
func (m *MockClient) SetInterfaceCounters(ifIndex uint32, counters InterfaceCounters) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.counters[ifIndex] = counters
}

// ListInterfaceQueuePlacements returns mock RX/TX queue placements by interface index.
func (m *MockClient) ListInterfaceQueuePlacements(ctx context.Context) (map[uint32]InterfaceQueuePlacements, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if m.ListInterfaceQueuesError != nil {
		return nil, m.ListInterfaceQueuesError
	}

	m.mu.RLock()
	defer m.mu.RUnlock()

	if !m.connected {
		return nil, errors.New(
			errors.ErrCodeVPPConnection,
			"Not connected to VPP",
			"VPP connection not established",
			"Connect to VPP before listing interface queue placements",
		)
	}

	placements := make(map[uint32]InterfaceQueuePlacements, len(m.queuePlacement))
	for ifIndex, value := range m.queuePlacement {
		placements[ifIndex] = cloneInterfaceQueuePlacements(value)
	}
	return placements, nil
}

// SetInterfaceQueuePlacements sets mock RX/TX queue placements for a VPP interface.
func (m *MockClient) SetInterfaceQueuePlacements(ifIndex uint32, placements InterfaceQueuePlacements) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.queuePlacement[ifIndex] = cloneInterfaceQueuePlacements(placements)
}

func cloneInterfaceQueuePlacements(placements InterfaceQueuePlacements) InterfaceQueuePlacements {
	placements.Rx = append([]InterfaceRxQueuePlacement(nil), placements.Rx...)
	placements.Tx = append([]InterfaceTxQueuePlacement(nil), placements.Tx...)
	for i := range placements.Tx {
		placements.Tx[i].Threads = append([]uint32(nil), placements.Tx[i].Threads...)
	}
	return placements
}

// GetInterface retrieves mock interface information by index
func (m *MockClient) GetInterface(ctx context.Context, ifIndex uint32) (*Interface, error) {
	if m.GetInterfaceError != nil {
		return nil, m.GetInterfaceError
	}

	m.mu.RLock()
	defer m.mu.RUnlock()

	if !m.connected {
		return nil, errors.New(
			errors.ErrCodeVPPConnection,
			"Not connected to VPP",
			"VPP connection not established",
			"Connect to VPP before getting interface information",
		)
	}

	iface, ok := m.interfaces[ifIndex]
	if !ok {
		return nil, errors.New(
			errors.ErrCodeVPPOperation,
			fmt.Sprintf("Interface with index %d not found", ifIndex),
			"Interface does not exist",
			"Interface must exist to retrieve its information",
		)
	}

	// Return a deep copy to prevent external modification
	return deepCopyInterface(iface), nil
}

// ListInterfaces lists all mock VPP interfaces
func (m *MockClient) ListInterfaces(ctx context.Context) ([]*Interface, error) {
	if m.ListInterfacesError != nil {
		return nil, m.ListInterfacesError
	}

	m.mu.RLock()
	defer m.mu.RUnlock()

	if !m.connected {
		return nil, errors.New(
			errors.ErrCodeVPPConnection,
			"Not connected to VPP",
			"VPP connection not established",
			"Connect to VPP before listing interfaces",
		)
	}

	interfaces := make([]*Interface, 0, len(m.interfaces))
	for _, iface := range m.interfaces {
		// Return deep copies to prevent external modification
		interfaces = append(interfaces, deepCopyInterface(iface))
	}

	return interfaces, nil
}

// Reset resets the mock client to its initial state (for testing)
func (m *MockClient) Reset() {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.connected = false
	m.interfaces = make(map[uint32]*Interface)
	m.lcpInterfaces = make(map[uint32]*LCPInterface)
	m.mplsInterfaces = make(map[uint32]bool)
	m.ipTables = make(map[ipTableKey]IPTable)
	m.interfaceTable = make(map[interfaceTableKey]uint32)
	m.qosProfiles = make(map[uint32]QoSProfile)
	m.bridgeDomains = make(map[uint32]BridgeDomain)
	m.vxlanTunnels = make(map[vxlanTunnelKey]*Interface)
	m.l2Bridge = make(map[uint32]uint32)
	m.evpnMACs = make(map[uint32]map[[6]byte]uint32)
	m.counters = make(map[uint32]InterfaceCounters)
	m.queuePlacement = make(map[uint32]InterfaceQueuePlacements)
	m.qosCapabilities = QoSCapabilities{MetadataBinding: true}
	m.nextIfIdx = 1
	m.LinuxVRFs = nil
	m.LinuxVRFMasters = nil

	m.ConnectError = nil
	m.CreateInterfaceError = nil
	m.SetInterfaceUpError = nil
	m.SetInterfaceDownError = nil
	m.SetInterfaceAddressError = nil
	m.DeleteInterfaceAddressError = nil
	m.SetMPLSInterfaceError = nil
	m.EnsureISISPuntError = nil
	m.AddIPTableError = nil
	m.DeleteIPTableError = nil
	m.SetInterfaceTableError = nil
	m.GetInterfaceTableError = nil
	m.GetQoSCapabilitiesError = nil
	m.SetQoSProfileError = nil
	m.ClearQoSProfileError = nil
	m.AddBridgeDomainError = nil
	m.DeleteBridgeDomainError = nil
	m.CreateVXLANError = nil
	m.DeleteVXLANError = nil
	m.SetInterfaceL2BridgeError = nil
	m.ListInterfaceCountersError = nil
	m.ListInterfaceQueuesError = nil
	m.GetInterfaceError = nil
	m.ListInterfacesError = nil
	m.CreateLCPInterfaceError = nil
	m.DeleteLCPInterfaceError = nil
	m.GetLCPInterfaceError = nil
	m.ListLCPInterfacesError = nil
}

// CreateLCPInterface creates a mock LCP interface pair
func (m *MockClient) CreateLCPInterface(ctx context.Context, ifIndex uint32, linuxIfName string) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	if m.CreateLCPInterfaceError != nil {
		return m.CreateLCPInterfaceError
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if !m.connected {
		return errors.New(
			errors.ErrCodeVPPConnection,
			"Not connected to VPP",
			"VPP connection not established",
			"Connect to VPP before creating LCP interfaces",
		)
	}

	// Check if VPP interface exists
	if _, ok := m.interfaces[ifIndex]; !ok {
		return errors.New(
			errors.ErrCodeVPPOperation,
			fmt.Sprintf("VPP interface with index %d not found", ifIndex),
			"VPP interface does not exist",
			"Create the VPP interface before creating LCP pair",
		)
	}

	// Check if LCP pair already exists
	if _, exists := m.lcpInterfaces[ifIndex]; exists {
		return errors.New(
			errors.ErrCodeVPPOperation,
			fmt.Sprintf("LCP pair already exists for interface %d", ifIndex),
			"LCP pair already configured",
			"Delete the existing LCP pair before creating a new one",
		)
	}

	// Validate Linux interface name
	if err := ValidateLinuxIfName(linuxIfName); err != nil {
		return err
	}

	// Create LCP interface
	lcp := &LCPInterface{
		VPPSwIfIndex: ifIndex,
		LinuxIfName:  linuxIfName,
		HostIfType:   "tap",
		Netns:        "",
	}

	m.lcpInterfaces[ifIndex] = lcp
	return nil
}

// DeleteLCPInterface removes a mock LCP interface pair
func (m *MockClient) DeleteLCPInterface(ctx context.Context, ifIndex uint32) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	if m.DeleteLCPInterfaceError != nil {
		return m.DeleteLCPInterfaceError
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if !m.connected {
		return errors.New(
			errors.ErrCodeVPPConnection,
			"Not connected to VPP",
			"VPP connection not established",
			"Connect to VPP before deleting LCP interfaces",
		)
	}

	if _, exists := m.lcpInterfaces[ifIndex]; !exists {
		return errors.New(
			errors.ErrCodeVPPOperation,
			fmt.Sprintf("LCP pair not found for interface %d", ifIndex),
			"LCP pair does not exist",
			"LCP pair must exist to be deleted",
		)
	}

	delete(m.lcpInterfaces, ifIndex)
	return nil
}

// GetLCPInterface retrieves mock LCP interface information by VPP interface index
func (m *MockClient) GetLCPInterface(ctx context.Context, ifIndex uint32) (*LCPInterface, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	if m.GetLCPInterfaceError != nil {
		return nil, m.GetLCPInterfaceError
	}

	m.mu.RLock()
	defer m.mu.RUnlock()

	if !m.connected {
		return nil, errors.New(
			errors.ErrCodeVPPConnection,
			"Not connected to VPP",
			"VPP connection not established",
			"Connect to VPP before getting LCP interface information",
		)
	}

	lcp, ok := m.lcpInterfaces[ifIndex]
	if !ok {
		return nil, errors.New(
			errors.ErrCodeVPPOperation,
			fmt.Sprintf("LCP pair not found for interface %d", ifIndex),
			"LCP pair does not exist",
			"LCP pair must exist to retrieve its information",
		)
	}

	// Return a copy
	return &LCPInterface{
		VPPSwIfIndex: lcp.VPPSwIfIndex,
		LinuxIfName:  lcp.LinuxIfName,
		JunosName:    lcp.JunosName,
		HostIfType:   lcp.HostIfType,
		Netns:        lcp.Netns,
	}, nil
}

// ListLCPInterfaces lists all mock LCP interface pairs
func (m *MockClient) ListLCPInterfaces(ctx context.Context) ([]*LCPInterface, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	if m.ListLCPInterfacesError != nil {
		return nil, m.ListLCPInterfacesError
	}

	m.mu.RLock()
	defer m.mu.RUnlock()

	if !m.connected {
		return nil, errors.New(
			errors.ErrCodeVPPConnection,
			"Not connected to VPP",
			"VPP connection not established",
			"Connect to VPP before listing LCP interfaces",
		)
	}

	interfaces := make([]*LCPInterface, 0, len(m.lcpInterfaces))
	for _, lcp := range m.lcpInterfaces {
		// Return copies
		interfaces = append(interfaces, &LCPInterface{
			VPPSwIfIndex: lcp.VPPSwIfIndex,
			LinuxIfName:  lcp.LinuxIfName,
			JunosName:    lcp.JunosName,
			HostIfType:   lcp.HostIfType,
			Netns:        lcp.Netns,
		})
	}

	return interfaces, nil
}

// GetVersion retrieves VPP version information (mock)
func (m *MockClient) GetVersion(ctx context.Context) (string, error) {
	if !m.connected {
		return "", errors.New(
			errors.ErrCodeVPPConnection,
			"Not connected to VPP",
			"VPP connection not established",
			"Connect to VPP before getting version",
		)
	}

	// Return mock VPP version
	return "26.10-mock (build: 2026-10-01T00:00:00)", nil
}

// EnsureLinuxVRF records a Linux VRF device.
func (m *MockClient) EnsureLinuxVRF(ctx context.Context, name string, tableID uint32) error {
	_, err := m.EnsureLinuxVRFTracked(ctx, name, tableID)
	return err
}

// EnsureLinuxVRFTracked records whether the device was newly created.
func (m *MockClient) EnsureLinuxVRFTracked(ctx context.Context, name string, tableID uint32) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.LinuxVRFs == nil {
		m.LinuxVRFs = make(map[string]uint32)
	}
	_, exists := m.LinuxVRFs[name]
	m.LinuxVRFs[name] = tableID
	return !exists, nil
}

// SetLinuxVRFMaster records Linux VRF membership.
func (m *MockClient) SetLinuxVRFMaster(ctx context.Context, linuxIfName, vrfName string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.LinuxVRFMasters == nil {
		m.LinuxVRFMasters = make(map[string]string)
	}
	if vrfName == "" {
		delete(m.LinuxVRFMasters, linuxIfName)
		return nil
	}
	m.LinuxVRFMasters[linuxIfName] = vrfName
	return nil
}

// DeleteLinuxVRF removes a recorded Linux VRF device.
func (m *MockClient) DeleteLinuxVRF(ctx context.Context, name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.LinuxVRFs, name)
	return nil
}
