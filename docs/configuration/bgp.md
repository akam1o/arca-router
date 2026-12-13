# BGP: bring up a peer and check routes

English | [日本語](bgp.ja.md)

Use two lab routers with `ge-0/0/0` mapped and FRR `bgpd` enabled.

1. Replace host A in the [first lab](../getting-started/quick-start.md) with R2.
2. Apply each router’s configuration below using the [candidate workflow](../operations/maintenance.md).

```mermaid
flowchart LR
  R1["R1 · AS 65001"] <-->|192.0.2.0/30| R2["R2 · AS 65002"]
```

## R1

```text
set interfaces ge-0/0/0 unit 0 family inet address 192.0.2.1/30
set routing-options autonomous-system 65001
set routing-options router-id 192.0.2.1
set protocols bgp group WAN type external
set protocols bgp group WAN neighbor 192.0.2.2 peer-as 65002
```

## R2

```text
set interfaces ge-0/0/0 unit 0 family inet address 192.0.2.2/30
set routing-options autonomous-system 65002
set routing-options router-id 192.0.2.2
set protocols bgp group WAN type external
set protocols bgp group WAN neighbor 192.0.2.1 peer-as 65001
```

## Verify the session, then the routes

```bash
arca show bgp summary
arca show bgp neighbors
arca show routes protocol bgp
```

Look for `Established` in neighbor details. If the peer stays in `Active`, check link reachability, TCP 179 and the opposite AS. Neither block originates a prefix. An established session with zero routes is expected without advertisements.

## Restrict imports on R1

If R2 already advertises `203.0.113.0/24`, accept only that prefix on R1. This replaces the group import policy; use a lab group.

```text
set policy-options prefix-list LAB 203.0.113.0/24
set policy-options policy-statement LAB-IN term A from prefix-list LAB
set policy-options policy-statement LAB-IN term A then accept
set policy-options policy-statement LAB-IN term Z then reject
set protocols bgp group WAN import LAB-IN
```

Compare the received prefix with the installed route. Check both peers’ import/export policies if FRR shows `(Policy)`. For iBGP use `type internal` and the same AS on both ends. See [policy options](../policy-options-guide.md) for match conditions.

## RPKI origin validation

Use one trusted IPv4 TCP RTR cache in the default table for both IPv4
and IPv6 unicast routes. On Debian 12 or 13 install `frr-rpki-rtrlib`,
append `-M rpki` to the existing
`bgpd_options` in `/etc/frr/daemons` and restart FRR during maintenance.
Check `vtysh -c 'show rpki cache-server json'` before committing. The
daemon detects FRR 8.4, omits the `tcp` keyword and issues `rpki start`
after reload. FRR 10.3 uses `rpki cache tcp`. Both use the same arca syntax.

```text
set protocols bgp rpki-cache 127.0.0.1:3323
set policy-options policy-statement ROV term BAD from validation-state invalid
set policy-options policy-statement ROV term BAD then reject
set policy-options policy-statement ROV term REST then accept
set protocols bgp group WAN import ROV
```

This replaces the group's import policy. On an existing router insert
the rejection term **before** the existing permit terms instead. The
example accepts all remaining routes, including `unknown` (FRR `notfound`).
`valid` is also available. Only BGP import supports this match. Affected
neighbors retain pre-policy routes for revalidation, increasing memory use.

```sh
vtysh -c 'show rpki cache-connection'
arca show bgp neighbor 192.0.2.2 received-routes
arca show bgp neighbor 192.0.2.2 filtered-routes
arca show bgp neighbor 192.0.2.2 routes
arca show bgp validation 203.0.113.0/24 65002
```

`routes` shows accepted paths. `filtered-routes` lists paths rejected
for any reason. Use the last command with a prefix and origin AS from
either view. It scans the current cache, not a history of past decisions.
An unsynchronized cache returns an error rather than `unknown`.

FRR 10.3 can miss an incremental recheck when all paths to a prefix
were rejected. Every five minutes the daemon requests inbound soft
re-evaluation on peers with a validation match. This reprocesses their
retained routes without resetting sessions. Allow for the CPU cost on
large tables.

The five-minute timer is independent of the RTR expiration interval.
During a cache outage, previously synchronized records can still affect
import decisions until they expire. After expiry a route without a
covering record can match `unknown` on re-evaluation. The example above
permits such routes. Check the cache connection and the accepted or
filtered paths separately when investigating an outage.

## IPv4 FlowSpec discard and rate limiting

Choose one trusted IPv4 BGP neighbor and an ingress with a static `inet`
input filter on untagged unit 0. The peer also participates in unicast
BGP. Unicast import policies do not authorize FlowSpec rules.

```text
set routing-options autonomous-system 65001
set protocols bgp group FEED type external
set protocols bgp group FEED neighbor 192.0.2.2 peer-as 65002
set interfaces ge-0/0/0 unit 0 family inet address 198.51.100.1/24
set firewall family inet filter EDGE term rest then accept
set interfaces ge-0/0/0 unit 0 family inet filter input EDGE
set protocols bgp flowspec neighbor 192.0.2.2 input-interface ge-0/0/0
```

Keep `arca-fs-null` unused: FRR's `local-install` points at this absent
device to keep Linux policy routing separate from the VPP input ACL.
The daemon checks FRR every three seconds. It prepends matching discards
to the static filter and removes them on withdrawal. A failed read or a
table larger than 1,024 routes retains the last successful set.

Only valid best paths from this peer with a single `FS:rate` action
qualify. FRR rounds rates to six decimals; `0.000000` means discard. Use a
non-default destination prefix, optionally a source prefix, an exact
ICMP/TCP/UDP protocol and an exact TCP/UDP destination port. Other
matches are skipped.

With VPP's `policer_plugin.so` enabled, a rate of 8,000 through
12,500,000,000 bytes/s installs a per-rule ingress policer. Divide by
125 and round down for kbit/s: `32000` means 256 kbit/s. The burst is
10 ms of traffic or 2,048 bytes, whichever is larger. Excess packets
are dropped. Other positive rates are ignored. More than 32 qualifying
rates leaves the last successful set in place.

The first matching policer wins: longest destination, then longest
source, then exact protocol and port. Port matches require an IPv4
header without options and fragment offset zero. Rate changes rebuild
the chain and reset its counters. Keep the IPv4 policer classifier on
this input reserved for arca. Output policing remains independent.

```bash
vtysh -c 'show bgp ipv4 flowspec json detail'
arca show interfaces ge-0/0/0
vppctl show policer
```

Look for `input/inet/@flowspec/` discard counters alongside the static
terms. In VPP, `arca:fs:` reports ingress policing and `arca:out:` output
policing. Check `conform` and `violate` for passed and dropped packets.
