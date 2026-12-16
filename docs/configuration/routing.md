# Routing configuration labs

English | [日本語](routing.ja.md)

Each exercise is independent. For dynamic routing replace host A with a router at `192.0.2.2`.

- Use the [two-port addressing plan](../getting-started/quick-start.md).
- Apply changes with the [CLI commit workflow](../operations/maintenance.md).
- For BGP, follow the [two-router BGP lab](bgp.md).

## Static route

```text
set routing-options static route 203.0.113.0/24 next-hop 192.0.2.2
```

Verify `203.0.113.0/24` via `.2` with `arca show routes`. The next hop must forward to the destination and have a return route to the source.

## OSPFv2 / OSPFv3

```text
set routing-options router-id 192.0.2.1
set protocols ospf area 0.0.0.0 interface ge-0/0/0
set protocols ospf area 0.0.0.0 interface ge-0/0/1 passive
set interfaces ge-0/0/0 unit 0 family inet6 address 2001:db8::1/64
set protocols ospf3 area 0.0.0.0 interface ge-0/0/0
```

Use a unique router ID and `2001:db8::2/64` on the peer, in the same area. Check `arca show ospf neighbor` and `arca show ospf3 neighbor` for a full adjacency on the two-router segment. No neighbor is expected on the passive LAN. If stuck in ExStart, compare MTUs.

## BFD

```text
set protocols bfd profile fast receive-interval 300
set protocols bfd profile fast transmit-interval 300
set protocols bfd profile fast detect-multiplier 3
set protocols bfd peer 192.0.2.2 local-address 192.0.2.1
set protocols bfd peer 192.0.2.2 profile fast
```

Reverse the addresses on the peer. Check `arca show bfd status` and `arca show bfd counters` for an Up session and increasing counters. This tests BFD independently of routing protocol bindings.

## VRRP

In v1.3 development builds, optionally pass one local policy to `arca-routerd` on each router:

```text
--vrrp-track=group=10,interface=ge0-0-0,link=wan0,bfd=192.0.2.2,route=0.0.0.0/0,hold=5s
```

Use Linux names and at least one of `link`, `bfd` or `route`. Configure the BFD session separately in the default VRF. A missing/down link, an unambiguous Down session or loss of the exact main-table unicast route requests a runtime VRRP shutdown. Missing or ambiguous BFD data and failed reads alone do not trigger shutdown or permit re-entry. All selected checks must stay healthy for `hold` (default 5 s, 0–1 h). Tracking polls every 50 ms with BFD, otherwise 100 ms. It does not change BGP timers or shared configuration. If routerd restarts during withdrawal, check `show vrrp json` before manually releasing a remaining shutdown: a new process cannot establish ownership.

Run `arca check upgrade` with the target CLI against the running router.
It lists IPv4 and IPv6 VRRP ports for review. Check the driver and kernel settings
on each router; the CLI cannot verify them from a remote host.

For IPv4 VRRP on a dedicated AF_PACKET port, install `tc` (iproute2 on Debian,
iproute-tc on EL) with the `flower` classifier and `mirred` action. Set
`net.ipv4.conf.ge0-0-0.arp_ignore=1` on the LCP parent on **both** routers
before applying the group. Persist the setting for recreated taps, for example
via `/etc/sysctl.d/90-arca-vrrp.conf`, and check it after the tap appears.
The effective maximum of the parent and `all` must be 1. This prevents the
backup's parent from answering for the virtual IP with its own MAC.

On systems with strict reverse-path filtering, use loose mode on the VRRP
macvlan (`net.ipv4.conf.arv4-*.rp_filter = 2` in `sysctl.d`). The route back
to the client uses the parent. On AlmaLinux 10, strict mode prevented ARP
resolution even when the election succeeded.

VPP Linux CP does not copy ordinary ARP requests to the tap. The daemon
mirrors requests for the virtual IP to the LCP parent and registers the
virtual MAC in VPP. Reserve ingress preference `42000 + VRID` on the backing
netdev. Removing the group leaves the shared `clsact` qdisc in place.
Verify that a client learns `00:00:5e:00:01:0a` for group 10 and can forward
through the gateway after failover.

For IPv6 VRRP on AF_PACKET, enable IPv6 on the LCP parent and its macvlan.
Both routers need `tc flower` and `mirred`. Reserve ingress preferences
`43000 + VRID` for solicited-node multicast and `44000 + VRID` for unicast
reachability probes. Only ICMPv6 Neighbor Solicitations (type 135) matching
these destinations are mirrored. For group 10, check that `ip -6 neigh`
on a client learns `00:00:5e:00:02:0a` before and after failover.

Use a separate shared LAN: R1 `192.0.2.2/24`, R2 `192.0.2.3/24`, virtual gateway `192.0.2.1`. Do not reuse the /30 lab addresses.

```text
set protocols vrrp group 10 interface ge-0/0/0
set protocols vrrp group 10 virtual-address 192.0.2.1
set protocols vrrp group 10 priority 110
set protocols vrrp group 10 preempt
```

Use priority 100 on R2. Check `arca show vrrp` for one master and one backup. If both become master, check multicast connectivity and whether VPP’s own VRRP plugin is disabled.

To test faster failover, set `set protocols vrrp group 10 advertisement-interval-ms 200` on both peers. VRRPv3 uses centiseconds, so specify 10–40950 ms in multiples of 10. Omitting the setting leaves FRR's default unchanged (normally 1000 ms). Verify the running interval on both peers with `vtysh -c 'show vrrp'`. Shorter intervals make scheduling delays and lost advertisements more likely to trigger an unnecessary takeover. Test under load before deployment. The advertisement interval is not the time to restore forwarding.

For an existing group, a NETCONF `merge` containing only the group name
and `advertisement-interval-ms` retains the interface, virtual address,
priority and preemption setting. An explicit `<preempt>false</preempt>`
clears the explicit `preempt` setting without resetting the interval.
The generated configuration then leaves preemption to FRR's default.
