# FRR Setup Guide for Debian 12 (Bookworm) / Debian 13 (Trixie)

This guide covers FRR 8.4+ installation and configuration for arca-router.

**Status**: FRR is **required** for dynamic routing and VRRP-based HA.

---

## Prerequisites

- Debian 12 (Bookworm) or Debian 13 (Trixie) x86_64
- VPP 24.10 already installed and running (see [vpp-setup-debian.md](vpp-setup-debian.md))
- Root or sudo access

arca-router has been lab-verified with the distribution FRR packages: FRR 8.4.4
on Debian 12 and FRR 10.3 on Debian 13. FRR 8.4 or later is required.

---

## Installation

### 1. Install FRR from Debian Repository

```bash
# Update package list
sudo apt-get update

# Install FRR
sudo apt-get install -y frr frr-pythontools

# Verify installation
vtysh --version
# Expected: FRRouting 8.4.x (Debian 12) or 10.3 (Debian 13)
```

**Installed components**:
- `frr`: Main FRR package (all daemons)
- `frr-pythontools`: Includes `frr-reload.py`, which arca-routerd uses to apply configuration. The `arca-router` package depends on it.

---

## Configuration

### 2. Enable Required Daemons

Edit `/etc/frr/daemons`:

```bash
sudo vi /etc/frr/daemons
```

**Enable the following daemons**:

```bash
# /etc/frr/daemons - REQUIRED for arca-router

bgpd=yes
ospfd=yes
ospf6d=yes
vrrpd=yes
bfdd=yes

# Optional daemons (set to 'no' if not needed)
ripd=no
ripngd=no
isisd=no
pimd=no
ldpd=no
nhrpd=no
eigrpd=no
babeld=no
sharpd=no
pbrd=no
fabricd=no
pathd=no

# Integrated config file (/etc/frr/frr.conf, written by arca-routerd)
vtysh_enable=yes
zebra_options="  -A 127.0.0.1 -s 90000000"
bgpd_options="   -A 127.0.0.1"
ospfd_options="  -A 127.0.0.1"
staticd_options=""
```

`zebra` and `staticd` always run. On FRR 8.4 (Debian 12) the file may still
contain `zebra=yes` and `staticd=yes` lines; leave them enabled. On FRR 9.0+
(Debian 13's FRR 10.3) `zebra`, `staticd`, and `mgmtd` are always started and
have no entry in `/etc/frr/daemons`. arca-router does not use `mgmtd` and does
not require it to be enabled.

**Key daemons for arca-router**:
- `zebra`: Routing information base (RIB) manager
- `staticd`: Static route management
- `bgpd`: BGP routing protocol
- `ospfd`: OSPFv2 routing protocol
- `ospf6d`: OSPFv3 routing protocol
- `vrrpd`: VRRP daemon used for appliance-style control-plane HA
- `bfdd`: BFD peer monitoring daemon used for fast-failure detection

### 3. FRR Permissions (Configured by the Package)

The `arca-router` package configures FRR access automatically; no manual
group changes or systemd drop-ins are needed:

- The packaged systemd unit runs `arca-routerd` with
  `SupplementaryGroups=vpp frrvty frr` and adds `/etc/frr` to `ReadWritePaths`.
- The post-install script adds the `arca-router` user to the `vpp`, `frrvty`,
  and `frr` groups.
- Debian's `frr` package keeps `/etc/frr` closed to other users (`0750` on
  Debian 12, `0700` through `dpkg-statoverride` on Debian 13). The post-install
  script runs
  `dpkg-statoverride --update --add --force-statoverride-add frr frr 0770 /etc/frr`
  and sets `/etc/frr/frr.conf` to group `frr`, mode `0660`.

Install FRR before the `arca-router` package so these groups and paths exist.
If FRR was installed afterwards, reinstall the package
(`sudo apt-get install --reinstall ./arca-router_*.deb`) to rerun the
post-install script.

When VRRP is configured, arca-routerd also prepares arca-owned Linux macvlan interfaces on the LCP interface before applying FRR. It stores prepared interface names in `/var/lib/arca-router/vrrp-interfaces.json` so cleanup survives daemon restarts. The packaged systemd unit grants `CAP_NET_ADMIN`, which is required for this macvlan and virtual-address reconciliation. VRRP also requires VPP's own `vrrp_plugin.so` to be disabled; see [vpp-setup-debian.md](vpp-setup-debian.md).

arca-routerd polls FRR VRRP operational state with `vtysh -c "show vrrp json"` for HA convergence status, and BFD operational state with `show bfd peers json` plus per-peer counter reads.

### 4. Start FRR Service

```bash
# Enable FRR to start on boot
sudo systemctl enable frr

# Start FRR (restart if it was already running when /etc/frr/daemons changed)
sudo systemctl restart frr

# Check status
sudo systemctl status frr
```

### 5. Verify FRR is Running

```bash
# Check FRR service status
sudo systemctl status frr

# Verify daemons are running
ps aux | grep -E 'zebra|bgpd|ospfd|ospf6d|staticd|vrrpd|bfdd'

# Test FRR CLI (vtysh)
sudo vtysh -c 'show version'

# Verify frr-reload.py is installed
ls -l /usr/lib/frr/frr-reload.py

# Check running configuration
sudo vtysh -c 'show running-config'
```

After installing the `arca-router` package, verify the service user's groups:

```bash
groups arca-router
# Expected: arca-router : arca-router vpp frrvty frr
```

---

## Configuration Management

### FRR Apply

`arca-router` generates an FRR configuration from the router model on every
commit and at daemon startup:

1. Validates the generated configuration with `vtysh --dryrun --inputfile`.
2. Writes it to `/etc/frr/frr.conf`.
3. Applies it with `frr-reload.py --stdout --rundir <tmp> --reload`, which
   computes the difference against the running FRR configuration.
4. Falls back to `vtysh -f /etc/frr/frr.conf` only if `frr-reload.py` is not
   installed.

After BGP or policy changes, arca-routerd soft-refreshes the BGP peers.
Invalid configurations are rejected with detailed error messages.

Do not edit `/etc/frr/frr.conf` by hand; arca-routerd overwrites it on the next
commit or restart.

The `--frr-apply-mode` flag is deprecated. `file` is accepted for
compatibility; `transactional` is rejected because the FRR management
(mgmtd) backend was removed. FRR mgmtd in every release up to 10.3 manages only
staticd, zebra, and RIP, so it cannot apply BGP, OSPF, BFD, or VRRP.

### Routing Instances (VRF)

For each routing instance, arca-routerd creates a Linux VRF device named after
the instance (using the VPP table ID derived from the route-distinguisher) and
enslaves the instance's LCP taps to it. FRR learns the VRF from the kernel. The
VRF device is removed when the routing instance is deleted.

---

## Troubleshooting

### FRR Service Fails to Start

**Check FRR logs**:
```bash
sudo journalctl -u frr -n 50
sudo tail -f /var/log/frr/frr.log
```

**Common issues**:
- **Daemon not enabled**: Check `/etc/frr/daemons` and ensure required daemons are set to `yes`
- **Configuration syntax error**: Check the arca-routerd log for the failing command, and run `sudo vtysh --dryrun --inputfile /etc/frr/frr.conf` to validate the generated file.

### Permission Denied on /etc/frr

**Symptom**: an arca-routerd commit fails with "permission denied" writing to `/etc/frr/frr.conf`

**Solution**: Verify the settings that the package post-install script applies:

```bash
# Directory must be 0770 frr:frr
ls -ld /etc/frr
dpkg-statoverride --list /etc/frr

# frr.conf must be group frr, mode 0660
ls -l /etc/frr/frr.conf

# arca-router must be in the frr and frrvty groups
groups arca-router
```

If FRR was installed after `arca-router`, reinstall the `arca-router` package
and restart the service.

`vtysh` may print `Can't open configuration file /etc/frr/vtysh.conf due to
'Permission denied'` or a `vtysh_pam` account warning when run as
`arca-router`. These warnings do not stop the command; arca-routerd ignores
them when classifying FRR errors.

### BGP/OSPF Routes Not Appearing

**Check FRR routing table**:
```bash
sudo vtysh -c 'show ip route'
sudo vtysh -c 'show bgp summary'
sudo vtysh -c 'show ip ospf neighbor'
```

arca-router generates `no bgp ebgp-requires-policy`, so eBGP routes are
accepted without an import policy (Junos semantics).

**Check LCP status** (VPP interfaces visible in Linux):
```bash
# List LCP interfaces
sudo vppctl show lcp

# Check Linux kernel routing table
ip route show
```

**Verify route synchronization**:
- FRR → Kernel: `ip route show`
- Kernel → VPP: `sudo vppctl show ip fib`

### VRRP Peers Do Not See Each Other

Both routers stay in Master state when VPP's `vrrp_plugin.so` is loaded,
because it drops VRRP adverts before FRR `vrrpd` sees them. Check that
`/etc/vpp/startup.conf` contains `plugin vrrp_plugin.so { disable }` and that
VPP was restarted afterwards (see [vpp-setup-debian.md](vpp-setup-debian.md)).

---

## Next Steps

After FRR is running:

1. **Start arca-router**: `sudo systemctl start arca-routerd`
2. **Check arca-router status**: `sudo systemctl status arca-routerd`
3. **View running configuration**: `arca show configuration`
4. **View FRR routing state**: `sudo vtysh -c 'show ip route'`

---

## References

- [FRRouting Official Documentation](https://docs.frrouting.org/)
- [FRR Configuration Guide](https://docs.frrouting.org/en/latest/setup.html)
- [FRR Debian Installation](https://deb.frrouting.org/)
