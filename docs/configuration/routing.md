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

Use a separate shared LAN: R1 `192.0.2.2/24`, R2 `192.0.2.3/24`, virtual gateway `192.0.2.1`. Do not reuse the /30 lab addresses.

```text
set protocols vrrp group 10 interface ge-0/0/0
set protocols vrrp group 10 virtual-address 192.0.2.1
set protocols vrrp group 10 priority 110
set protocols vrrp group 10 preempt
```

Use priority 100 on R2. Check `arca show vrrp` for one master and one backup. If both become master, check multicast connectivity and whether VPP’s own VRRP plugin is disabled.
