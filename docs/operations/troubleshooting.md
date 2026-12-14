# Troubleshoot by symptom

English | [日本語](troubleshooting.ja.md)

## The CLI cannot connect

`arca version` and `arca help` work while the daemon is stopped. For older
CLIs, use `arca --version` and `arca --help`. The version identifies the
local CLI; use `arca-routerd --version` on the router to check its binary.

```bash
systemctl is-active vpp frr arca-routerd
sudo journalctl -b -u arca-routerd -n 50 --no-pager
sudo vppctl show version
id -nG
ls -l /run/arca-router/routerd.sock
```

Check dependencies before restarting. For a version rejection, install the matching VPP 26.10 series. For permission errors on the CLI socket, check `arca-router` membership in this login session. For VPP access, check the service’s `vpp` group and VPP API socket settings.

## A flow takes the wrong path or gets dropped

```bash
arca show forwarding-path source 192.0.2.2 destination 198.51.100.2 ingress ge-0/0/0 protocol icmp
arca show forwarding-path source 2001:db8::2 destination 2001:db8:1::2 vrf BLUE ingress ae0.7 protocol tcp destination-port 443
```

Specify the logical ingress to select the routing instance and evaluate
the input filter. A conflicting `vrf` is rejected. Without either option
the lookup uses table 0 and skips input policy. Use `source-port` and
`destination-port` with `tcp` or `udp`. If missing packet fields could
change the first matching term, the result is `indeterminate`.

Read the input decision first. Even for `discard`, the command shows the
route that would have applied. Compare the FRR route with the longest
match in the VPP table. A connected FRR subnet and a VPP host route for
a resolved neighbor are consistent. An unresolved next hop can increment
egress counters with ARP requests without delivering the original packet.
Check the receiving host before interpreting counts as successful delivery.

The diagnostic lists ECMP candidates rather than predicting a flow hash.
Filters, output traffic-control profiles and SR policy names come from
running configuration. Effective MTU is the local egress budget after
encapsulation, not an end-to-end MTU measurement. A QoS profile identifies
the configured policy; packet color and queue occupancy vary at runtime.
The lookup does not simulate address translation.

## Compare delay and loss on two paths

```bash
arca monitor twamp 192.0.2.2:862 source 192.0.2.1 count 20 interval 30ms timeout 200ms
arca monitor twamp 192.0.2.2:862 alternate 198.51.100.2:862 rounds 5
```

Run on the **CLI host** with a preconfigured unauthenticated TWAMP Light
reflector on each path. Use `[2001:db8::2]:862` for IPv6. A source is a
local address; `alternate-source` binds the second sender separately.
The kernel routes both sessions. Choose destinations or source routing
rules that actually traverse the paths under test.

Defaults are 10 probes, 100 ms spacing and a one-second reply deadline.
The sender subtracts reflector residence time from the round trip.
Jitter is the mean absolute change between consecutive valid RTTs in
send order. Late and duplicate replies cannot improve the delivery ratio.
A local socket failure ends the measurement rather than counting as loss.

Two targets run concurrently for three rounds by default. The preferred
path changes after three consecutive wins, then holds for 30 seconds.
A win requires at least five percentage points less loss, recovery from
total loss, or no increase in loss and an improvement in mean RTT plus
jitter of at least 10% and 1 ms. The recommendation lasts for the command
and does not alter routes. Use `rounds` for longer comparisons (up to
100 rounds and five minutes of scheduled probes).

## A port is missing or loses its address

```bash
arca show interfaces
sudo vppctl show interface
arca show lcp
sudo vppctl show lcp
ip -br addr
```

If missing in VPP, match PCI addresses against `hardware.yaml`. For `avf`, check `vfio-pci` and the `iavf` driver package. If only the Linux side is missing, check `linux_cp_plugin.so` and `linux_nl_plugin.so`. For disappearing addresses on EL10 check [NetworkManager exclusions](../setup-rhel10.md).

If `arca show interfaces` times out but `arca show lcp` and `arca show
routes` respond, check `journalctl -u arca-routerd` for `receive TX queue
placement: context canceled`. Compare `sudo vppctl show interface` and
`sudo vppctl show interface address` before concluding that the port is
down. Verify forwarding separately at the receiving endpoint.

With VPP 26.10, a successful TX queue reply can contain a nonzero cursor.
The v0.12.0 daemon can request that page repeatedly until the RPC times
out. The v1.0 development daemon requests another page only on `EAGAIN`
with an advancing cursor. It treats a stream that ends without the final
reply as incomplete. Check the **daemon** version, not just the CLI.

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
