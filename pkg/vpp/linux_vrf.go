package vpp

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Routing instances need a Linux VRF device with the same table ID as the VPP
// FIB table: FRR maps a VRF to the kernel device of that name, and the
// linux-nl plugin installs routes from kernel table N into VPP table N. The LCP
// taps of the instance's interfaces are enslaved to that device.

// EnsureLinuxVRF creates or updates the Linux VRF device for a routing
// instance and brings it up.
func (c *govppClient) EnsureLinuxVRF(ctx context.Context, name string, tableID uint32) error {
	_, err := c.EnsureLinuxVRFTracked(ctx, name, tableID)
	return err
}

// EnsureLinuxVRFTracked reports creation under a previously unused name,
// including when bringing the new device up fails.
func (c *govppClient) EnsureLinuxVRFTracked(ctx context.Context, name string, tableID uint32) (bool, error) {
	currentTable, exists, err := linuxVRFTable(ctx, name)
	if err != nil {
		return false, err
	}
	unused := !exists
	if exists && currentTable != tableID {
		if _, err := runIPCommand(ctx, "link", "delete", "dev", name); err != nil {
			return false, fmt.Errorf("replace Linux VRF %s (table %d -> %d): %w", name, currentTable, tableID, err)
		}
		exists = false
	}
	if !exists {
		if _, err := runIPCommand(ctx, "link", "add", name, "type", "vrf", "table", fmt.Sprint(tableID)); err != nil {
			return false, fmt.Errorf("create Linux VRF %s: %w", name, err)
		}
	}
	if _, err := runIPCommand(ctx, "link", "set", "dev", name, "up"); err != nil {
		return unused, fmt.Errorf("bring up Linux VRF %s: %w", name, err)
	}
	return unused, nil
}

// SetLinuxVRFMaster moves a Linux interface into the VRF device vrfName, or
// back to the default VRF when vrfName is empty.
func (c *govppClient) SetLinuxVRFMaster(ctx context.Context, linuxIfName, vrfName string) error {
	args := []string{"link", "set", "dev", linuxIfName, "nomaster"}
	if vrfName != "" {
		args = []string{"link", "set", "dev", linuxIfName, "master", vrfName}
	}
	if _, err := runIPCommand(ctx, args...); err != nil {
		return fmt.Errorf("set %s VRF to %q: %w", linuxIfName, vrfName, err)
	}
	return nil
}

// DeleteLinuxVRF removes the Linux VRF device of a routing instance.
func (c *govppClient) DeleteLinuxVRF(ctx context.Context, name string) error {
	if _, err := os.Stat(filepath.Join("/sys/class/net", name)); os.IsNotExist(err) {
		return nil
	}
	if _, err := runIPCommand(ctx, "link", "delete", "dev", name); err != nil {
		return fmt.Errorf("delete Linux VRF %s: %w", name, err)
	}
	return nil
}

func linuxVRFTable(ctx context.Context, name string) (uint32, bool, error) {
	if _, err := os.Stat(filepath.Join("/sys/class/net", name)); os.IsNotExist(err) {
		return 0, false, nil
	}
	output, err := runIPCommand(ctx, "-d", "-j", "link", "show", "dev", name)
	if err != nil {
		return 0, false, fmt.Errorf("inspect Linux interface %s: %w", name, err)
	}
	var links []struct {
		LinkInfo struct {
			InfoKind string `json:"info_kind"`
			InfoData struct {
				Table uint32 `json:"table"`
			} `json:"info_data"`
		} `json:"linkinfo"`
	}
	if err := json.Unmarshal(output, &links); err != nil || len(links) == 0 {
		return 0, false, fmt.Errorf("parse Linux interface %s: %v", name, err)
	}
	if links[0].LinkInfo.InfoKind != "vrf" {
		return 0, false, fmt.Errorf("interface %s exists in Linux and is not a VRF device", name)
	}
	return links[0].LinkInfo.InfoData.Table, true, nil
}

func runIPCommand(ctx context.Context, args ...string) ([]byte, error) {
	ipPath, err := trustedCommandPath("ip")
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, ipPath, args...)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return output, fmt.Errorf("ip %s: %s: %w", strings.Join(args, " "), strings.TrimSpace(string(output)), err)
	}
	return output, nil
}
