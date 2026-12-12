# FRR Setup Guide for Debian 12 (Bookworm) / Debian 13 (Trixie)

This guide covers FRR 8.0+ installation and configuration for arca-router.

**Status**: FRR is **required** for dynamic routing and VRRP-based HA.

---

## Prerequisites

- Debian 12 (Bookworm) or Debian 13 (Trixie) x86_64
- VPP 24.10 already installed and running (see [vpp-setup-debian.md](vpp-setup-debian.md))
- Root or sudo access

> **Debian 12 / 13**: Debian 12 ships FRR 8.4 (no mgmtd) and Debian 13 ships
> FRR 10.3. arca-routerd detects the FRR version at startup and uses the file
> backend instead of the transactional backend on both, so complete
> [File Backend Setup for Debian FRR](#file-backend-setup-for-debian-frr) after
> the common steps below.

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
# Expected: FRRouting 8.x.x ...
```

**Installed components**:
- `frr`: Main FRR package (all daemons)
- `frr-pythontools`: Includes `frr-reload.py` for the optional `--frr-apply-mode=file` recovery backend

---

## Configuration

### 2. Enable Required Daemons

Edit `/etc/frr/daemons`:

```bash
sudo vi /etc/frr/daemons
```

**Enable the following daemons** (FRR 8.4 on Debian 12 has no `mgmtd`; omit that line there):

```bash
# /etc/frr/daemons - REQUIRED for arca-router v0.7+

bgpd=yes
ospfd=yes
ospf6d=yes
zebra=yes
staticd=yes
mgmtd=yes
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

# Integrated config file (used by FRR and the optional file backend)
vtysh_enable=yes
zebra_options="  -A 127.0.0.1 -s 90000000"
bgpd_options="   -A 127.0.0.1"
ospfd_options="  -A 127.0.0.1"
staticd_options=""
```

On FRR 9.0+ (including Debian 13's FRR 10.3), `zebra`, `staticd`, and `mgmtd`
are always started and have no entry in `/etc/frr/daemons`; enable the other
daemons listed above.

**Key daemons for arca-router**:
- `zebra`: Routing information base (RIB) manager
- `bgpd`: BGP routing protocol
- `ospfd`: OSPF routing protocol
- `staticd`: Static route management
- `mgmtd`: Transactional management datastore used by arca-router v0.5+
- `vrrpd`: VRRP daemon used for appliance-style control-plane HA
- `bfdd`: BFD peer monitoring daemon used for fast-failure detection

### 3. Configure FRR Apply Access

By default, `arca-router` applies FRR changes through the FRR management candidate datastore via `vtysh`. This requires `mgmtd=yes`, the standard `vrrpd=yes` HA daemon, `bfdd=yes` for BFD workflows, and `frrvty` group access. The transactional backend covers VRRP, explicit BFD sessions/profiles, static route BFD monitoring, profile-less BGP BFD, and profile-less OSPF BFD. arca-routerd automatically falls back to the file backend for OSPFv3 and BGP/OSPF BFD profile bindings until FRR exposes those management YANG paths.

When VRRP is configured, arca-routerd also prepares arca-owned Linux macvlan interfaces on the LCP interface before applying FRR. It stores prepared interface names in `/var/lib/arca-router/vrrp-interfaces.json` so cleanup survives daemon restarts. The packaged systemd unit grants `CAP_NET_ADMIN`, which is required for this macvlan and virtual-address reconciliation.

arca-routerd polls FRR VRRP operational state with `vtysh -c "show vrrp json"` for HA convergence status, and BFD operational state with `show bfd peers json` plus per-peer counter reads. The `arca-router` service user must retain `frrvty` group access so these read-only commands work in addition to transactional configuration applies.

If you plan to use the recovery backend `--frr-apply-mode=file`, or OSPFv3 / BFD profile bindings that require the automatic file fallback, also allow the `frr` group to write `/etc/frr/frr.conf`:

```bash
# Optional: only required for --frr-apply-mode=file or automatic file fallback features
sudo chown root:frr /etc/frr/frr.conf
sudo chmod 0660 /etc/frr/frr.conf

# Verify permissions
ls -l /etc/frr/frr.conf
# Expected: -rw-rw---- 1 root frr ... /etc/frr/frr.conf
```

### 4. Add arca-router User to FRR Groups

**Note**: The `arca-router` user will be created automatically when you install the `arca-router` package. Complete this step after installing the `arca-router` package.

```bash
# Required for transactional apply through vtysh
sudo usermod -aG frrvty arca-router

# Optional: only required for --frr-apply-mode=file or automatic file fallback features
sudo usermod -aG frr arca-router

# Verify group membership
groups arca-router
# Expected: arca-router : arca-router vpp frrvty (and frr if file backend or fallback is enabled)
```

### 5. Start FRR Service

```bash
# Enable FRR to start on boot
sudo systemctl enable frr

# Start FRR
sudo systemctl start frr

# Check status
sudo systemctl status frr
```

### 6. Verify FRR is Running

```bash
# Check FRR service status
sudo systemctl status frr

# Verify daemons are running
ps aux | grep -E 'zebra|bgpd|ospfd|ospf6d|staticd|mgmtd|vrrpd|bfdd'

# Test FRR CLI (vtysh)
sudo vtysh -c 'show version'
# Expected: FRRouting 8.x.x ...

# Check running configuration
sudo vtysh -c 'show running-config'
```

---

## File Backend Setup for Debian FRR

The transactional backend needs FRR 9.x. FRR 8.x (Debian 12) has no mgmtd, and
FRR 10's mgmtd does not accept the protocol YANG paths that the transactional
backend generates (bgpd, ospfd, bfdd, and vrrpd are not mgmtd clients). On
those releases arca-routerd logs a warning and applies configuration through
the file backend even when `--frr-apply-mode=transactional` (the default) is
set:

```
WARN FRR release does not support the transactional apply backend; using the file backend frr_version=8.4
```

Debian's `frr` package keeps `/etc/frr` closed to other users (`0750 frr:frr`
on Debian 12; `0700 frr:frr` through `dpkg-statoverride` on Debian 13), so the
file backend also needs directory access:

```bash
# Let members of the frr group traverse and replace files in /etc/frr
sudo dpkg-statoverride --update --add --force-statoverride-add frr frr 0770 /etc/frr
# Allow the frr group to update frr.conf
sudo chown frr:frr /etc/frr/frr.conf
sudo chmod 0660 /etc/frr/frr.conf

# Add arca-router to the frr group (after installing the arca-router package)
sudo usermod -aG frr arca-router

# Grant the service the frr group and /etc/frr writes through a local drop-in
sudo mkdir -p /etc/systemd/system/arca-routerd.service.d
sudo tee /etc/systemd/system/arca-routerd.service.d/frr-file-backend.conf <<'EOF'
[Service]
SupplementaryGroups=frr
ReadWritePaths=/etc/frr
EOF
sudo systemctl daemon-reload
sudo systemctl restart arca-routerd
```

Without the `frr` group, `vtysh` run by `arca-router` also prints
`Can't open configuration file /etc/frr/vtysh.conf due to 'Permission denied'`
and a `vtysh_pam` account warning. These warnings do not stop the command;
arca-routerd ignores them when classifying FRR errors.

---

## Configuration Management

### FRR Apply Backend

`arca-router` generates an FRR view from the router model, then applies it through the selected backend.

**Configuration apply methods**:

1. **Method A: transactional management** (default)
   - Enabled with `--frr-apply-mode=transactional`
   - Uses FRR management commands through `vtysh`
   - Runs candidate `commit check`, `commit apply`, then `write memory`
   - Requires `mgmtd=yes` and `frrvty` group access
   - Automatically falls back to the file backend for OSPFv3 and BGP/OSPF BFD profile bindings

2. **Method B: file backend** (recovery)
   - Enabled with `--frr-apply-mode=file`
   - Writes `/etc/frr/frr.conf`
   - Uses `/usr/lib/frr/frr-reload.py --reload`, then falls back to `vtysh -f /etc/frr/frr.conf`
   - Required directly, or through automatic fallback, for OSPFv3 until FRR exposes core `ospf6d` management YANG paths
   - Packaged systemd units do not grant `/etc/frr` write access by default; add a local drop-in with the `frr` group and `ReadWritePaths=/etc/frr` before using this backend.

**Validation**:
- Transactional apply validates with FRR management `commit check`
- File backend validates with `vtysh --dryrun --inputfile` before applying
- Invalid configurations are rejected with detailed error messages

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
- **Configuration syntax error**: Check the arca-routerd log for the failing backend command. For `--frr-apply-mode=file` or automatic file fallback, run `sudo vtysh --dryrun --inputfile /etc/frr/frr.conf` to validate the generated file.

### Permission Denied on /etc/frr/frr.conf (file backend or fallback only)

**Symptom**: `arca-routerd --frr-apply-mode=file` or an OSPFv3 / BFD profile binding commit fails with "permission denied" writing to `/etc/frr/frr.conf`

**Solution**:
```bash
# Check file permissions
ls -l /etc/frr/frr.conf

# Fix ownership and permissions
sudo chown root:frr /etc/frr/frr.conf
sudo chmod 0660 /etc/frr/frr.conf

# Verify arca-router is in frr group for the file backend
groups arca-router | grep frr

# If not, add to group
sudo usermod -aG frr arca-router
```

### BGP/OSPF Routes Not Appearing

**Check FRR routing table**:
```bash
sudo vtysh -c 'show ip route'
sudo vtysh -c 'show bgp summary'
sudo vtysh -c 'show ip ospf neighbor'
```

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
