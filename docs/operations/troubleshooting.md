# Troubleshoot by symptom

English | [日本語](troubleshooting.ja.md)

## The CLI cannot connect

```bash
systemctl is-active vpp frr arca-routerd
sudo journalctl -b -u arca-routerd -n 50 --no-pager
sudo vppctl show version
id -nG
ls -l /run/arca-router/routerd.sock
```

Check dependencies before restarting. For a version rejection, install the matching VPP 26.10 series. For permission errors on the CLI socket, check `arca-router` membership in this login session. For VPP access, check the service’s `vpp` group and VPP API socket settings.

## A port is missing or loses its address

```bash
arca show interfaces
sudo vppctl show interface
arca show lcp
sudo vppctl show lcp
ip -br addr
```

If missing in VPP, match PCI addresses against `hardware.yaml`. For `avf`, check `vfio-pci` and the `iavf` driver package. If only the Linux side is missing, check `linux_cp_plugin.so` and `linux_nl_plugin.so`. For disappearing addresses on EL10 check [NetworkManager exclusions](../setup-rhel10.md).

## FRR has a route but packets do not pass

Trace the same destination and next hop through the default routing table, for example `203.0.113.1`:

```bash
sudo vtysh -c 'show ip route 203.0.113.1'
ip route get 203.0.113.1
sudo vppctl show ip fib 203.0.113.1
sudo vppctl show ip neighbors
```

If Linux selected a different route, check FRR best-path selection and VRF. If only VPP differs, check LCP and Netlink. If all agree, check next-hop resolution, return routing and host filtering. For BGP, distinguish [session state from accepted routes](../configuration/bgp.md).

## Changes are missing or rejected

Check `arca show configuration` against the candidate diff. A saved running configuration takes precedence over the bootstrap file. If `commit check` passes but apply fails, inspect the daemon log for the failing backend. For FRR, check `frr-reload.py`, enabled daemons and write access to `/etc/frr`. [Restore a known configuration](maintenance.md) only after reviewing the diff.
