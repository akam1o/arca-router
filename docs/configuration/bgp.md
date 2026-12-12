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
