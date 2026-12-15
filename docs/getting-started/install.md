# Install on Debian

English | [日本語](install.ja.md)

Use a fresh x86_64 lab host with systemd, at least 4 GB RAM and two dedicated NICs in addition to management. For an existing router, start with [backup and upgrade](../operations/maintenance.md).

Download the matching package from [Releases](https://github.com/akam1o/arca-router/releases) into an empty directory. Run the package commands there.

## Debian 12 / 13

1. Follow [VPP installation and startup.conf](../vpp-setup-debian.md) through service verification. Use the `fdio/2610` bookworm repository on both releases. Debian 13 rejects the `fdio/release` key.
2. Follow [FRR setup](../frr-setup-debian.md): install `frr` and `frr-pythontools`, enable `bgpd`, `ospfd`, `ospf6d`, `vrrpd` and `bfdd` in `/etc/frr/daemons`, then restart FRR.
3. Install the DEB and restart VPP to pick up the package change disabling VPP’s VRRP plugin for FRR.

```bash
sudo apt-get install -y ./arca-router_*.deb
sudo systemctl restart vpp
```

Before restarting VPP for large route batches, review [Netlink buffer sizing](../vpp-setup-debian.md#netlink-buffer-sizing). Debian 12 lost traffic during 10,000-route changes.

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
