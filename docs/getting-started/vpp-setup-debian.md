# VPP Setup Guide for Debian 12 (Bookworm) / Debian 13 (Trixie)

This guide covers VPP 26.10 installation and configuration for arca-router.

For LDP or L3VPN, check the [MPLS prerequisite](../operations/compatibility.md#mpls-prerequisite)
before selecting a VPP package. The version below needs a Linux netlink backport.

**Status**: VPP is **required**

---

## Prerequisites

- Debian 12 (Bookworm) or Debian 13 (Trixie) x86_64
- Root or sudo access
- Internet connection for package installation

---

## Installation

### 1. Add VPP Repository

VPP 26.10 is available from FD.io's `fdio/2610` packagecloud repository. FD.io
publishes `bookworm` packages only; Debian 13 uses the same `bookworm` packages.
Use `fdio/2610` rather than `fdio/release`: Debian 13's apt rejects the
`fdio/release` signing key.

```bash
# Install prerequisites
sudo apt-get update
sudo apt-get install -y curl gnupg

# Add FD.io 26.10 repository (bookworm suite on both Debian 12 and Debian 13)
curl -fsSL https://packagecloud.io/fdio/2610/gpgkey \
  | sudo gpg --dearmor -o /usr/share/keyrings/fdio_2610-archive-keyring.gpg
echo "deb [signed-by=/usr/share/keyrings/fdio_2610-archive-keyring.gpg] https://packagecloud.io/fdio/2610/debian/ bookworm main" \
  | sudo tee /etc/apt/sources.list.d/fdio_2610.list
sudo apt-get update
```

On Debian 12 you can use the packagecloud setup script instead
(`curl -s https://packagecloud.io/install/repositories/fdio/2610/script.deb.sh | sudo bash`).
On Debian 13 the script detects `trixie`, for which FD.io has no repository, so
add the `bookworm` source manually as shown above.

### 2. Install VPP Packages

```bash
# Show the available 26.10 builds
apt-cache policy vpp

# Install VPP core, plugins, and drivers (pin one 26.10 build)
VPP_VERSION=26.10.0-27~g69027bb09
sudo apt-get install -y \
    vpp=${VPP_VERSION} \
    vpp-plugin-core=${VPP_VERSION} \
    libvppinfra=${VPP_VERSION} \
    vpp-drivers=${VPP_VERSION}

# Verify installation (VPP starts automatically after installation)
sudo vppctl show version
# Expected output: vpp v26.10.0-27~g69027bb09 built by ...
```

The repository carries every 26.10 stable-branch build; pin one so
`apt-get upgrade` does not pick an unintended version.

**Required packages**:
- `vpp`: VPP core daemon
- `vpp-plugin-core`: Core plugins including `linux-cp` (LCP)
- `vpp-drivers`: Device drivers, including `iavf` for the `avf` interface driver

---

## Configuration

### 3. Configure VPP Startup

Edit `/etc/vpp/startup.conf`:

```bash
sudo vi /etc/vpp/startup.conf
```

**Required configuration for arca-router**:

```
unix {
  nodaemon
  log /var/log/vpp/vpp.log
  full-coredump
  cli-listen /run/vpp/cli.sock
  gid vpp
}

api-trace {
  on
}

## API socket configuration
## IMPORTANT: arca-router requires group 'vpp' for API socket access
api-segment {
  gid vpp
}

socksvr {
  default
}

## The linux-cp and linux-nl plugins are disabled by default in VPP 26.10.
## VPP's own VRRP plugin must be disabled so FRR vrrpd receives VRRP adverts.
plugins {
  plugin linux_cp_plugin.so { enable }
  plugin linux_nl_plugin.so { enable }
  plugin vrrp_plugin.so { disable }
}

## Linux Control Plane (LCP) plugin configuration
## REQUIRED: LCP creates TAP interfaces for FRR integration
linux-cp {
  lcp-sync
  lcp-auto-subint
}

cpu {
  main-core 1
  corelist-workers 2-3
}

## DPDK configuration (optional - for physical NICs)
# dpdk {
#   dev 0000:00:08.0
#   dev 0000:00:09.0
# }
```

**Key settings**:
- `unix { gid vpp }` and `api-segment { gid vpp }`: Allow the `arca-router` user (member of `vpp` group) to access the API socket
- `plugins { ... }`: Enables the `linux_cp` and `linux_nl` plugins, which VPP 26.10 ships disabled, and disables `vrrp_plugin.so`
- `linux-cp { lcp-sync lcp-auto-subint }`: Enables LCP plugin for Linux kernel integration

VPP's `vrrp_plugin.so` consumes VRRP adverts (IP protocol 112) and drops those
for virtual routers it does not know, so FRR `vrrpd` on the LCP taps never hears
its peers. The `arca-router` package post-install script adds
`plugin vrrp_plugin.so { disable }` to the `plugins` section of
`/etc/vpp/startup.conf` (or appends a `plugins` section) unless the file
already configures `vrrp_plugin.so`. Restart VPP after installing the package
so the change takes effect:

```bash
sudo systemctl restart vpp
```

The packaged `startup.conf` logs to `/var/log/vpp/vpp.log`, but the package
does not create that directory. Create it before restarting VPP:

```bash
sudo mkdir -p /var/log/vpp
```

#### Netlink buffer sizing

For bulk route changes, start by testing an **8 MiB request**
with a kernel ceiling of at least **8 MiB**. Linux caps `SO_RCVBUF` at
`net.core.rmem_max` before doubling it for accounting. The target effective
size is therefore **16 MiB**. The ceiling is host-wide; raising it alone
does not resize VPP's socket.

1. The Debian package adds `50-arca-netlink.conf` to `vpp.service.d`.
   From v1.0.1, before each VPP start the package raises `net.core.rmem_max`
   to 8388608 if lower (4194304 in v1.0.0).
   This affects the entire host. It preserves higher values and does not
   change `rmem_default`. Failure is logged and does not block startup.
   Check `systemctl cat vpp` and `sysctl net.core.rmem_max`. Outside systemd,
   apply the floor before VPP starts using your host's sysctl configuration.
2. The tested VPP build requests enough space by default. If using an
   explicit `linux-nl` block, check `nl-rx-buffer-size` is at least 8388608.
   Installation does not restart VPP. Schedule downtime before restarting.
3. Use `sudo ss -a -f netlink -p -m` to inspect the VPP route socket's
   `rb` value (target 16777216). Recheck after socket replacement.
   Local `arca check upgrade` checks only the kernel ceiling; TCP skips it.

To opt out, mask the drop-in with a symlink to `/dev/null` at
`/etc/systemd/system/vpp.service.d/50-arca-netlink.conf` and run
`systemctl daemon-reload`. Masking or removing the package does not lower
the running kernel limit. Restore the previous limit using your host policy.

See the [Debian comparison](../operations/readiness.md#debian-12-forwarding-during-route-changes).
Repeat the [route-scale test](../development/scale-and-recovery-labs.md#test-static-route-scale)
with dynamic ARP and check Netlink drops and continuous forwarding separately.

### 4. VPP Group Access

The VPP package creates the `vpp` group. The `arca-router` package creates the
`arca-router` user, adds it to the `vpp` group, and the packaged systemd unit
sets `SupplementaryGroups=vpp frrvty frr`. Install VPP before the
`arca-router` package so the group exists.

```bash
# Verify after installing the arca-router package
groups arca-router
# Expected: arca-router : arca-router vpp frrvty frr
```

### 5. Start VPP Service

```bash
# Enable VPP to start on boot
sudo systemctl enable vpp

# Start VPP
sudo systemctl start vpp

# Check status
sudo systemctl status vpp
```

### 6. Verify VPP is Running

```bash
# Check API socket exists and has correct permissions
ls -l /run/vpp/api.sock
# Expected: srwxrwx--- 1 root vpp 0 ... /run/vpp/api.sock

# Test VPP CLI
sudo vppctl show version
# Expected: vpp v26.10.0-27~g69027bb09 ...

# Verify LCP plugins are loaded
sudo vppctl show plugins | grep -E 'linux_(cp|nl)'
# Expected: linux_cp_plugin.so and linux_nl_plugin.so

# Verify the VRRP plugin is not loaded
sudo vppctl show plugins | grep vrrp
# Expected: no output
```

### 7. Interface Drivers

arca-routerd creates VPP interfaces from `/etc/arca-router/hardware.yaml`.
Supported drivers are `avf`, `rdma`, and `af_packet`:

- `avf`: Intel Adaptive Virtual Function (SR-IOV VF), bound to `vfio-pci`.
  VPP 26.10 drives it with the `iavf` driver from the `vpp-drivers` package
- `rdma`: Mellanox/NVIDIA ConnectX via RDMA
- `af_packet`: Attaches VPP to the kernel netdev of the NIC at the given PCI
  address. Useful for virtio NICs in VMs and lab hosts.

For `af_packet`, arca-routerd sets the VPP L3 MTU to the host netdev MTU, uses
a stable MAC address `02:fe:<last 4 bytes of the host MAC>` for the VPP
interface and its LCP tap, and disables ARP and IPv6 address generation on the
host netdev. The host netdev must be dedicated to VPP; do not use the
management NIC.

```yaml
interfaces:
  - name: "ge-0/0/1"
    pci: "0000:00:07.0"
    driver: "af_packet"
    description: "Lab link (virtio)"
```

### Restart Recovery

At startup arca-routerd re-applies the persisted configuration to VPP and FRR,
so interfaces, addresses, LCP pairs, and routes are restored after a VPP
restart or host reboot. The packaged unit declares `Requires=vpp.service`, so
`sudo systemctl restart vpp` also restarts `arca-routerd`. If VPP restarts
any other way, restart `arca-routerd` with
`sudo systemctl restart arca-routerd`.

### Debian 13 Notes

- The VPP package installs `/etc/sysctl.d/80-vpp.conf`, which sets
  `vm.max_map_count = 3096`. This lowers Debian 13's default of `1048576`.
  If other workloads on the host need the larger value, override it in a
  later-sorting file such as `/etc/sysctl.d/90-max-map-count.conf`.

---

## Troubleshooting

### VPP Service Fails to Start

**Check VPP logs**:
```bash
sudo journalctl -u vpp -n 50
sudo tail -f /var/log/vpp/vpp.log
```

**Common issues**:
- **DPDK initialization failure**: Comment out `dpdk` section if no physical NICs
- **Hugepage allocation**: check `grep -E 'MemAvailable|HugePages|Hugepagesize' /proc/meminfo`
  against the buffer configuration and driver requirements. The VPP
  `26.10.0-27~g69027bb09` DEB requests 1,024 hugepages in
  `/etc/sysctl.d/80-vpp.conf`. At 2 MiB per page this can leave too little
  RAM for APT and other services on small VMs. The [disposable AF_PACKET
  lab](../operations/maintenance.md) uses 4 KiB buffers instead.

### API Socket Permission Denied

**Symptom**: `arca-routerd` fails with "permission denied" on `/run/vpp/api.sock`

**Solution**:
```bash
# Check socket group
ls -l /run/vpp/api.sock

# If group is not 'vpp', update /etc/vpp/startup.conf:
#   api-segment { gid vpp }
sudo systemctl restart vpp
```

### LCP Plugin Not Loaded

**Symptom**: `vppctl show plugins | grep linux_cp` returns nothing

**Solution**:
```bash
# Verify vpp-plugin-core is installed
dpkg -l | grep vpp-plugin-core

# If not installed:
sudo apt-get install vpp-plugin-core=${VPP_VERSION}

# Make sure /etc/vpp/startup.conf enables linux_cp_plugin.so and
# linux_nl_plugin.so in the plugins section, then restart VPP
sudo systemctl restart vpp
```

---

## Next Steps

After VPP is running:

1. **Install FRR**: See [docs/frr-setup-debian.md](frr-setup-debian.md)
2. [Install the arca-router DEB](install.md)
3. [Configure the ports and test forwarding](quick-start.md)

---

## References

- [VPP Official Documentation](https://fd.io/docs/vpp/)
- [VPP Linux Control Plane (LCP) Plugin](https://fd.io/docs/vpp/latest/d0/d05/linux_cp_doc.html)
- [FD.io Package Repository](https://packagecloud.io/fdio)
