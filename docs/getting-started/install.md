# Install on Debian or EL10

English | [日本語](install.ja.md)

Use a fresh x86_64 lab host with systemd, at least 4 GB RAM and two dedicated NICs in addition to management. For an existing router, start with [backup and upgrade](../operations/maintenance.md).

Download the matching v0.12.x package from [Releases](https://github.com/akam1o/arca-router/releases) into an empty directory. Run the package commands there.

## Debian 12 / 13

1. Follow [VPP installation and startup.conf](../vpp-setup-debian.md) through service verification. Use the `fdio/2610` bookworm repository on both releases. Debian 13 rejects the `fdio/release` key.
2. Follow [FRR setup](../frr-setup-debian.md): install `frr` and `frr-pythontools`, enable `bgpd`, `ospfd`, `ospf6d`, `vrrpd` and `bfdd` in `/etc/frr/daemons`, then restart FRR.
3. Install the DEB and restart VPP to pick up the package change disabling VPP’s VRRP plugin for FRR.

```bash
sudo apt-get install -y ./arca-router_*.deb
sudo systemctl restart vpp
```

## AlmaLinux 10 / Rocky Linux 10 / RHEL 10

Follow [EL10 setup](../setup-rhel10.md) steps 1–5 through RPM installation and VPP restart. Build VPP 26.10 with the EL10 patch, install FRR from AppStream (includes `frr-reload.py`), and mark the dataplane ports unmanaged in NetworkManager. Check the SELinux modules before starting the daemon.

## Check both services

```bash
systemctl is-active vpp frr
sudo vppctl show version
sudo vppctl show plugins | grep -E 'linux_(cp|nl)'
sudo vtysh -c 'show version'
/usr/sbin/arca-routerd --version
arca --version
sudo usermod -aG arca-router "$USER"
```

Expect two `active` lines, VPP 26.10, both Linux plugins and FRR 8.4+. Log in again to activate CLI group membership. Continue to the [two-port lab](quick-start.md).
