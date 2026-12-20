package vpp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/akam1o/arca-router/pkg/vpp/binapi/af_packet"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/dev"
	vppif "github.com/akam1o/arca-router/pkg/vpp/binapi/interface"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/interface_types"
	vppip "github.com/akam1o/arca-router/pkg/vpp/binapi/ip"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/ip_types"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/l2"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/lcp"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/memclnt"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/mpls"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/policer"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/rdma"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/vpe"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/vrrp"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/vxlan"
	"go.fd.io/govpp/adapter/socketclient"
	"go.fd.io/govpp/adapter/statsclient"
	"go.fd.io/govpp/api"
	"go.fd.io/govpp/core"
)

const (
	// DefaultAPISocketPath is the default VPP binary API socket path.
	DefaultAPISocketPath = "/run/vpp/api.sock"

	// Environment override for the VPP API socket path.
	apiSocketPathEnv = "VPP_API_SOCKET_PATH"

	// Environment override for the VPP stats socket path.
	statsSocketPathEnv = "VPP_STATS_SOCKET_PATH"

	// Connection timeout
	connectTimeout = 10 * time.Second

	// API call timeout
	apiTimeout = 5 * time.Second

	// Max connection retry attempts
	maxRetries = 3

	// Exponential backoff base duration
	retryBackoff = 1 * time.Second
)

type vppVersion struct {
	Major int
	Minor int
}

var supportedVPPVersions = []vppVersion{
	{Major: 26, Minor: 10},
}

// govppClient is the production VPP client using govpp
type govppClient struct {
	socketPath      string
	statsSocketPath string
	conn            *core.Connection
	cancelRetries   context.CancelFunc
	statsConn       *core.StatsConnection
	ch              api.Channel
}

// GovppClientOptions configures the production govpp-backed VPP client.
type GovppClientOptions struct {
	SocketPath      string
	StatsSocketPath string
}

// DefaultStatsSocketPath returns the default VPP stats socket path used by govpp.
func DefaultStatsSocketPath() string {
	return statsclient.DefaultSocketName
}

// DefaultGovppClientOptions returns the effective govpp defaults, including
// environment socket overrides.
func DefaultGovppClientOptions() GovppClientOptions {
	return GovppClientOptions{
		SocketPath:      socketPathFromEnv(apiSocketPathEnv, DefaultAPISocketPath),
		StatsSocketPath: socketPathFromEnv(statsSocketPathEnv, DefaultStatsSocketPath()),
	}
}

func socketPathFromEnv(name, fallback string) string {
	if path := strings.TrimSpace(os.Getenv(name)); path != "" {
		return path
	}
	return fallback
}

// NewGovppClient creates a new govpp-based VPP client
func NewGovppClient() Client {
	return NewGovppClientWithOptions(DefaultGovppClientOptions())
}

// NewGovppClientWithOptions creates a new govpp-based VPP client with explicit socket paths.
func NewGovppClientWithOptions(opts GovppClientOptions) Client {
	socketPath := strings.TrimSpace(opts.SocketPath)
	if socketPath == "" {
		socketPath = DefaultAPISocketPath
	}
	statsSocketPath := strings.TrimSpace(opts.StatsSocketPath)
	if statsSocketPath == "" {
		statsSocketPath = DefaultStatsSocketPath()
	}

	return &govppClient{
		socketPath:      socketPath,
		statsSocketPath: statsSocketPath,
	}
}

// Connect establishes a connection to VPP with retry logic
func (c *govppClient) Connect(ctx context.Context) error {
	var lastErr error

	for attempt := 1; attempt <= maxRetries; attempt++ {
		if attempt > 1 {
			select {
			case <-ctx.Done():
				return fmt.Errorf("connect cancelled: %w", ctx.Err())
			case <-time.After(retryBackoff << (attempt - 2)):
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("connect cancelled: %w", ctx.Err())
		default:
		}

		// Check if socket exists
		if _, err := os.Stat(c.socketPath); err != nil {
			if os.IsNotExist(err) {
				lastErr = fmt.Errorf("VPP socket not found: %s (ensure VPP is running)", c.socketPath)
			} else {
				lastErr = fmt.Errorf("VPP socket stat error: %w", err)
			}

			continue
		}

		// Check socket permissions
		if err := checkSocketAccess(c.socketPath); err != nil {
			return fmt.Errorf("VPP socket permission denied: %w "+
				"(ensure user is in vpp group)", err)
		}

		// AsyncConnect returns immediately. Keep ownership of the handle
		// until success so cancelled recovery attempts cannot leak clients.
		// Automatic reconnects outlive the caller's initial Connect context.
		lifetime, cancel := context.WithCancel(context.Background())
		sock := &backoffSocket{VppAPI: socketclient.NewVppClient(c.socketPath), lifetime: lifetime}
		conn, events, err := core.AsyncConnect(sock, socketRetries, socketRetryInterval)
		if err != nil {
			cancel()
			lastErr = err
			continue
		}
		disconnect := func() {
			cancel()
			conn.Disconnect()
		}
		select {
		case event := <-events:
			if event.State != core.Connected {
				lastErr = fmt.Errorf("connection failed (state: %v)", event.State)
				disconnect()
				continue
			}
		case <-time.After(connectTimeout):
			disconnect()
			lastErr = fmt.Errorf("connection timeout")
			continue
		case <-ctx.Done():
			disconnect()
			return fmt.Errorf("connect cancelled: %w", ctx.Err())
		}
		ch, err := conn.NewAPIChannelBuffered(128, 128)
		if err != nil {
			disconnect()
			return fmt.Errorf("failed to create API channel: %w", err)
		}
		ch.SetReplyTimeout(apiTimeout)
		c.conn, c.ch, c.cancelRetries = conn, ch, cancel
		if err := c.checkVersionCompatibility(); err != nil {
			_ = c.Close()
			return err
		}
		return nil
	}

	return fmt.Errorf("failed to connect to VPP after %d attempts: %w", maxRetries, lastErr)
}

// checkVersionCompatibility verifies VPP API version compatibility
func (c *govppClient) checkVersionCompatibility() error {
	// Call vpe.ShowVersion to get VPP version
	req := &vpe.ShowVersion{}
	reply := &vpe.ShowVersionReply{}

	if err := c.ch.SendRequest(req).ReceiveReply(reply); err != nil {
		return fmt.Errorf("failed to get VPP version (API error): %w", err)
	}

	if reply.Retval != 0 {
		return fmt.Errorf("VPP ShowVersion API returned error code: %d", reply.Retval)
	}

	// Parse version string (expected format: "26.10.x", "v26.10.x", "26.10-rc0", "26.10-rc0~...")
	version := strings.TrimSpace(reply.Version)
	if version == "" {
		return fmt.Errorf("VPP returned empty version string")
	}

	// Remove 'v' prefix if present
	version = strings.TrimPrefix(version, "v")

	// Extract major.minor from version string (handle -rc, ~, and other suffixes)
	// Examples: "26.10.0" -> "26.10", "26.10-rc0" -> "26.10", "26.10-rc0~123-abc" -> "26.10"
	versionCore := version
	if idx := strings.IndexAny(version, "-~"); idx != -1 {
		versionCore = version[:idx]
	}

	// Split version into components
	parts := strings.Split(versionCore, ".")
	if len(parts) < 2 {
		return fmt.Errorf("invalid VPP version format: %s (expected: major.minor[.patch][-suffix])", version)
	}

	// Parse major version
	major, err := strconv.Atoi(parts[0])
	if err != nil {
		return fmt.Errorf("invalid VPP major version in '%s': %s", version, parts[0])
	}

	// Parse minor version
	minor, err := strconv.Atoi(parts[1])
	if err != nil {
		return fmt.Errorf("invalid VPP minor version in '%s': %s", version, parts[1])
	}

	if !isSupportedVPPVersion(major, minor) {
		return fmt.Errorf("VPP version incompatible: got %d.%d, certified VPP versions: %s (full version: %s; regenerate binapi and update compatibility evidence before enabling newer VPP releases)",
			major, minor, supportedVPPVersionList(), version)
	}

	return nil
}

func isSupportedVPPVersion(major, minor int) bool {
	for _, supported := range supportedVPPVersions {
		if major == supported.Major && minor == supported.Minor {
			return true
		}
	}
	return false
}

func supportedVPPVersionList() string {
	versions := make([]string, 0, len(supportedVPPVersions))
	for _, supported := range supportedVPPVersions {
		versions = append(versions, fmt.Sprintf("%d.%d.x", supported.Major, supported.Minor))
	}
	return strings.Join(versions, ", ")
}

// APISocketPath exposes the configured path for restart detection.
func (c *govppClient) APISocketPath() string { return c.socketPath }

// ProcessID probes the current API peer, including after a transparent
// GoVPP reconnect. A successful version check alone cannot detect a restart.
func (c *govppClient) ProcessID(ctx context.Context) (uint32, error) {
	if c.conn == nil {
		return 0, fmt.Errorf("not connected to VPP")
	}
	probe, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	reply, err := memclnt.NewServiceClient(c.conn).ControlPing(probe, &memclnt.ControlPing{})
	if err != nil {
		return 0, err
	}
	if reply.VpePID == 0 {
		return 0, fmt.Errorf("control ping returned no VPP process ID")
	}
	return reply.VpePID, nil
}

// Close closes the VPP connection
func (c *govppClient) Close() error {
	if c.cancelRetries != nil {
		c.cancelRetries()
		c.cancelRetries = nil
	}
	if c.ch != nil {
		c.ch.Close()
		c.ch = nil
	}

	if c.conn != nil {
		c.conn.Disconnect()
		c.conn = nil
	}
	if c.statsConn != nil {
		c.statsConn.Disconnect()
		c.statsConn = nil
	}

	return nil
}

// CreateInterface creates a new VPP interface
func (c *govppClient) CreateInterface(ctx context.Context, req *CreateInterfaceRequest) (*Interface, error) {
	if c.ch == nil {
		return nil, fmt.Errorf("not connected to VPP")
	}

	if req == nil {
		return nil, fmt.Errorf("request cannot be nil")
	}

	// Check for context cancellation
	select {
	case <-ctx.Done():
		return nil, fmt.Errorf("operation cancelled: %w", ctx.Err())
	default:
	}

	switch req.Type {
	case InterfaceTypeAVF:
		return c.createAVFInterface(ctx, req)
	case InterfaceTypeRDMA:
		return c.createRDMAInterface(ctx, req)
	case InterfaceTypeAFPacket:
		return c.createAFPacketInterface(ctx, req)
	default:
		return nil, fmt.Errorf("unsupported interface type: %s", req.Type)
	}
}

// createAVFInterface creates an Intel AVF interface. VPP 26.10 drives AVF
// with the iavf driver of the device infrastructure (vpp-drivers), so the
// virtual function is attached as a device and a port interface is created
// on it.
func (c *govppClient) createAVFInterface(ctx context.Context, req *CreateInterfaceRequest) (*Interface, error) {
	if _, err := parsePCIAddress(req.DeviceInstance); err != nil {
		return nil, fmt.Errorf("invalid PCI address %s: %w", req.DeviceInstance, err)
	}

	attachReq := &dev.DevAttach{
		DeviceID:   "pci/" + strings.ToLower(req.DeviceInstance),
		DriverName: "iavf",
	}
	attachReply := &dev.DevAttachReply{}
	if err := c.ch.SendRequest(attachReq).ReceiveReply(attachReply); err != nil {
		return nil, fmt.Errorf("AVF attach %s failed: %w%s", attachReq.DeviceID, err, devErrorDetail(attachReply.ErrorString))
	}
	if attachReply.Retval != 0 {
		return nil, fmt.Errorf("AVF attach returned error code %d: %s", attachReply.Retval, attachReply.ErrorString)
	}

	createReq := &dev.DevCreatePortIf{
		DevIndex:    attachReply.DevIndex,
		NumRxQueues: req.NumRxQueues,
		NumTxQueues: req.NumTxQueues,
		RxQueueSize: req.RxqSize,
		TxQueueSize: req.TxqSize,
	}
	reply := &dev.DevCreatePortIfReply{}
	if err := c.ch.SendRequest(createReq).ReceiveReply(reply); err != nil {
		c.detachDevice(attachReply.DevIndex)
		return nil, fmt.Errorf("AVF create failed: %w%s", err, devErrorDetail(reply.ErrorString))
	}
	if reply.Retval != 0 {
		c.detachDevice(attachReply.DevIndex)
		return nil, fmt.Errorf("AVF create returned error code %d: %s", reply.Retval, reply.ErrorString)
	}

	// Get interface details
	iface, err := c.GetInterface(ctx, uint32(reply.SwIfIndex))
	if err != nil {
		return nil, err
	}

	// Set PCI address from request (AVF uses PCI address directly)
	// Normalize to lowercase for consistent comparison
	pciAddrStr := strings.ToLower(req.DeviceInstance)
	iface.PCIAddress = pciAddrStr

	// Store PCI address in interface tag for reconciliation after restart
	tagErr := c.setInterfaceTag(ctx, uint32(reply.SwIfIndex), fmt.Sprintf("pci=%s", pciAddrStr))
	if tagErr != nil {
		// Not fatal - tag is only for reconciliation
		// Continue with interface creation
		_ = tagErr
	}

	return iface, nil
}

// createRDMAInterface creates an RDMA interface
func (c *govppClient) createRDMAInterface(ctx context.Context, req *CreateInterfaceRequest) (*Interface, error) {
	// Use rdma_create_v4 for VPP 24.10
	createReq := &rdma.RdmaCreateV4{
		HostIf:     req.DeviceInstance,
		Name:       req.Name,
		RxqNum:     req.NumRxQueues,
		RxqSize:    req.RxqSize,
		TxqSize:    req.TxqSize,
		Mode:       rdma.RDMA_API_MODE_AUTO,
		NoMultiSeg: false,
		MaxPktlen:  0,
		Rss4:       rdma.RDMA_API_RSS4_AUTO,
		Rss6:       rdma.RDMA_API_RSS6_AUTO,
	}

	reply := &rdma.RdmaCreateV4Reply{}
	if err := c.ch.SendRequest(createReq).ReceiveReply(reply); err != nil {
		return nil, fmt.Errorf("RDMA create failed: %w", err)
	}

	if reply.Retval != 0 {
		return nil, fmt.Errorf("RDMA create returned error code: %d", reply.Retval)
	}

	// Get interface details
	iface, err := c.GetInterface(ctx, uint32(reply.SwIfIndex))
	if err != nil {
		return nil, err
	}

	// Set PCI address from request if provided
	// For RDMA, the caller should have set this from hardware.yaml
	var pciAddr string
	if req.PCIAddress != "" {
		pciAddr = strings.ToLower(req.PCIAddress)
		iface.PCIAddress = pciAddr
	} else {
		// Fallback: try to get PCI address from sysfs
		// DeviceInstance contains the Linux interface name (e.g., "eth1")
		sysfsAddr, err := getPCIAddressFromSysfs(req.DeviceInstance)
		if err == nil {
			pciAddr = sysfsAddr
			iface.PCIAddress = pciAddr
		}
		// If both methods fail, PCI address remains empty (not fatal)
	}

	// Store PCI address in interface tag for reconciliation after restart
	if pciAddr != "" {
		tagErr := c.setInterfaceTag(ctx, uint32(reply.SwIfIndex), fmt.Sprintf("pci=%s", pciAddr))
		if tagErr != nil {
			// Not fatal - tag is only for reconciliation
			// Continue with interface creation
			_ = tagErr
		}
	}

	return iface, nil
}

// getPCIAddressFromSysfs retrieves PCI address from Linux sysfs for a network interface
func getPCIAddressFromSysfs(ifName string) (string, error) {
	// Read symlink /sys/class/net/<ifname>/device -> ../../../<pci_address>
	devicePath := fmt.Sprintf("/sys/class/net/%s/device", ifName)
	target, err := os.Readlink(devicePath)
	if err != nil {
		return "", fmt.Errorf("failed to read sysfs device link: %w", err)
	}

	// Extract PCI address from path (e.g., "../../../0000:5e:00.0" -> "0000:5e:00.0")
	pciAddr := filepath.Base(target)

	// Normalize PCI address to lowercase for consistent comparison
	pciAddr = strings.ToLower(pciAddr)

	// Validate PCI address format (DDDD:BB:SS.F)
	if !strings.Contains(pciAddr, ":") || !strings.Contains(pciAddr, ".") {
		return "", fmt.Errorf("invalid PCI address format: %s", pciAddr)
	}

	return pciAddr, nil
}

// createAFPacketInterface attaches VPP to a Linux netdev through AF_PACKET
func (c *govppClient) createAFPacketInterface(ctx context.Context, req *CreateInterfaceRequest) (*Interface, error) {
	createReq := &af_packet.AfPacketCreateV3{
		Mode:        af_packet.AF_PACKET_API_MODE_ETHERNET,
		HostIfName:  req.DeviceInstance,
		Flags:       af_packet.AF_PACKET_API_FLAG_QDISC_BYPASS,
		NumRxQueues: max(req.NumRxQueues, 1),
		NumTxQueues: max(req.NumTxQueues, 1),
	}
	if req.QDisc {
		createReq.Flags &^= af_packet.AF_PACKET_API_FLAG_QDISC_BYPASS
	}
	if err := isolateAFPacketHostNetdev(ctx, req.DeviceInstance); err != nil {
		return nil, err
	}
	// A random MAC changes on every VPP restart and leaves stale neighbor
	// entries on peers, so derive a stable one from the host netdev.
	if mac, err := afPacketMACForHost(req.DeviceInstance); err == nil {
		copy(createReq.HwAddr[:], mac)
	} else {
		createReq.UseRandomHwAddr = true
	}

	var swIfIndex uint32
	reply := &af_packet.AfPacketCreateV3Reply{}
	err := c.ch.SendRequest(createReq).ReceiveReply(reply)
	switch {
	case errors.Is(err, api.IF_ALREADY_EXISTS):
		if req.QDisc {
			return nil, fmt.Errorf("cannot verify qdisc mode on existing AF_PACKET interface %s; recreate it", req.DeviceInstance)
		}
		// A previous attempt created the interface but failed before tagging
		// it; adopt the existing host-<netdev> interface.
		existing, findErr := c.findInterfaceByName(ctx, "host-"+req.DeviceInstance)
		if findErr != nil {
			return nil, fmt.Errorf("AF_PACKET create failed: %w (lookup existing: %v)", err, findErr)
		}
		swIfIndex = existing.SwIfIndex
	case err != nil:
		return nil, fmt.Errorf("AF_PACKET create failed: %w", err)
	case reply.Retval != 0:
		return nil, fmt.Errorf("AF_PACKET create returned error code: %d", reply.Retval)
	default:
		swIfIndex = uint32(reply.SwIfIndex)
	}

	if req.PCIAddress != "" {
		// Store PCI address in interface tag for reconciliation after restart
		tag, err := formatPortTag(strings.ToLower(req.PCIAddress), "", req.QDisc)
		if err != nil {
			return nil, err
		}
		if err := c.setInterfaceTag(ctx, swIfIndex, tag); err != nil {
			return nil, err
		}
	}

	// VPP defaults af_packet interfaces to a 9000 byte MTU, but frames larger
	// than the host netdev MTU are dropped silently. Match the L3 MTU to the
	// host so the LCP tap created next uses a working MTU (OSPF, PMTUD). The
	// hardware MTU cannot be changed: VPP would try to resize the host link.
	if mtu, err := hostInterfaceMTU(req.DeviceInstance); err == nil {
		mtuReq := &vppif.SwInterfaceSetMtu{
			SwIfIndex: interface_types.InterfaceIndex(swIfIndex),
			Mtu:       []uint32{uint32(mtu), 0, 0, 0},
		}
		mtuReply := &vppif.SwInterfaceSetMtuReply{}
		if err := c.ch.SendRequest(mtuReq).ReceiveReply(mtuReply); err != nil {
			return nil, fmt.Errorf("set AF_PACKET MTU: %w", err)
		}
	}

	iface, err := c.GetInterface(ctx, swIfIndex)
	if err != nil {
		return nil, err
	}
	if req.PCIAddress != "" {
		iface.PCIAddress = strings.ToLower(req.PCIAddress)
	}
	return iface, nil
}

func (c *govppClient) findInterfaceByName(ctx context.Context, name string) (*Interface, error) {
	ifaces, err := c.ListInterfaces(ctx)
	if err != nil {
		return nil, err
	}
	for _, iface := range ifaces {
		if iface.Name == name {
			return iface, nil
		}
	}
	return nil, fmt.Errorf("interface %s not found", name)
}

// isolateAFPacketHostNetdev keeps the kernel off the netdev that VPP reads
// through AF_PACKET. The kernel still receives every frame on it and would
// otherwise answer ARP for the LCP tap's addresses with the netdev's own MAC
// (Linux replies to ARP for any local address on any interface), and send
// IPv6 ND/RS from a link-local address.
func isolateAFPacketHostNetdev(ctx context.Context, linuxIfName string) error {
	ipPath, err := trustedCommandPath("ip")
	if err != nil {
		return fmt.Errorf("prepare AF_PACKET host interface %s: %w", linuxIfName, err)
	}
	for _, args := range [][]string{
		{"link", "set", "dev", linuxIfName, "arp", "off"},
		{"link", "set", "dev", linuxIfName, "addrgenmode", "none"},
		{"-6", "addr", "flush", "dev", linuxIfName, "scope", "link"},
	} {
		cmd := exec.CommandContext(ctx, ipPath, args...)
		if output, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("prepare AF_PACKET host interface %s (ip %s): %s: %w",
				linuxIfName, strings.Join(args, " "), strings.TrimSpace(string(output)), err)
		}
	}
	return nil
}

// afPacketMACForHost returns a locally administered MAC that is stable for a
// host netdev but differs from it, so the LCP tap's IPv6 link-local address
// does not collide with the one on the underlying netdev.
func afPacketMACForHost(linuxIfName string) (net.HardwareAddr, error) {
	data, err := os.ReadFile(filepath.Join("/sys/class/net", linuxIfName, "address"))
	if err != nil {
		return nil, err
	}
	hostMAC, err := net.ParseMAC(strings.TrimSpace(string(data)))
	if err != nil || len(hostMAC) != 6 {
		return nil, fmt.Errorf("parse MAC of %s: %v", linuxIfName, err)
	}
	return net.HardwareAddr{0x02, 0xfe, hostMAC[2], hostMAC[3], hostMAC[4], hostMAC[5]}, nil
}

func hostInterfaceMTU(linuxIfName string) (int, error) {
	data, err := os.ReadFile(filepath.Join("/sys/class/net", linuxIfName, "mtu"))
	if err != nil {
		return 0, err
	}
	mtu, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		return 0, fmt.Errorf("parse MTU of %s: %w", linuxIfName, err)
	}
	if mtu <= 0 || mtu > 65535 {
		return 0, fmt.Errorf("MTU of %s out of range: %d", linuxIfName, mtu)
	}
	return mtu, nil
}

// GetLinuxIfNameFromPCI retrieves Linux interface name from PCI address via sysfs
// This is exported for use in apply.go to resolve RDMA interface names
func GetLinuxIfNameFromPCI(pciAddr string) (string, error) {
	// Normalize PCI address to lowercase for consistent sysfs lookup
	pciAddr = strings.ToLower(pciAddr)

	// List network interfaces in /sys/bus/pci/devices/<pci>/net/. virtio NICs
	// expose their netdev one level deeper, under virtio<N>/net/.
	netPath := fmt.Sprintf("/sys/bus/pci/devices/%s/net", pciAddr)
	entries, err := os.ReadDir(netPath)
	if err != nil {
		virtioNetPaths, globErr := filepath.Glob(fmt.Sprintf("/sys/bus/pci/devices/%s/virtio*/net", pciAddr))
		if globErr != nil || len(virtioNetPaths) == 0 {
			return "", fmt.Errorf("failed to read PCI device net directory: %w", err)
		}
		entries, err = os.ReadDir(virtioNetPaths[0])
		if err != nil {
			return "", fmt.Errorf("failed to read PCI device net directory: %w", err)
		}
	}

	if len(entries) == 0 {
		return "", fmt.Errorf("no network interfaces found for PCI %s", pciAddr)
	}

	// Return the first interface name (usually there's only one)
	return entries[0].Name(), nil
}

// devErrorDetail formats the error_string of a failed dev API call; govpp
// returns the retval as the error but leaves the reply decoded.
func devErrorDetail(errorString string) string {
	if errorString == "" {
		return ""
	}
	return " (" + errorString + ")"
}

// detachDevice releases a device attached with dev_attach after a failed
// port creation.
func (c *govppClient) detachDevice(devIndex uint32) {
	_ = c.ch.SendRequest(&dev.DevDetach{DevIndex: devIndex}).ReceiveReply(&dev.DevDetachReply{})
}

// parsePCIAddress converts PCI address string (e.g., "0000:00:06.0") to u32 format
// VPP pci_address_t format: domain(16 bits) << 16 | bus(8 bits) << 8 | slot(5 bits) << 3 | function(3 bits)
func parsePCIAddress(addr string) (uint32, error) {
	parts := strings.Split(addr, ":")
	if len(parts) != 3 {
		return 0, fmt.Errorf("invalid PCI address format (expected DDDD:BB:SS.F)")
	}

	// Parse domain
	domain, err := strconv.ParseUint(parts[0], 16, 16)
	if err != nil {
		return 0, fmt.Errorf("invalid domain: %w", err)
	}

	// Parse bus
	bus, err := strconv.ParseUint(parts[1], 16, 8)
	if err != nil {
		return 0, fmt.Errorf("invalid bus: %w", err)
	}

	// Parse slot.function
	slotFunc := strings.Split(parts[2], ".")
	if len(slotFunc) != 2 {
		return 0, fmt.Errorf("invalid slot.function format")
	}

	slot, err := strconv.ParseUint(slotFunc[0], 16, 5)
	if err != nil {
		return 0, fmt.Errorf("invalid slot: %w", err)
	}

	function, err := strconv.ParseUint(slotFunc[1], 16, 3)
	if err != nil {
		return 0, fmt.Errorf("invalid function: %w", err)
	}

	// Combine into u32 according to VPP pci_address_t layout
	result := (uint32(domain&0xFFFF) << 16) | (uint32(bus&0xFF) << 8) | (uint32(slot&0x1F) << 3) | uint32(function&0x7)
	return result, nil
}

// SetInterfaceUp sets an interface to admin up state
func (c *govppClient) SetInterfaceUp(ctx context.Context, ifIndex uint32) error {
	if c.ch == nil {
		return fmt.Errorf("not connected to VPP")
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("operation cancelled: %w", err)
	}

	req := &vppif.SwInterfaceSetFlags{
		SwIfIndex: interface_types.InterfaceIndex(ifIndex),
		Flags:     interface_types.IF_STATUS_API_FLAG_ADMIN_UP,
	}

	reply := &vppif.SwInterfaceSetFlagsReply{}
	if err := c.ch.SendRequest(req).ReceiveReply(reply); err != nil {
		return fmt.Errorf("failed to set interface up: %w", err)
	}

	if reply.Retval != 0 {
		return fmt.Errorf("set interface up returned error code: %d", reply.Retval)
	}

	return nil
}

// SetInterfaceDown sets an interface to admin down state
func (c *govppClient) SetInterfaceDown(ctx context.Context, ifIndex uint32) error {
	if c.ch == nil {
		return fmt.Errorf("not connected to VPP")
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("operation cancelled: %w", err)
	}

	req := &vppif.SwInterfaceSetFlags{
		SwIfIndex: interface_types.InterfaceIndex(ifIndex),
		Flags:     0, // Clear all flags (admin down)
	}

	reply := &vppif.SwInterfaceSetFlagsReply{}
	if err := c.ch.SendRequest(req).ReceiveReply(reply); err != nil {
		return fmt.Errorf("failed to set interface down: %w", err)
	}

	if reply.Retval != 0 {
		return fmt.Errorf("set interface down returned error code: %d", reply.Retval)
	}

	return nil
}

// SetInterfaceAddress adds an IP address to an interface
func (c *govppClient) SetInterfaceAddress(ctx context.Context, ifIndex uint32, addr *net.IPNet) error {
	if c.ch == nil {
		return fmt.Errorf("not connected to VPP")
	}

	if addr == nil {
		return fmt.Errorf("address cannot be nil")
	}

	// Check for context cancellation
	select {
	case <-ctx.Done():
		return fmt.Errorf("operation cancelled: %w", ctx.Err())
	default:
	}

	// Normalize IP address: ensure IPv4 is in 4-byte form, IPv6 is in 16-byte form
	normalizedAddr := *addr
	if ip4 := addr.IP.To4(); ip4 != nil {
		normalizedAddr.IP = ip4
	} else if ip6 := addr.IP.To16(); ip6 != nil {
		normalizedAddr.IP = ip6
	} else {
		return fmt.Errorf("invalid IP address")
	}

	// Convert net.IPNet to AddressWithPrefix
	prefix := ip_types.NewAddressWithPrefix(normalizedAddr)

	req := &vppif.SwInterfaceAddDelAddress{
		SwIfIndex: interface_types.InterfaceIndex(ifIndex),
		IsAdd:     true,
		DelAll:    false,
		Prefix:    prefix,
	}

	reply := &vppif.SwInterfaceAddDelAddressReply{}
	if err := c.ch.SendRequest(req).ReceiveReply(reply); err != nil {
		return fmt.Errorf("failed to add interface address: %w", err)
	}

	if reply.Retval != 0 {
		return fmt.Errorf("add interface address returned error code: %d", reply.Retval)
	}

	return nil
}

// DeleteInterfaceAddress removes an IP address from an interface
func (c *govppClient) DeleteInterfaceAddress(ctx context.Context, ifIndex uint32, addr *net.IPNet) error {
	if c.ch == nil {
		return fmt.Errorf("not connected to VPP")
	}

	if addr == nil {
		return fmt.Errorf("address cannot be nil")
	}

	// Check for context cancellation
	select {
	case <-ctx.Done():
		return fmt.Errorf("operation cancelled: %w", ctx.Err())
	default:
	}

	// Normalize IP address: ensure IPv4 is in 4-byte form, IPv6 is in 16-byte form
	normalizedAddr := *addr
	if ip4 := addr.IP.To4(); ip4 != nil {
		normalizedAddr.IP = ip4
	} else if ip6 := addr.IP.To16(); ip6 != nil {
		normalizedAddr.IP = ip6
	} else {
		return fmt.Errorf("invalid IP address")
	}

	// Convert net.IPNet to AddressWithPrefix
	prefix := ip_types.NewAddressWithPrefix(normalizedAddr)

	req := &vppif.SwInterfaceAddDelAddress{
		SwIfIndex: interface_types.InterfaceIndex(ifIndex),
		IsAdd:     false,
		DelAll:    false,
		Prefix:    prefix,
	}

	reply := &vppif.SwInterfaceAddDelAddressReply{}
	if err := c.ch.SendRequest(req).ReceiveReply(reply); err != nil {
		return fmt.Errorf("failed to delete interface address: %w", err)
	}

	if reply.Retval != 0 {
		return fmt.Errorf("delete interface address returned error code: %d", reply.Retval)
	}

	return nil
}

// EnsureISISPunt enables the bidirectional LCP cross-connect for IS-IS.
// VPP 26.10 exposes a global registration, with no unregister operation.
func (c *govppClient) EnsureISISPunt(ctx context.Context) error {
	if c.conn == nil {
		return fmt.Errorf("not connected to VPP")
	}
	const isis = 0x83
	svc := lcp.NewServiceClient(c.conn)
	current, err := svc.LcpOsiProtoGet(ctx, &lcp.LcpOsiProtoGet{})
	if err != nil {
		return fmt.Errorf("read LCP OSI protocols: %w", err)
	}
	if slices.Contains(current.OsiProtos, byte(isis)) {
		return nil
	}
	if _, err := svc.LcpOsiProtoEnable(ctx, &lcp.LcpOsiProtoEnable{OsiProto: isis}); err != nil {
		return fmt.Errorf("enable LCP IS-IS forwarding: %w", err)
	}
	return nil
}

// SetMPLSInterface enables or disables MPLS forwarding on an interface.
func (c *govppClient) SetMPLSInterface(ctx context.Context, ifIndex uint32, enabled bool) error {
	if c.ch == nil {
		return fmt.Errorf("not connected to VPP")
	}

	select {
	case <-ctx.Done():
		return fmt.Errorf("operation cancelled: %w", ctx.Err())
	default:
	}

	if enabled {
		// VPP refuses to enable MPLS on an interface ("No such FIB / VRF")
		// until the default MPLS table exists. Adding it again is harmless.
		tableReq := &mpls.MplsTableAddDel{MtIsAdd: true, MtTable: mpls.MplsTable{MtTableID: 0}}
		tableReply := &mpls.MplsTableAddDelReply{}
		if err := c.ch.SendRequest(tableReq).ReceiveReply(tableReply); err != nil {
			return fmt.Errorf("failed to create MPLS table 0: %w", err)
		}
	}

	req := &mpls.SwInterfaceSetMplsEnable{
		SwIfIndex: interface_types.InterfaceIndex(ifIndex),
		Enable:    enabled,
	}
	reply := &mpls.SwInterfaceSetMplsEnableReply{}
	if err := c.ch.SendRequest(req).ReceiveReply(reply); err != nil {
		return fmt.Errorf("failed to set MPLS interface state: %w", err)
	}
	if reply.Retval != 0 {
		return fmt.Errorf("set MPLS interface state returned error code: %d", reply.Retval)
	}
	return nil
}

// AddIPTable creates an IPv4 or IPv6 FIB table.
func (c *govppClient) AddIPTable(ctx context.Context, table IPTable) error {
	return c.setIPTable(ctx, table, true)
}

// DeleteIPTable deletes an IPv4 or IPv6 FIB table.
func (c *govppClient) DeleteIPTable(ctx context.Context, table IPTable) error {
	return c.setIPTable(ctx, table, false)
}

func (c *govppClient) setIPTable(ctx context.Context, table IPTable, add bool) error {
	if c.ch == nil {
		return fmt.Errorf("not connected to VPP")
	}

	select {
	case <-ctx.Done():
		return fmt.Errorf("operation cancelled: %w", ctx.Err())
	default:
	}

	req := &vppip.IPTableAddDelV2{
		Table: vppip.IPTable{
			TableID: table.ID,
			IsIP6:   table.IsIPv6,
			Name:    table.Name,
		},
		CreateMfib: true,
		IsAdd:      add,
	}
	reply := &vppip.IPTableAddDelV2Reply{}
	if err := c.ch.SendRequest(req).ReceiveReply(reply); err != nil {
		return fmt.Errorf("failed to configure IP table: %w", err)
	}
	if reply.Retval != 0 {
		action := "add"
		if !add {
			action = "delete"
		}
		return fmt.Errorf("%s IP table returned error code: %d", action, reply.Retval)
	}
	return nil
}

// SetInterfaceTable binds an interface to an IPv4 or IPv6 FIB table.
func (c *govppClient) SetInterfaceTable(ctx context.Context, ifIndex uint32, tableID uint32, isIPv6 bool) error {
	if c.ch == nil {
		return fmt.Errorf("not connected to VPP")
	}

	select {
	case <-ctx.Done():
		return fmt.Errorf("operation cancelled: %w", ctx.Err())
	default:
	}

	req := &vppif.SwInterfaceSetTable{
		SwIfIndex: interface_types.InterfaceIndex(ifIndex),
		IsIPv6:    isIPv6,
		VrfID:     tableID,
	}
	reply := &vppif.SwInterfaceSetTableReply{}
	if err := c.ch.SendRequest(req).ReceiveReply(reply); err != nil {
		return fmt.Errorf("failed to set interface table: %w", err)
	}
	if reply.Retval != 0 {
		return fmt.Errorf("set interface table returned error code: %d", reply.Retval)
	}
	return nil
}

// GetInterfaceTable returns the IPv4 or IPv6 FIB table bound to an interface.
func (c *govppClient) GetInterfaceTable(ctx context.Context, ifIndex uint32, isIPv6 bool) (uint32, error) {
	if c.ch == nil {
		return 0, fmt.Errorf("not connected to VPP")
	}

	select {
	case <-ctx.Done():
		return 0, fmt.Errorf("operation cancelled: %w", ctx.Err())
	default:
	}

	req := &vppif.SwInterfaceGetTable{
		SwIfIndex: interface_types.InterfaceIndex(ifIndex),
		IsIPv6:    isIPv6,
	}
	reply := &vppif.SwInterfaceGetTableReply{}
	if err := c.ch.SendRequest(req).ReceiveReply(reply); err != nil {
		return 0, fmt.Errorf("failed to get interface table: %w", err)
	}
	if reply.Retval != 0 {
		return 0, fmt.Errorf("get interface table returned error code: %d", reply.Retval)
	}
	return reply.VrfID, nil
}

// GetQoSCapabilities reports class-of-service dataplane support for the bundled VPP binapi set.
func (c *govppClient) GetQoSCapabilities(ctx context.Context) (QoSCapabilities, error) {
	if err := ctx.Err(); err != nil {
		return QoSCapabilities{}, err
	}
	return QoSCapabilities{
		MetadataBinding:     true,
		QueueScheduler:      false,
		Policer:             c.ch != nil && c.ch.CheckCompatiblity(&policer.PolicerAdd{}, &policer.PolicerDump{}, &policer.PolicerAddDel{}, &policer.PolicerOutput{}) == nil,
		OperationalCounters: false,
		Diagnostics: []string{
			"Native VPP scheduling is not managed. linux-htb and linux-htb-ef require AF_PACKET with qdisc enabled and Linux tc.",
		},
	}, nil
}

// SetQoSProfile binds output QoS policy intent to an interface.
func (c *govppClient) SetQoSProfile(ctx context.Context, ifIndex uint32, profile QoSProfile) error {
	if profile.Name == "" {
		return fmt.Errorf("QoS profile name is required")
	}

	// Policing is applied separately; retain the profile name for inspection.
	tag, err := c.interfaceTagWithQoSProfile(ctx, ifIndex, profile.Name)
	if err != nil {
		return err
	}
	if err := c.setInterfaceTag(ctx, ifIndex, tag); err != nil {
		return fmt.Errorf("set QoS profile tag: %w", err)
	}
	return nil
}

// ClearQoSProfile removes output QoS policy intent from an interface.
func (c *govppClient) ClearQoSProfile(ctx context.Context, ifIndex uint32) error {
	if c.ch == nil {
		return fmt.Errorf("not connected to VPP")
	}

	iface, err := c.GetInterface(ctx, ifIndex)
	if err != nil {
		return fmt.Errorf("get interface for QoS profile clear: %w", err)
	}
	if iface.PCIAddress == "" {
		if err := c.clearInterfaceTag(ctx, ifIndex); err != nil {
			return fmt.Errorf("clear QoS profile tag: %w", err)
		}
		return nil
	}

	tag, err := formatPortTag(iface.PCIAddress, "", iface.QDisc)
	if err != nil {
		return err
	}
	if err := c.setInterfaceTag(ctx, ifIndex, tag); err != nil {
		return fmt.Errorf("clear QoS profile tag: %w", err)
	}
	return nil
}

// AddBridgeDomain creates a VPP bridge domain.
func (c *govppClient) AddBridgeDomain(ctx context.Context, bridge BridgeDomain) error {
	if c.conn == nil {
		return fmt.Errorf("not connected to VPP")
	}
	if bridge.ID == 0 {
		return fmt.Errorf("bridge domain ID cannot be 0")
	}
	select {
	case <-ctx.Done():
		return fmt.Errorf("operation cancelled: %w", ctx.Err())
	default:
	}

	_, err := l2.NewServiceClient(c.conn).BridgeDomainAddDelV2(ctx, &l2.BridgeDomainAddDelV2{
		BdID:    bridge.ID,
		Flood:   bridge.Flood,
		UuFlood: bridge.UUFlood,
		Forward: bridge.Forward,
		Learn:   bridge.Learn,
		MacAge:  bridge.AgeMinutes,
		BdTag:   bridge.Tag,
		IsAdd:   true,
	})
	if err != nil {
		return fmt.Errorf("add bridge domain %d: %w", bridge.ID, err)
	}
	return nil
}

// DeleteBridgeDomain deletes a VPP bridge domain.
func (c *govppClient) DeleteBridgeDomain(ctx context.Context, bridgeID uint32) error {
	if c.conn == nil {
		return fmt.Errorf("not connected to VPP")
	}
	if bridgeID == 0 {
		return fmt.Errorf("bridge domain ID cannot be 0")
	}
	select {
	case <-ctx.Done():
		return fmt.Errorf("operation cancelled: %w", ctx.Err())
	default:
	}

	_, err := l2.NewServiceClient(c.conn).BridgeDomainAddDelV2(ctx, &l2.BridgeDomainAddDelV2{
		BdID:  bridgeID,
		IsAdd: false,
	})
	if err != nil {
		return fmt.Errorf("delete bridge domain %d: %w", bridgeID, err)
	}
	return nil
}

// CreateVXLAN creates a VXLAN tunnel interface.
func (c *govppClient) CreateVXLAN(ctx context.Context, req VXLANRequest) (*Interface, error) {
	if c.conn == nil {
		return nil, fmt.Errorf("not connected to VPP")
	}
	if err := validateVXLANRequest(req); err != nil {
		return nil, err
	}
	select {
	case <-ctx.Done():
		return nil, fmt.Errorf("operation cancelled: %w", ctx.Err())
	default:
	}

	reply, err := vxlan.NewServiceClient(c.conn).VxlanAddDelTunnelV3(ctx, &vxlan.VxlanAddDelTunnelV3{
		IsAdd:          true,
		Instance:       ^uint32(0),
		SrcAddress:     ip_types.NewAddress(req.SourceAddress),
		DstAddress:     ip_types.NewAddress(req.DestinationAddress),
		DstPort:        4789,
		McastSwIfIndex: interface_types.InterfaceIndex(vxlanMulticastInterfaceIndex(req)),
		EncapVrfID:     req.EncapsulationTable,
		DecapNextIndex: ^uint32(0),
		Vni:            req.VNI,
		IsL3:           req.L3,
	})
	if err != nil {
		return nil, fmt.Errorf("create VXLAN tunnel VNI %d: %w", req.VNI, err)
	}
	return c.GetInterface(ctx, uint32(reply.SwIfIndex))
}

// DeleteVXLAN deletes a VXLAN tunnel interface.
func (c *govppClient) DeleteVXLAN(ctx context.Context, req VXLANRequest) error {
	if c.conn == nil {
		return fmt.Errorf("not connected to VPP")
	}
	if err := validateVXLANRequest(req); err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return fmt.Errorf("operation cancelled: %w", ctx.Err())
	default:
	}

	_, err := vxlan.NewServiceClient(c.conn).VxlanAddDelTunnelV3(ctx, &vxlan.VxlanAddDelTunnelV3{
		IsAdd:          false,
		Instance:       ^uint32(0),
		SrcAddress:     ip_types.NewAddress(req.SourceAddress),
		DstAddress:     ip_types.NewAddress(req.DestinationAddress),
		DstPort:        4789,
		McastSwIfIndex: interface_types.InterfaceIndex(vxlanMulticastInterfaceIndex(req)),
		EncapVrfID:     req.EncapsulationTable,
		DecapNextIndex: ^uint32(0),
		Vni:            req.VNI,
		IsL3:           req.L3,
	})
	if err != nil {
		return fmt.Errorf("delete VXLAN tunnel VNI %d: %w", req.VNI, err)
	}
	return nil
}

func vxlanMulticastInterfaceIndex(req VXLANRequest) uint32 {
	if req.DestinationAddress != nil && req.DestinationAddress.IsMulticast() {
		return req.MulticastInterfaceIndex
	}
	return ^uint32(0)
}

// SetInterfaceL2Bridge attaches or detaches an interface to a VPP bridge domain.
func (c *govppClient) SetInterfaceL2Bridge(ctx context.Context, ifIndex uint32, bridgeID uint32, enable bool) error {
	return c.setL2Bridge(ctx, ifIndex, bridgeID, enable, 0)
}

func (c *govppClient) setL2Bridge(ctx context.Context, ifIndex, bridgeID uint32, enable bool, shg uint8) error {
	if c.conn == nil {
		return fmt.Errorf("not connected to VPP")
	}
	if bridgeID == 0 {
		return fmt.Errorf("bridge domain ID cannot be 0")
	}
	select {
	case <-ctx.Done():
		return fmt.Errorf("operation cancelled: %w", ctx.Err())
	default:
	}

	_, err := l2.NewServiceClient(c.conn).SwInterfaceSetL2Bridge(ctx, &l2.SwInterfaceSetL2Bridge{
		RxSwIfIndex: interface_types.InterfaceIndex(ifIndex),
		BdID:        bridgeID,
		PortType:    l2.L2_API_PORT_TYPE_NORMAL,
		Shg:         shg,
		Enable:      enable,
	})
	if err != nil {
		action := "attach"
		if !enable {
			action = "detach"
		}
		return fmt.Errorf("%s interface %d to bridge domain %d: %w", action, ifIndex, bridgeID, err)
	}
	return nil
}

func (c *govppClient) AttachEVPNTunnel(ctx context.Context, ifIndex, bridgeID uint32) error {
	if err := c.setL2Bridge(ctx, ifIndex, bridgeID, true, 1); err != nil {
		return err
	}
	_, err := l2.NewServiceClient(c.conn).L2Flags(ctx, &l2.L2Flags{
		SwIfIndex:     interface_types.InterfaceIndex(ifIndex),
		FeatureBitmap: uint32(l2.L2_INTF_FEAT_LEARN),
		IsSet:         false,
	})
	return err
}

func (c *govppClient) LearnedMACs(ctx context.Context, ifIndex, bridgeID uint32) (map[[6]byte]bool, error) {
	if c.conn == nil || bridgeID == 0 {
		return nil, fmt.Errorf("missing VPP connection or bridge domain")
	}
	stream, err := l2.NewServiceClient(c.conn).L2FibTableDump(ctx, &l2.L2FibTableDump{BdID: bridgeID})
	if err != nil {
		return nil, err
	}
	macs := make(map[[6]byte]bool)
	for {
		entry, err := stream.Recv()
		if err == io.EOF {
			return macs, nil
		}
		if err != nil {
			return nil, err
		}
		if entry.BdID == bridgeID && uint32(entry.SwIfIndex) == ifIndex &&
			!entry.StaticMac && !entry.FilterMac && !entry.BviMac &&
			entry.Mac != [6]byte{} && entry.Mac[0]&1 == 0 {
			macs[entry.Mac] = true
		}
	}
}

func (c *govppClient) SetEVPNMAC(ctx context.Context, ifIndex, bridgeID uint32, mac [6]byte, add, movable bool) error {
	if c.conn == nil {
		return fmt.Errorf("not connected to VPP")
	}
	if bridgeID == 0 || mac == [6]byte{} || mac[0]&1 != 0 {
		return fmt.Errorf("invalid EVPN MAC or bridge domain")
	}
	_, err := l2.NewServiceClient(c.conn).L2fibAddDel(ctx, &l2.L2fibAddDel{
		SwIfIndex: interface_types.InterfaceIndex(ifIndex),
		BdID:      bridgeID,
		Mac:       mac,
		// VPP exempts API-provisioned entries from aging independently of
		// STATIC. STATIC also drops a source seen on a different port.
		StaticMac: !movable,
		IsAdd:     add,
	})
	return err
}

func validateVXLANRequest(req VXLANRequest) error {
	if req.VNI == 0 || req.VNI > 16777215 {
		return fmt.Errorf("VXLAN VNI must be between 1 and 16777215, got %d", req.VNI)
	}
	if req.SourceAddress == nil || req.SourceAddress.To16() == nil {
		return fmt.Errorf("VXLAN source address is required")
	}
	if req.DestinationAddress == nil || req.DestinationAddress.To16() == nil {
		return fmt.Errorf("VXLAN destination address is required")
	}
	if (req.SourceAddress.To4() == nil) != (req.DestinationAddress.To4() == nil) {
		return fmt.Errorf("VXLAN source and destination address families must match")
	}
	return nil
}

func (c *govppClient) interfaceTagWithQoSProfile(ctx context.Context, ifIndex uint32, profileName string) (string, error) {
	if c.ch == nil {
		return "", fmt.Errorf("not connected to VPP")
	}

	iface, err := c.GetInterface(ctx, ifIndex)
	if err != nil {
		return "", fmt.Errorf("get interface for QoS profile binding: %w", err)
	}
	return formatPortTag(iface.PCIAddress, profileName, iface.QDisc)
}

// ListInterfaceCounters returns packet and byte counters by VPP interface index.
func (c *govppClient) ListInterfaceCounters(ctx context.Context) (map[uint32]InterfaceCounters, error) {
	statsConn, err := c.ensureStatsConnection(ctx)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("operation cancelled: %w", err)
	}

	stats := &api.InterfaceStats{}
	if err := statsConn.GetInterfaceStats(stats); err != nil {
		c.closeStatsConnection()
		return nil, fmt.Errorf("get VPP interface counters: %w", err)
	}

	counters := make(map[uint32]InterfaceCounters, len(stats.Interfaces))
	for _, iface := range stats.Interfaces {
		counters[iface.InterfaceIndex] = convertInterfaceCounters(iface)
	}
	return counters, nil
}

// ListInterfaceQueuePlacements returns RX/TX queue placement by VPP interface index.
func (c *govppClient) ListInterfaceQueuePlacements(ctx context.Context) (map[uint32]InterfaceQueuePlacements, error) {
	if c.conn == nil {
		return nil, fmt.Errorf("not connected to VPP")
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("operation cancelled: %w", err)
	}

	svc := vppif.NewServiceClient(c.conn)
	placements := make(map[uint32]InterfaceQueuePlacements)
	if err := c.collectRxQueuePlacements(ctx, svc, placements); err != nil {
		return nil, err
	}
	if err := c.collectTxQueuePlacements(ctx, svc, placements); err != nil {
		return nil, err
	}
	return placements, nil
}

func (c *govppClient) collectRxQueuePlacements(ctx context.Context, svc vppif.RPCService, placements map[uint32]InterfaceQueuePlacements) error {
	stream, err := svc.SwInterfaceRxPlacementDump(ctx, &vppif.SwInterfaceRxPlacementDump{
		SwIfIndex: interface_types.InterfaceIndex(^uint32(0)),
	})
	if err != nil {
		return fmt.Errorf("dump RX queue placements: %w", err)
	}

	for {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("operation cancelled: %w", err)
		}
		detail, err := stream.Recv()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("receive RX queue placement: %w", err)
		}
		if detail == nil {
			continue
		}
		ifIndex := uint32(detail.SwIfIndex)
		placement := placements[ifIndex]
		placement.Rx = append(placement.Rx, InterfaceRxQueuePlacement{
			QueueID:  detail.QueueID,
			WorkerID: detail.WorkerID,
			Mode:     rxModeName(detail.Mode),
		})
		placements[ifIndex] = placement
	}
}

func (c *govppClient) collectTxQueuePlacements(ctx context.Context, svc vppif.RPCService, placements map[uint32]InterfaceQueuePlacements) error {
	cursor := uint32(0)
	for {
		stream, err := svc.SwInterfaceTxPlacementGet(ctx, &vppif.SwInterfaceTxPlacementGet{
			Cursor:    cursor,
			SwIfIndex: interface_types.InterfaceIndex(^uint32(0)),
		})
		if err != nil {
			return fmt.Errorf("get TX queue placements: %w", err)
		}

		nextCursor := uint32(0)
		for {
			if err := ctx.Err(); err != nil {
				return fmt.Errorf("operation cancelled: %w", err)
			}
			detail, reply, err := stream.Recv()
			// VPP returns the vector length on success. Only EAGAIN
			// indicates that the cursor points to another page.
			if err == io.EOF {
				if reply == nil {
					return fmt.Errorf("receive TX queue placement reply: %w", io.ErrUnexpectedEOF)
				}
				return nil
			}
			if errors.Is(err, api.EAGAIN) && reply != nil {
				nextCursor = reply.Cursor
				break
			}
			if err != nil {
				return fmt.Errorf("receive TX queue placement: %w", err)
			}
			if detail == nil {
				continue
			}
			ifIndex := uint32(detail.SwIfIndex)
			threads := append([]uint32(nil), detail.Threads...)
			placement := placements[ifIndex]
			placement.Tx = append(placement.Tx, InterfaceTxQueuePlacement{
				QueueID: detail.QueueID,
				Shared:  detail.Shared != 0,
				Threads: threads,
			})
			placements[ifIndex] = placement
		}
		if nextCursor <= cursor || nextCursor == ^uint32(0) {
			return fmt.Errorf("TX placement cursor did not advance: %d", nextCursor)
		}
		cursor = nextCursor
	}
}

func rxModeName(mode interface_types.RxMode) string {
	switch mode {
	case interface_types.RX_MODE_API_POLLING:
		return "polling"
	case interface_types.RX_MODE_API_INTERRUPT:
		return "interrupt"
	case interface_types.RX_MODE_API_ADAPTIVE:
		return "adaptive"
	case interface_types.RX_MODE_API_DEFAULT:
		return "default"
	default:
		return "unknown"
	}
}

func (c *govppClient) ensureStatsConnection(ctx context.Context) (*core.StatsConnection, error) {
	if c.statsConn != nil {
		return c.statsConn, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("operation cancelled: %w", err)
	}
	statsSocketPath := c.statsSocketPath
	if statsSocketPath == "" {
		statsSocketPath = statsclient.DefaultSocketName
	}

	client := statsclient.NewStatsClient(
		statsSocketPath,
		statsclient.SetSocketRetryTimeout(apiTimeout),
		statsclient.SetSocketRetryPeriod(100*time.Millisecond),
	)
	conn, err := core.ConnectStats(client)
	if err != nil {
		return nil, fmt.Errorf("connect to VPP stats socket %s: %w", statsSocketPath, err)
	}
	c.statsConn = conn
	return conn, nil
}

func (c *govppClient) closeStatsConnection() {
	if c.statsConn != nil {
		c.statsConn.Disconnect()
		c.statsConn = nil
	}
}

func convertInterfaceCounters(iface api.InterfaceCounters) InterfaceCounters {
	return InterfaceCounters{
		RxPackets: iface.Rx.Packets,
		TxPackets: iface.Tx.Packets,
		RxBytes:   iface.Rx.Bytes,
		TxBytes:   iface.Tx.Bytes,
		RxErrors:  iface.RxErrors,
		TxErrors:  iface.TxErrors,
		Drops:     iface.Drops,
	}
}

// GetInterface retrieves interface information by index
func (c *govppClient) GetInterface(ctx context.Context, ifIndex uint32) (*Interface, error) {
	if c.ch == nil {
		return nil, fmt.Errorf("not connected to VPP")
	}

	// Dump interface with specific index
	req := &vppif.SwInterfaceDump{
		SwIfIndex:  interface_types.InterfaceIndex(ifIndex),
		NameFilter: "",
	}

	reqCtx := c.ch.SendMultiRequest(req)

	// Drain the whole dump, including its control_ping_reply, so a stale reply
	// is not left on the channel for the next request.
	var found *Interface
	for {
		// Check for context cancellation in loop
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("operation cancelled: %w", ctx.Err())
		default:
		}

		msg := &vppif.SwInterfaceDetails{}
		stop, err := reqCtx.ReceiveReply(msg)
		if err != nil {
			return nil, fmt.Errorf("failed to receive interface details: %w", err)
		}
		if stop {
			break
		}

		// Check if this is the interface we're looking for
		if found == nil && uint32(msg.SwIfIndex) == ifIndex {
			found = convertToInterface(msg)
		}
	}

	if found != nil {
		return found, nil
	}
	return nil, fmt.Errorf("interface with index %d not found", ifIndex)
}

// ListInterfaces lists all VPP interfaces
func (c *govppClient) ListInterfaces(ctx context.Context) ([]*Interface, error) {
	if c.ch == nil {
		return nil, fmt.Errorf("not connected to VPP")
	}

	// Dump all interfaces (SwIfIndex ^uint32(0) means all)
	req := &vppif.SwInterfaceDump{
		SwIfIndex:  interface_types.InterfaceIndex(^uint32(0)),
		NameFilter: "",
	}

	reqCtx := c.ch.SendMultiRequest(req)

	var details []*vppif.SwInterfaceDetails
	for {
		// Check for context cancellation in loop
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("operation cancelled: %w", ctx.Err())
		default:
		}

		msg := &vppif.SwInterfaceDetails{}
		stop, err := reqCtx.ReceiveReply(msg)
		if err != nil {
			return nil, fmt.Errorf("failed to receive interface details: %w", err)
		}
		if stop {
			break
		}
		details = append(details, msg)
	}

	// Address dumps must start only after the interface dump has completed:
	// replies on a single GoVPP channel cannot interleave two multi-requests.
	var interfaces []*Interface
	for _, msg := range details {
		iface := convertToInterface(msg)

		// Populate IP addresses for this interface
		addresses, err := c.getInterfaceAddresses(ctx, uint32(msg.SwIfIndex))
		if err != nil {
			// Note: We don't fail the entire operation if IP address dump fails
			// for a single interface. The interface may not have IP addresses,
			// or the context may have been cancelled.
			// We leave Addresses as empty slice and continue.
			// Callers should check context.Err() if they need to detect cancellation.
		} else {
			iface.Addresses = addresses
		}

		interfaces = append(interfaces, iface)
	}

	// Final check for context cancellation after loop completes
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("operation cancelled: %w", err)
	}

	return interfaces, nil
}

// getInterfaceAddresses retrieves IP addresses for a specific interface
func (c *govppClient) getInterfaceAddresses(ctx context.Context, swIfIndex uint32) ([]*net.IPNet, error) {
	if c.ch == nil {
		return nil, fmt.Errorf("not connected to VPP")
	}

	var addresses []*net.IPNet

	// Get IPv4 addresses
	req4 := &vppip.IPAddressDump{
		SwIfIndex: interface_types.InterfaceIndex(swIfIndex),
		IsIPv6:    false,
	}
	reqCtx4 := c.ch.SendMultiRequest(req4)

	for {
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("operation cancelled: %w", ctx.Err())
		default:
		}

		msg := &vppip.IPAddressDetails{}
		stop, err := reqCtx4.ReceiveReply(msg)
		if err != nil {
			return nil, fmt.Errorf("failed to receive IPv4 address details: %w", err)
		}
		if stop {
			break
		}

		// Convert VPP AddressWithPrefix to net.IPNet
		ipNet := convertVPPAddressToIPNet(msg.Prefix, false)
		if ipNet != nil {
			addresses = append(addresses, ipNet)
		}
	}

	// Get IPv6 addresses
	req6 := &vppip.IPAddressDump{
		SwIfIndex: interface_types.InterfaceIndex(swIfIndex),
		IsIPv6:    true,
	}
	reqCtx6 := c.ch.SendMultiRequest(req6)

	for {
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("operation cancelled: %w", ctx.Err())
		default:
		}

		msg := &vppip.IPAddressDetails{}
		stop, err := reqCtx6.ReceiveReply(msg)
		if err != nil {
			return nil, fmt.Errorf("failed to receive IPv6 address details: %w", err)
		}
		if stop {
			break
		}

		// Convert VPP AddressWithPrefix to net.IPNet
		ipNet := convertVPPAddressToIPNet(msg.Prefix, true)
		if ipNet != nil {
			addresses = append(addresses, ipNet)
		}
	}

	return addresses, nil
}

// convertVPPAddressToIPNet converts VPP AddressWithPrefix to net.IPNet
func convertVPPAddressToIPNet(prefix ip_types.AddressWithPrefix, isIPv6 bool) *net.IPNet {
	var ip net.IP
	if isIPv6 {
		ip6 := prefix.Address.Un.GetIP6()
		ip = net.IP(ip6[:])
	} else {
		ipv4 := prefix.Address.Un.GetIP4()
		ip = net.IPv4(ipv4[0], ipv4[1], ipv4[2], ipv4[3])
	}

	// Create IPNet with prefix length
	mask := net.CIDRMask(int(prefix.Len), func() int {
		if isIPv6 {
			return 128
		}
		return 32
	}())

	return &net.IPNet{
		IP:   ip,
		Mask: mask,
	}
}

// convertToInterface converts VPP SwInterfaceDetails to Interface
func convertToInterface(msg *vppif.SwInterfaceDetails) *Interface {
	adminUp := (msg.Flags & interface_types.IF_STATUS_API_FLAG_ADMIN_UP) != 0
	linkUp := (msg.Flags & interface_types.IF_STATUS_API_FLAG_LINK_UP) != 0

	iface := &Interface{
		SwIfIndex: uint32(msg.SwIfIndex),
		Name:      msg.InterfaceName,
		AdminUp:   adminUp,
		LinkUp:    linkUp,
		MAC:       net.HardwareAddr(msg.L2Address[:]),
		Addresses: nil, // IP addresses will be populated by separate API calls
	}

	// Extract PCI address from interface tag if available.
	fields := parseInterfaceTag(msg.Tag)
	if fields["pci"] != "" {
		iface.PCIAddress = fields["pci"]
	}
	iface.QDisc = fields["qdisc"] == "1"
	if fields["qos"] != "" {
		iface.QoSProfile = fields["qos"]
	}

	return iface
}

// setInterfaceTag sets a tag on a VPP interface for metadata storage
func (c *govppClient) setInterfaceTag(ctx context.Context, ifIndex uint32, tag string) error {
	if c.ch == nil {
		return fmt.Errorf("not connected to VPP")
	}
	select {
	case <-ctx.Done():
		return fmt.Errorf("operation cancelled: %w", ctx.Err())
	default:
	}

	req := &vppif.SwInterfaceTagAddDel{
		IsAdd:     true,
		SwIfIndex: interface_types.InterfaceIndex(ifIndex),
		Tag:       tag,
	}

	reply := &vppif.SwInterfaceTagAddDelReply{}
	if err := c.ch.SendRequest(req).ReceiveReply(reply); err != nil {
		return fmt.Errorf("failed to set interface tag: %w", err)
	}

	if reply.Retval != 0 {
		return fmt.Errorf("set interface tag returned error code: %d", reply.Retval)
	}

	return nil
}

func (c *govppClient) clearInterfaceTag(ctx context.Context, ifIndex uint32) error {
	if c.ch == nil {
		return fmt.Errorf("not connected to VPP")
	}
	select {
	case <-ctx.Done():
		return fmt.Errorf("operation cancelled: %w", ctx.Err())
	default:
	}

	req := &vppif.SwInterfaceTagAddDel{
		IsAdd:     false,
		SwIfIndex: interface_types.InterfaceIndex(ifIndex),
	}

	reply := &vppif.SwInterfaceTagAddDelReply{}
	if err := c.ch.SendRequest(req).ReceiveReply(reply); err != nil {
		return fmt.Errorf("failed to clear interface tag: %w", err)
	}
	if reply.Retval != 0 {
		return fmt.Errorf("clear interface tag returned error code: %d", reply.Retval)
	}
	return nil
}

func formatPortTag(pciAddress, qosProfile string, qdisc bool) (string, error) {
	fields := make([]string, 0, 2)
	if qdisc {
		fields = append(fields, "qdisc=1")
	}
	if pciAddress != "" {
		if err := validateInterfaceTagValue("PCI address", pciAddress); err != nil {
			return "", err
		}
		fields = append(fields, "pci="+pciAddress)
	}
	if qosProfile != "" {
		if err := validateInterfaceTagValue("QoS profile", qosProfile); err != nil {
			return "", err
		}
		fields = append(fields, "qos="+qosProfile)
	}

	tag := strings.Join(fields, ";")
	if len(tag) > 64 {
		return "", fmt.Errorf("interface tag %q exceeds VPP 64 byte limit", tag)
	}
	return tag, nil
}

func validateInterfaceTagValue(field, value string) error {
	if strings.ContainsAny(value, ";=") {
		return fmt.Errorf("%s %q contains unsupported interface tag delimiter", field, value)
	}
	return nil
}

func parseInterfaceTag(tag string) map[string]string {
	fields := make(map[string]string)
	for _, part := range strings.Split(tag, ";") {
		key, value, ok := strings.Cut(part, "=")
		if !ok || key == "" {
			continue
		}
		fields[key] = value
	}
	return fields
}

// checkSocketAccess verifies socket accessibility.
func checkSocketAccess(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}

	if info.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("not a socket: %s", path)
	}

	if err := checkSocketWritableByProcess(info); err != nil {
		return err
	}

	return nil
}

func checkSocketWritableByProcess(info os.FileInfo) error {
	mode := info.Mode().Perm()
	if mode&0002 != 0 || os.Geteuid() == 0 {
		return nil
	}

	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return nil
	}

	euid := os.Geteuid()
	if int(stat.Uid) == euid && mode&0200 != 0 {
		return nil
	}

	gids, err := os.Getgroups()
	if err != nil {
		return fmt.Errorf("inspect process groups: %w", err)
	}
	egid := os.Getegid()
	if !containsGroupID(gids, egid) {
		gids = append(gids, egid)
	}
	for _, gid := range gids {
		if int(stat.Gid) == gid && mode&0020 != 0 {
			return nil
		}
	}

	return fmt.Errorf("socket mode=%04o owner uid=%d gid=%d is not writable by uid=%d gids=%v", mode, stat.Uid, stat.Gid, euid, gids)
}

func containsGroupID(groups []int, want int) bool {
	for _, group := range groups {
		if group == want {
			return true
		}
	}
	return false
}

// CreateLCPInterface creates an LCP pair for an existing VPP interface
func (c *govppClient) CreateLCPInterface(ctx context.Context, ifIndex uint32, linuxIfName string) error {
	if c.ch == nil {
		return fmt.Errorf("not connected to VPP")
	}

	// Validate Linux interface name
	if err := ValidateLinuxIfName(linuxIfName); err != nil {
		return fmt.Errorf("invalid Linux interface name: %w", err)
	}

	// Check for context cancellation
	select {
	case <-ctx.Done():
		return fmt.Errorf("operation cancelled: %w", ctx.Err())
	default:
	}

	// Use lcp_itf_pair_add_del_v2 (most stable for VPP 24.10)
	req := &lcp.LcpItfPairAddDelV2{
		IsAdd:      true,
		SwIfIndex:  interface_types.InterfaceIndex(ifIndex),
		HostIfName: linuxIfName,
		HostIfType: lcp.LCP_API_ITF_HOST_TAP, // Always use TAP
		Netns:      "",                       // Default namespace
	}

	reply := &lcp.LcpItfPairAddDelV2Reply{}
	if err := c.ch.SendRequest(req).ReceiveReply(reply); err != nil {
		return fmt.Errorf("failed to create LCP pair: %w", err)
	}

	if reply.Retval != 0 {
		return fmt.Errorf("LCP pair add failed: retval=%d (VPP error code)", reply.Retval)
	}

	return c.ensureLCPHostMAC(ctx, ifIndex, linuxIfName)
}

// ensureLCPHostMAC makes the Linux side of an LCP pair use the VPP interface
// MAC. If they differ, ARP replies from Linux advertise a MAC that VPP drops.
func (c *govppClient) ensureLCPHostMAC(ctx context.Context, ifIndex uint32, linuxIfName string) error {
	phy, err := c.GetInterface(ctx, ifIndex)
	if err != nil || len(phy.MAC) != 6 {
		return nil
	}
	data, err := os.ReadFile(filepath.Join("/sys/class/net", linuxIfName, "address"))
	if err != nil {
		return nil
	}
	hostMAC, err := net.ParseMAC(strings.TrimSpace(string(data)))
	if err == nil && hostMAC.String() == phy.MAC.String() {
		return nil
	}
	ipPath, err := trustedCommandPath("ip")
	if err != nil {
		return fmt.Errorf("set %s MAC: %w", linuxIfName, err)
	}
	cmd := exec.CommandContext(ctx, ipPath, "link", "set", "dev", linuxIfName, "address", phy.MAC.String())
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("set %s MAC to %s: %s: %w", linuxIfName, phy.MAC, strings.TrimSpace(string(output)), err)
	}
	return nil
}

func trustedCommandPath(name string) (string, error) {
	for _, dir := range []string{"/usr/sbin", "/usr/bin", "/sbin", "/bin"} {
		path := filepath.Join(dir, name)
		if info, err := os.Stat(path); err == nil && !info.IsDir() {
			return path, nil
		}
	}
	return "", fmt.Errorf("%s not found in system paths", name)
}

// DeleteLCPInterface removes an LCP pair
func (c *govppClient) DeleteLCPInterface(ctx context.Context, ifIndex uint32) error {
	if c.ch == nil {
		return fmt.Errorf("not connected to VPP")
	}

	// Check for context cancellation
	select {
	case <-ctx.Done():
		return fmt.Errorf("operation cancelled: %w", ctx.Err())
	default:
	}

	// Use lcp_itf_pair_add_del_v2
	req := &lcp.LcpItfPairAddDelV2{
		IsAdd:     false,
		SwIfIndex: interface_types.InterfaceIndex(ifIndex),
		// Other fields not needed for delete
	}

	reply := &lcp.LcpItfPairAddDelV2Reply{}
	if err := c.ch.SendRequest(req).ReceiveReply(reply); err != nil {
		return fmt.Errorf("failed to delete LCP pair: %w", err)
	}

	if reply.Retval != 0 {
		return fmt.Errorf("LCP pair delete failed: retval=%d (VPP error code)", reply.Retval)
	}

	return nil
}

// GetLCPInterface retrieves LCP pair information by VPP interface index
func (c *govppClient) GetLCPInterface(ctx context.Context, ifIndex uint32) (*LCPInterface, error) {
	if c.ch == nil {
		return nil, fmt.Errorf("not connected to VPP")
	}

	// Get all LCP pairs and filter by ifIndex
	pairs, err := c.ListLCPInterfaces(ctx)
	if err != nil {
		return nil, err
	}

	for _, pair := range pairs {
		if pair.VPPSwIfIndex == ifIndex {
			return pair, nil
		}
	}

	return nil, fmt.Errorf("LCP pair not found for interface index %d", ifIndex)
}

// ListLCPInterfaces lists all LCP pairs
func (c *govppClient) ListLCPInterfaces(ctx context.Context) ([]*LCPInterface, error) {
	if c.conn == nil {
		return nil, fmt.Errorf("not connected to VPP")
	}

	// lcp_itf_pair_get is a cursor-based stream terminated by
	// lcp_itf_pair_get_reply rather than a dump terminated by control_ping, so
	// it must not be read through SendMultiRequest. Cursor 0 starts at the first
	// pair; VPP answers EAGAIN with the next cursor when it stops early.
	svc := lcp.NewServiceClient(c.conn)
	var interfaces []*LCPInterface
	cursor := uint32(0)
	for {
		stream, err := svc.LcpItfPairGet(ctx, &lcp.LcpItfPairGet{Cursor: cursor})
		if err != nil {
			return nil, fmt.Errorf("failed to request LCP pair details: %w", err)
		}
		page, reply, err := receiveLCPPairPage(ctx, stream)
		interfaces = append(interfaces, page...)
		if errors.Is(err, api.EAGAIN) && reply != nil {
			if reply.Cursor <= cursor || reply.Cursor == ^uint32(0) {
				return nil, fmt.Errorf("invalid LCP pair continuation cursor: %d after %d", reply.Cursor, cursor)
			}
			cursor = reply.Cursor
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("failed to receive LCP pair details: %w", err)
		}
		return interfaces, nil
	}
}

func receiveLCPPairPage(ctx context.Context, stream lcp.RPCService_LcpItfPairGetClient) ([]*LCPInterface, *lcp.LcpItfPairGetReply, error) {
	var interfaces []*LCPInterface
	for {
		// Check for context cancellation in loop
		select {
		case <-ctx.Done():
			_ = stream.Close()
			return interfaces, nil, fmt.Errorf("operation cancelled: %w", ctx.Err())
		default:
		}

		msg, reply, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return interfaces, reply, nil
		}
		if err != nil {
			return interfaces, reply, err
		}

		// Convert to LCPInterface
		hostIfType := "tap"
		if msg.HostIfType == lcp.LCP_API_ITF_HOST_TUN {
			hostIfType = "tun"
		}

		interfaces = append(interfaces, &LCPInterface{
			VPPSwIfIndex: uint32(msg.PhySwIfIndex),
			LinuxIfName:  msg.HostIfName,
			HostIfType:   hostIfType,
			Netns:        msg.Netns,
			// JunosName is populated by state manager, not VPP
		})
	}
}

// SetSecondaryMAC admits frames for a virtual router without changing
// the physical MAC used by the LCP pair.
func (c *govppClient) SetSecondaryMAC(ctx context.Context, index uint32, mac [6]byte, add bool) error {
	if c.conn == nil {
		return fmt.Errorf("not connected to VPP")
	}
	req := &vppif.SwInterfaceAddDelMacAddress{SwIfIndex: index, Addr: mac}
	if add {
		req.IsAdd = 1
	}
	_, err := vppif.NewServiceClient(c.conn).SwInterfaceAddDelMacAddress(ctx, req)
	return err
}

// VRRPPluginLoaded reports whether VPP's own VRRP plugin is loaded. It
// consumes IP protocol 112 and drops adverts for VRs it does not know, so FRR
// vrrpd on the LCP taps never sees its peers while the plugin is loaded.
func (c *govppClient) VRRPPluginLoaded(ctx context.Context) (bool, error) {
	if c.ch == nil {
		return false, fmt.Errorf("not connected to VPP")
	}
	return c.ch.CheckCompatiblity(&vrrp.VrrpVrDump{}) == nil, nil
}

// GetVersion retrieves VPP version information
func (c *govppClient) GetVersion(ctx context.Context) (string, error) {
	if c.ch == nil {
		return "", fmt.Errorf("not connected to VPP")
	}

	req := &vpe.ShowVersion{}
	reply := &vpe.ShowVersionReply{}

	if err := c.ch.SendRequest(req).ReceiveReply(reply); err != nil {
		return "", fmt.Errorf("failed to get VPP version: %w", err)
	}

	// Check return value
	if reply.Retval != 0 {
		return "", fmt.Errorf("VPP API returned error code: %d", reply.Retval)
	}

	// Check for empty version
	if reply.Version == "" {
		return "", fmt.Errorf("VPP returned empty version string")
	}

	// Format version string
	version := fmt.Sprintf("%s (build: %s)", reply.Version, reply.BuildDate)
	return version, nil
}

// Ensure govppClient implements Client interface
var _ Client = (*govppClient)(nil)
