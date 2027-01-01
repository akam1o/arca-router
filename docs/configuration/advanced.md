# VRF, MPLS, VXLAN and QoS

English | [日本語](advanced.ja.md)

Try each example independently on mapped lab ports. In configuration mode, run `show | compare` and `commit check` before committing. See the [feature matrix](../reference/feature-matrix.md) for the scope of lab verification.

FRR requires a local AS number for the VRF import/export and EVPN examples. If the router already has an AS number, keep it and skip the `set routing-options autonomous-system 65000` line.

## VRF

Moving a port to BLUE changes its routing table. Use a spare data port, never the management path.

```text
set routing-options autonomous-system 65000
set routing-instances BLUE instance-type vrf
set routing-instances BLUE route-distinguisher 65000:100
set routing-instances BLUE vrf-target target:65000:100
set routing-instances BLUE interface ge-0/0/1
```

Check the BLUE membership with `arca show routing-instances` and compare the VRF and default tables before testing reachability.

### Dedicated VPN peers

Use a separate iBGP group for VPNv4 and VPNv6. The example assumes
that the local AS is 65000 and the core can reach both IPv4 transport
addresses. Enable only the families required by the remote PE.

```text
set protocols bgp group CORE type internal
set protocols bgp group CORE family inet-vpn unicast
set protocols bgp group CORE family inet6-vpn unicast
set protocols bgp group CORE neighbor 192.0.2.3 peer-as 65000
set protocols bgp group CORE neighbor 192.0.2.3 local-address 192.0.2.1
```

All VPNv6 peers must share one IPv4 `local-address`. FRR advertises this
PE address as an IPv4-mapped IPv6 next hop over the IPv4 MPLS core.
On Linux LCP uplinks, set `net.ipv4.conf.<interface>.arp_announce=2`
so ARP requests use the on-link address rather than the PE /32.

These peers exchange VPN routes only. Use `vrf-target import` and
`vrf-target export` to control membership. Use a different route
distinguisher per PE and VRF. Enabling a VPN family originates the
configured member subnets of VRFs with export targets for that family.
Review all export targets before committing. Check `show bgp ipv4 vpn`
and `show bgp ipv6 vpn` in `vtysh` on both PEs.

Use FRR 10.3 for the PE dataplane. Every three seconds arca checks the
local RD and service label in `show bgp ipv4 vpn json detail` and its
IPv6 equivalent against the installed BGP entries in `show mpls table json`.
Only matching labels trigger a VPP lookup in the tenant table. IPv4
push paths arrive via Linux netlink. For VPNv6 over IPv4, Linux can reject
the route (`B>r`); arca reads the selected, resolved two-label path from
zebra and programs it on the MPLS uplink. Check both `show ip6 fib` and
`show mpls fib` in VPP. Reserve the service labels for FRR and arca.

## MPLS

**Before enabling label distribution**, use a VPP 26.10 build containing
the [upstream MPLS withdrawal fix](https://github.com/FDio/vpp/commit/02ee58d565f2322b0f9143ed59a8439668d52d16).
The stock `26.10.0-27~g69027bb09` Linux netlink plugin can crash VPP when
the last MPLS route disappears. See the [backport instructions](../operations/compatibility.md#mpls-prerequisite).

```text
set protocols mpls interface ge-0/0/0
```

Inspect `sudo vppctl show mpls interface` for the mapped port. This enables MPLS on an interface; it does not distribute labels or construct an end-to-end label-switched path.

### IS-IS and LDP

Enable `isisd` and `ldpd` in `/etc/frr/daemons` and restart FRR during a
maintenance window. Check `sudo vtysh -c 'show daemons'` before committing.
Use a unique NET and transport address on each router. This example uses
an IPv4 level-2 point-to-point core link and advertises a separate local
/32 passively, without forming an adjacency on that port.

Enable `linux_cp_plugin.so`, `linux_nl_plugin.so` and `lcp-sync` in
VPP. When IS-IS is configured, arca registers OSI protocol `0x83` with
LCP to pass IS-IS frames between VPP and Linux. VPP 26.10 keeps this
global registration until VPP restarts. Removing the IS-IS configuration
stops the adjacencies. Match the link MTUs on both ends.

```text
set interfaces ge-0/0/0 unit 0 family inet address 10.0.12.1/30
set interfaces ge-0/0/2 unit 0 family inet address 192.0.2.1/32
set protocols isis net 49.0001.0000.0000.0001.00
set protocols isis interface ge-0/0/0
set protocols isis interface ge-0/0/2 passive
set protocols mpls interface ge-0/0/0
set protocols ldp transport-address 192.0.2.1
set protocols ldp interface ge-0/0/0
```

Use untagged IPv4 unit 0 ports in the default table. LDP uses the
transport address as its router ID. Check that the peer can reach it
before diagnosing LDP. Linux label installation requires `mpls_router`,
`mpls_iptunnel`, a nonzero `net.mpls.platform_labels` and MPLS input
enabled on the participating Linux links.

```sh
sudo vtysh -c 'show isis neighbor'
sudo vtysh -c 'show ip route isis'
sudo vtysh -c 'show mpls ldp neighbor'
sudo vtysh -c 'show mpls table'
ip -f mpls route
sudo vppctl show mpls fib
```

## Segment Routing

In the [diamond lab](../operations/compatibility.md#segment-routing-diamond), A normally
reaches D through B. The two host routes below take A–C–D instead. Configure
D first, then C, then A. The examples assume an existing dual-stack IGP and
untagged unit 0 links. Reserve all local labels and binding SIDs exclusively
for these policies. Keep them separate from LDP and VPN labels.

Enable `srmpls_plugin.so` and meet the [MPLS prerequisite](../operations/compatibility.md#mpls-prerequisite).
Allow eight extra bytes for two MPLS labels and 80 bytes for two SRv6 SIDs.
Use an underlay MTU of at least 1580 to carry 1500-byte inner packets on both paths.

**D (egress)** receives the remaining label or the final SID on the link to C.
Both perform a lookup in D's default table. Use `end.dt4` instead of `end.dt6`
for an IPv4 payload inside SRv6.

```text
set protocols mpls interface ge-0/0/0
set protocols segment-routing local-label 16004 lookup-inet
set protocols segment-routing locator 2001:db8:400::/48
set protocols segment-routing local-sid 2001:db8:400::1 behavior end.dt6
```

**C (transit)** receives from A on `ge-0/0/1` and reaches D on `ge-0/0/0`.
`pop` removes the outer label. `end` advances to the next SID.

```text
set protocols mpls interface ge-0/0/1
set protocols mpls interface ge-0/0/0
set protocols segment-routing local-label 16003 interface ge-0/0/0 next-hop 10.0.34.2 out-label pop
set protocols segment-routing locator 2001:db8:300::/48
set protocols segment-routing local-sid 2001:db8:300::1 behavior end
```

**A (ingress)** uses its local `2001:db8:13::1` as the outer source. Route
C's locator via `2001:db8:13::2` on A, and D's locator via `2001:db8:34::2`
on C. A locator constrains local SID allocation; advertise or route it
separately. List segments in forwarding order (2–16 MPLS labels or 1–4
IPv6 SIDs). Keep the SID routes outside all steering prefixes.

```text
set protocols mpls interface ge-0/0/0
set protocols segment-routing locator 2001:db8:100::/48
set protocols segment-routing local-label 16003 interface ge-0/0/0 next-hop 10.0.13.2 out-label 16003
set protocols segment-routing policy BLUE binding-sid 24001 segment-list 16003 16004
set protocols segment-routing policy GREEN binding-sid 2001:db8:100::10 source 2001:db8:13::1 segment-list 2001:db8:300::1 2001:db8:400::1
set protocols segment-routing steering 10.0.46.130/32 policy BLUE
set protocols segment-routing steering 2001:db8:46::130/128 policy GREEN
```

Check `show sr mpls steering policies` and `show sr steering` in `vppctl`.
Compare `show sr localsids` on C and D before and after sending traffic.
The explicit path is pinned: if C fails, withdraw the steering entries to
use the IGP. When editing a policy over NETCONF, supply the complete ordered
segment list in one edit.

## EVPN / VXLAN

For FRR-to-VPP synchronization instead of the static example
below, see the [dynamic L2 and symmetric IRB lab](../development/vxlan-lab.md).

> This example creates a VPP tunnel. FRR requires kernel VXLAN devices to discover VNIs, so the example cannot exchange EVPN routes end to end.

First verify underlay reachability between `192.0.2.1` and `192.0.2.2`. Set the local address on `ge-0/0/0` before referencing it.

```text
set routing-options autonomous-system 65000
set protocols evpn vni 10010 type l2
set protocols evpn vni 10010 bridge-domain BD-10
set protocols evpn vni 10010 source-interface ge-0/0/0
set protocols evpn vni 10010 source-address 192.0.2.1
set protocols evpn vni 10010 remote-vtep 192.0.2.2
```

Choose exactly one of `remote-vtep` and `multicast-group`. L3 VNIs require an existing routing instance instead of the L2 bridge domain. Compare `arca show evpn` with `sudo vppctl show vxlan tunnel`; tunnel creation alone does not verify remote MAC learning.

### EVPN multihoming

Connect a CE to two leaves using one dedicated untagged LACP aggregate
per leaf. Configure EVPN peers and IPv4 reachability between VTEPs first.
The example uses FRR 10.3 (`mgmtd`, `zebra`, `bgpd`), Linux bonding and
VPP 26.10 with LACP and VXLAN. Configure the aggregate and VNI together.

```text
set routing-options autonomous-system 65000
set interfaces ge-0/0/0 unit 0 family inet address 192.0.2.1/24
set interfaces ge-0/0/1 gigether-options 802.3ad ae0
set interfaces ae0 aggregated-ether-options lacp active
set protocols evpn vni 10100 type l2
set protocols evpn vni 10100 bridge-domain TENANT
set protocols evpn vni 10100 source-interface ge-0/0/0
set protocols evpn vni 10100 source-address 192.0.2.1
set protocols evpn vni 10100 access-interface ae0
set protocols evpn vni 10100 esi 03:02:00:00:00:00:01:00:00:64
set protocols evpn vni 10100 redundancy-mode all-active
set protocols evpn vni 10100 df-preference 500
```

On leaf 2 use `192.0.2.2` for both IPv4 addresses and preference `400`.
Use the same VNI, mode and type 3 ESI on both leaves. The ESI contains
the shared system MAC `02:00:00:00:00:01` and a three-byte discriminator
(`00:00:64` = 100). In all-active mode both leaves use that LACP system
MAC. The higher DF preference wins for flooded traffic. A remote leaf
selects one eligible tunnel per destination MAC. Reserve the aggregate
for this VNI; omit VLAN tags, gateway addresses and static endpoints.

For `redundancy-mode single-active`, configure a CE that selects one
aggregator across two distinct LACP partner systems (tested with Linux
802.3ad, fast timers, stable selection). Each leaf uses its own actor MAC.
Only the distributing attachment can forward. The CE selects the active
link; DF preference does not force CE failback. FRR 10.3 advertises
all-active ESI labels in both modes. This is CE-selected single-active
forwarding, not signaling of the single-active bit to third-party PEs.
Remove the aggregate and its VNI together before changing actor identity.

`arca show evpn` shows configuration. Check the elected forwarder and
the two Ethernet Auto-Discovery advertisements per attachment separately:

```bash
sudo vtysh -c 'show evpn es detail json'
sudo vtysh -c 'show bgp l2vpn evpn es-evi vni 10100 json detail'
sudo vppctl show lacp
sudo vppctl show l2fib verbose
```

## Routed Ethernet and firewall filters (v0.14)

This example uses two physical ports from `hardware.yaml`. Configure the peer
for active LACP and tagged VLAN 20. Enable `lacp_plugin.so` and `acl_plugin.so`
in VPP. The logical unit number is independent of the VLAN ID.

```text
set interfaces ge-0/0/1 gigether-options 802.3ad ae0
set interfaces ge-0/0/2 gigether-options 802.3ad ae0
set interfaces ae0 aggregated-ether-options lacp active
set interfaces ae0 unit 7 vlan-id 20
set interfaces ae0 unit 7 family inet address 192.0.2.1/24
set interfaces ae0 unit 7 family inet6 address 2001:db8:1::1/64
set firewall family inet filter EDGE term block-telnet from protocol tcp
set firewall family inet filter EDGE term block-telnet from destination-port 23
set firewall family inet filter EDGE term block-telnet then discard
set firewall family inet filter EDGE term rest then accept
set interfaces ae0 unit 7 family inet filter input EDGE
set firewall family inet6 filter V6 term control from protocol icmp6
set firewall family inet6 filter V6 term control then accept
set firewall family inet6 filter V6 term rest then discard
set interfaces ae0 unit 7 family inet6 filter input V6
```

This example permits only ICMPv6 on IPv6 ingress. Terms are evaluated in
first-declaration order. The first matching `accept` or `discard` wins.
An attached filter implicitly discards unmatched packets; an unfiltered
family passes. Use `input` or `output`. Each term can match one source
and one destination CIDR, one protocol (`tcp`, `udp`, `icmp`, `icmp6`)
and one numeric source and destination port for TCP or UDP. Rules are
stateless. Allow required return traffic and IPv6 neighbor discovery.

`arca show interfaces ae0` shows each member. `distributing` requires both
partners to be synchronized, collecting and distributing. Use
`arca show interfaces ae0.7` for per-term packet counts. During ACL replacement
and rollback the daemon carries forward counts by unit, direction, family,
filter and term name, even when the action changes. Renaming starts a new
counter. This is a best-effort snapshot, not an atomic read: packets during
the swap may be missed. NETCONF merge replaces the complete ordered term
list for each supplied filter.

With a file-backed SQLite datastore the daemon saves changed counts beside
the database (`config.db.acl-counters.json` by default) during reconciliation
roughly every three seconds, on Ethernet changes and on orderly shutdown.
It adds only the saved offset when adopting a live ACL, or the last saved
total when VPP recreates the ACL. Keep the stats socket readable and the
database directory writable. A crash can lose traffic since the last
successful sample. The etcd backend keeps offsets in memory.

For a standalone routed port, use the same `unit` commands directly on the
physical interface. Each VLAN ID (1–4094) must be unique per parent.
Do not combine tagged units with untagged units or EVPN access circuits
on the same parent. To use a separate IPv4 and IPv6 routing table and
negotiate with an active peer, apply these changes to the example:

```text
set routing-instances BLUE instance-type vrf
set routing-instances BLUE interface ae0.7
set interfaces ae0 aggregated-ether-options lacp passive
```

Bind the unit, not its parent or VLAN ID. Each unit belongs to at most one
VRF. The VPP unit has no separate Linux LCP peer. At least one LACP partner
must be active: two passive partners wait for each other. `passive-wait`
means the local member is passive and sees no active partner. Check the
peer mode and link. When changing only the mode on a multi-member bond,
the router reattaches one member at a time. A previously distributing
member has eight seconds to resume distribution before the change fails.
The CLI allows two minutes for a commit or rollback by default. Leave time
for each member to negotiate if setting an explicit client deadline.

Change a VLAN ID or add and remove members in one commit, keeping at least
one member. For a free target tag, the router creates the new subinterface
down before retiring the old one. A tag swap between units still requires
retiring both first. Address migration, neighbor resolution and peer
negotiation can interrupt traffic. Coordinate the change with the peer.
Switching between untagged and tagged still requires removal first.

### Three-router verification

On AlmaLinux 10 use the default plugin set with Linux CP and Linux NL enabled
and VRRP disabled. See the [measurements and EL10 crash limitation](../operations/compatibility.md#ethernet-lab-v0140-candidate).

The Ethernet lab runs `vppctl show interface features` on the egress TAP.
On each router, look for `enabled=false`, `true`, then `false` for both
`acl-plugin-out-ip4-fa` and `acl-plugin-out-ip6-fa`. These checks confirm
attachment and rollback on the intended interface alongside the packet probes.
During the deny phase, `output/inet/OUT/probe` and `output/inet6/OUT/probe`
must each gain exactly three hits on that TAP. After rollback, the egress
port must report no filter counters and forwarding must resume.

On a dedicated Linux lab host with VPP 26.10, Linux bonding and 802.1Q:

```bash
go test -tags integration -c -o vxlan.test ./internal/southbound/vpp
sudo python3 scripts/irb-lab.py ./vxlan.test --ethernet >ethernet.log 2>&1
```

After a successful exit, run `python3 scripts/ethernet-report.py ethernet.log`.
Use a separate log per run. Replay checks the ordered feature states,
counter deltas, rollback marker and test completion on all three leaves.
It requires a test binary that logs the discard hits. It does not identify
the VPP build or grade losses during LACP failover.

Add `--require-probes` to verify forwarding on the same egress TAP
before applying the output ACL, while it is active and after rollback.
Each leaf sends three pings each to `198.51.100.2` and `2001:db8:2::2`
in each phase. Each destination must return 3, 0 and 3 replies respectively.
`probe_replies` combines the two families per leaf (6 → 0 → 6).
If any probe summary is present, replay checks all phases on all three
leaves even without the flag. Older logs without summaries cannot pass
`--require-probes`.

To distinguish installed and private libraries, add
`--libvnet /usr/lib64/libvnet.so.26.10.0` to `irb-lab.py --ethernet`
on EL10 (Python 3.11 or later). Before traffic, each leaf compares the
open file's device and inode with the executable `libvnet` mapping in
its VPP process's `/proc/PID/maps`, then hashes that file. The option
does not load or replace a library. Pass `--expect-libvnet-sha256 "$digest"`
to `ethernet-report.py` with the expected lowercase SHA256 from the
build being tested. Replay requires one matching digest per leaf.
A checksum printed by the launcher alone is insufficient. This
identifies the mapped file, not the entire RPM or plugin set.

On AlmaLinux 10.3, `--require-probes` passed on all nine leaves across
three runs: standard TAP and reduced with policer using the installed
library, then reduced without policer using the private patched library.
Each run received 18/18 replies before applying the ACL, 0/18 while
blocked and 18/18 after rollback. The 18 discard hits per run split
evenly between IPv4 and IPv6. All egress counters cleared on rollback.
The private library result does not qualify a distribution RPM.

A repeat with `--libvnet` verified the mapped file on all nine leaves.
Each profile again returned 18 → 0 → 18 replies. Replay rejected the
other library's digest for every profile. These SHA256 values identify
the specific EL10 lab builds, not future package versions:

| Profile | Mapped `libvnet` SHA256 |
|---|---|
| Standard TAP and reduced with policer | `f17e42379a7358c2d45076249c02cb3e740fde61c6cf7fed8ac49f4bd9d8b27a` |
| Reduced without policer, private patch | `91113f67d07a151fe3a4d41fc4c69b16a07dae2aadb4e2e5a4630140d7584091` |

For a separate lab comparison, append `--reduced-ethernet` to the second
command. This profile enables ping, AF_PACKET, VXLAN, TAP, Linux CP, ACL,
LACP and policer with other plugins disabled by default. Before traffic,
the lab checks `vppctl show features` for both `ip4-punt` and `ip6-punt`.
The ACL must precede the policer, then redirect, with `error-punt` last.
This checks registration order; it does not configure a rate limit.
Keep the standard profile for deployment.

On AlmaLinux 10.3, three runs with policer passed all 18 punt order
checks (two families per leaf) and 54 egress state checks (before,
during and after filtering). The original reduced profile without
policer placed `ip6-punt-acl` after `error-punt` and remains unsupported.

To test a candidate VPP fix in the isolated lab, use `--ethernet
--reduced-ethernet --without-policer`. This requires the policer nodes
to be absent, each punt ACL to precede its redirect and `error-punt` to
come last. On the unmodified EL10 build, all three leaves stopped before
the first probe because the IPv4 punt ACL followed `error-punt`. A
rejected graph is not a forwarding test result.

For the standard TAP profile, add `--require-punt-order standard` to
`scripts/ethernet-report.py`. Use `policer` for the reduced profile with
policer and `without-policer` for the private candidate. Each leaf logs
the selected profile and both punt arcs before `TestEthernetLab` starts.
Replay checks these arcs even without the option when profile labels
are present. Check `ethernet_profile` and `verified_punt_order` alongside
the egress discard counts. The label records the lab configuration, not
a complete inventory of loaded plugins. Older standard logs lack the
arcs and cannot pass `--require-punt-order standard`.

On EL10 the standard profile passed all six punt checks across three
leaves. In both families the order was STN, ACL, policer, Linux CP,
redirect and `error-punt`. Dual-stack replies were 18 → 0 → 18.
Startup also reported that `ioam_plugin.so` could not resolve
`vxlan6_gpe_rewrite`. The ACL result does not verify IOAM support.

The two reduced profiles also passed all six punt checks each. With
policer, the IPv6 order matched the standard profile except for STN.
Without policer, the private build registered Linux CP, ACL, redirect,
then `error-punt`. Each profile returned 18 → 0 → 18 replies and counted
nine discards per family. Replay rejected all six wrong profile selections,
including the two that used the correct library but the wrong plugin set.

With the [private EL10 `libvnet` build](../operations/compatibility.md#el10-punt-ordering-isolated-vpp-candidate),
the same profile without policer passed three runs across three leaves
(18 punt order and 54 egress state checks). This patch is not part of
the arca-router package. One additional run each with the standard
TAP lab profile and the reduced list plus policer also passed. Across
all three profiles, 15 leaf tests and 90 egress state checks passed.

Build on a separate disposable VM without routing services. The full
RPM build ran out of memory on an 8 GiB VM and the kernel killed VPP.
Only the library-only build passed the tests above.

Each isolated VPP routes between a two-member Linux bond on VLAN 20 and
a destination namespace. The test checks IPv4 and IPv6 forwarding after
LACP convergence with one member down, input and output discard, packet
counts, rollback, member recovery, startup adoption, a foreign ACL conflict
and teardown. During the failure, it sends 140 probes per family at a nominal
50 ms interval and polls member state every 200 ms. A flow hashed to the
failed member can lose packets until LACP converges. TCP listeners and UDP
echo tests check term order, port matching and implicit discard.

For SQLite upgrade and process recovery tests on Debian 13, place the
candidate daemon, the v0.14.0 daemon and the candidate CLI outside `/tmp`:

```bash
sudo python3 scripts/evpn-crash-lab.py ./arca-routerd ./old/usr/sbin/arca-routerd ./arca
```

This runs private VPP and daemon processes with simulated FRR commands. It
checks configuration recovery without the original file, a single CLI commit
changing the VLAN ID, LACP mode and membership in a VRF, `rollback 1`,
daemon SIGKILL and replacement of VPP with changed interface indices. It
also checks received IPFIX data and DSCP values on two independent ports.

## Dynamic source NAT44

Use VPP's `nat_plugin.so` (NAT44-ED) on two different untagged unit 0
ports in the default routing table. The outside address pool must contain
1–64 unused IPv4 addresses on the outside subnet. Reserve the NAT44-ED
plugin for arca. Dynamic translations are endpoint-dependent: send traffic
from the inside first, then test the reply from that same remote endpoint.

```text
set interfaces ge-0/0/0 unit 0 family inet address 10.0.0.1/24
set interfaces ge-0/0/1 unit 0 family inet address 198.51.100.1/24
set forwarding-options nat44 inside-interface ge-0/0/0
set forwarding-options nat44 outside-interface ge-0/0/1
set forwarding-options nat44 pool-address 198.51.100.10
set forwarding-options nat44 session-limit 4096
set forwarding-options nat44 udp-timeout 300
```

The last two lines show defaults. The limit is per VPP thread (1–65,536);
the UDP idle timeout is in seconds (1–86,400). Changing NAT44 settings
recreates the plugin configuration and clears sessions. Rollback restores
configuration only.

```bash
arca show nat44 pool
arca show nat44 sessions
```

Pool counters sum active dynamic sessions, so totals can fall on expiry.
The session view shows up to 256 translations, including the original,
translated and remote endpoints, IP protocol number and idle time.

## Stateful NAT64

Use VPP's `nat64_plugin.so` with a dedicated IPv6 inside port and an
IPv4 outside port. Both use untagged unit 0 in the default routing table.
Reserve the plugin for arca. Keep the ports and pool separate from NAT44.
Choose 1–64 unused IPv4 addresses on the outside subnet.

```text
set interfaces ge-0/0/0 unit 0 family inet6 address 2001:db8:64::1/64
set interfaces ge-0/0/1 unit 0 family inet address 198.51.100.1/24
set forwarding-options nat64 inside-interface ge-0/0/0
set forwarding-options nat64 outside-interface ge-0/0/1
set forwarding-options nat64 pool-address 198.51.100.10
set forwarding-options nat64 udp-timeout 300
```

Route only `64:ff9b::/96` to the inside port. VPP applies translation
at ingress and can extract the low 32 bits of other IPv6 destinations
as well. Route native IPv6 elsewhere. For example, a client sends to
`64:ff9b::c633:6402` to reach `198.51.100.2`. Use a separate DNS64
resolver if clients need synthesized AAAA records.

```bash
arca show nat64 pool
arca show nat64 sessions
```

The pool view counts dynamic address/port bindings and sessions per
IPv4 address. A binding can serve multiple remote endpoints. The session
view lists up to 256 entries with the original and translated endpoints
and remote IPv4 address. UDP timeout is 1–86,400 seconds (default 300);
VPP scans for expired sessions every ten seconds. Changing the NAT64
configuration clears sessions. Rollback and VPP restart restore settings,
not live translations.

## IPFIX top talkers

Configure the exporter on the router with the VPP flowprobe plugin enabled:

```text
set interfaces ge-0/0/0 unit 0 family inet address 192.0.2.1/24
set forwarding-options ipfix source-address 192.0.2.1
set forwarding-options ipfix collector-address 192.0.2.2
set forwarding-options ipfix collector-port 4739
set forwarding-options ipfix interface ge-0/0/0
```

The default observation family is `inet` (IPv4). Repeat `interface` for
each untagged ingress port. For example, to monitor both families on the
first physical port and IPv6 only on a second port:

```text
set forwarding-options ipfix interface ge-0/0/0 family dual
set forwarding-options ipfix interface ge-0/0/1 family inet6
```

Configure the corresponding address families on unit 0 first. `dual` uses
VPP's Ethernet input probe with separate IPv4 and IPv6 templates. All ports
share the default exporter over IPv4. Assign its source to an untagged interface in the default routing
table and make the collector reachable there. UDP port 4739 is the default.
L3/L4 records are per packet, with a 10-second template interval. Size the
collector and export path accordingly. An existing incompatible exporter
or probe blocks the commit. Use `delete forwarding-options ipfix` to stop.

On the collector host, run the one-shot CLI against an existing IPFIX v10
UDP exporter. Use the collector's local address and a window long enough
to receive both templates and data:

```bash
arca show top-talkers --listen 192.0.2.2:4739 --exporter 192.0.2.1 --duration 30s --limit 10 --bind-vrf 2=BLUE
```

The command ranks source addresses by octets within each observation
domain, ingress index and VRF. `ingressVRFID` takes precedence. For VPP
flowprobe records without that field, repeat `--bind-vrf` for known ingress
indices; unmapped indices show `unknown`. Check mappings after VPP restarts.

The collector accepts one UDP source address and port per invocation.
It reads fixed-width templates with IPv4 or IPv6 source, ingress interface,
packet and octet deltas. Counts cover records received during the window;
UDP loss and sampling can affect totals. This command does not configure
the exporter. In a disposable lab, `scripts/irb-lab.py <test-binary> --ipfix`
configures VPP flowprobe via the binary API and compares exported counts
with routed IPv4 and IPv6 traffic in both directions on three isolated routers.

## QoS

```text
set interfaces ge-0/0/1 unit 0 family inet address 198.51.100.1/24
set class-of-service traffic-control-profiles WAN policing-rate 1000000
set class-of-service traffic-control-profiles WAN burst-size 16000
set class-of-service traffic-control-profiles WAN mark-dscp 46
set class-of-service interfaces ge-0/0/1 output-traffic-control-profile WAN
```

This example applies a single-rate output policer at 1 Mbit/s with a
16,000-byte burst. VPP marks conforming IP packets EF and drops excess
traffic. Omit `mark-dscp` to preserve DSCP; `0` explicitly clears it.
Use multiples of 1,000 bit/s (64 kbit/s to 100 Gbit/s) and a burst of
1,500 to 1,073,741,824 bytes, at least as large as the largest frame.

Bind profiles to untagged routed physical interfaces. Each port has its own
token bucket and counters, even when two ports share a profile. A change
to a shared profile updates all its ports in one commit. Reserve VPP
policers for arca. The API lists policers but cannot verify output attachments. Do not
modify them externally. Updating the rate recreates the policer and resets
its counters. Inspect bindings with `arca show class-of-service` and
`arca show interfaces`; use `vppctl show policer` for packet counts.

### AF_PACKET shaping and EF priority

For a Linux-backed port, set `qdisc: true` in `hardware.yaml` **before**
VPP creates the interface. The default bypasses Linux scheduling. Recreate
an existing bypass port during a maintenance window; a daemon restart alone
cannot change its socket flags.

```yaml
interfaces:
  - { name: ge-0/0/1, pci: '0000:00:03.0', driver: af_packet, qdisc: true }
```

Use a separate profile without policing. This example shapes the combined
egress traffic to 4 Mbit/s:

```text
set interfaces ge-0/0/1 unit 0 family inet address 198.51.100.1/24
set class-of-service traffic-control-profiles EDGE shaping-rate 4000000
set class-of-service traffic-control-profiles EDGE scheduler-map linux-htb-ef
set class-of-service interfaces ge-0/0/1 output-traffic-control-profile EDGE
```

The built-in map uses Linux HTB and FQ-CoDel after VPP forwarding. IPv4
and IPv6 DSCP 46 (EF) use the priority class regardless of ECN. All other
traffic uses the default class. Each reserves 25% of the rate; EF borrows
first and either class can use idle capacity up to the full rate.

Use `linux-htb` to choose the priority DSCP and both minimum rates. For
example, reserve 1.6 Mbit/s for AF31 and 1.2 Mbit/s for everything else
on the same 4 Mbit/s port:

```text
set class-of-service traffic-control-profiles CUSTOM shaping-rate 4000000
set class-of-service traffic-control-profiles CUSTOM scheduler-map linux-htb
set class-of-service traffic-control-profiles CUSTOM priority-dscp 26
set class-of-service traffic-control-profiles CUSTOM priority-rate 1600000
set class-of-service traffic-control-profiles CUSTOM default-rate 1200000
set class-of-service interfaces ge-0/0/1 output-traffic-control-profile CUSTOM
```

`priority-dscp` matches one codepoint (0–63) without rewriting it.
Both reservations are required, each at least 64,000 bit/s in 1,000 bit/s
steps. Their sum must fit within `shaping-rate` (1 Mbit/s to 1 Gbit/s in
4,000 bit/s steps). The priority class borrows first. `forwarding-classes`
queue numbers and scheduler maps other than these two are configuration only.

Reserve the Linux root qdisc for arca. Install `/usr/sbin/tc` with HTB,
FQ-CoDel and flower support. The scheduler persists across daemon restarts;
changing a rate or the classifier rebuilds the tree and resets counters.
Inspect the Linux netdev with `tc -s qdisc show dev <netdev>` (`a710:`
priority, `a720:` default).
`arca show class-of-service` reports `linux-htb` for a committed binding.
