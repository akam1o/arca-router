# arca-router Configuration Specification (v1.x)

This document specifies the configuration syntax and semantics for arca-router.

[日本語](SPEC.ja.md)

## Overview

arca-router uses Junos-like configuration syntax via `set` commands. Configuration is managed through:

1. **Unified daemon (`arca-routerd`)**: Manages the separate VPP and FRR services and hosts NETCONF, gRPC, Prometheus, Web UI, and SNMP.
2. **Interactive CLI (`arca`)**: Thin gRPC client for operational commands and candidate/running configuration workflow.
3. **NETCONF/SSH**: Remote configuration via NETCONF protocol (RFC 6241), built into the daemon and backed by the same datastore/engine.
4. **File bootstrap**: `/etc/arca-router/arca-router.conf` is used at startup only when the configured datastore has no running configuration.

### Configuration examples

- [Routing labs](docs/configuration/routing.md)
- [BGP lab](docs/configuration/bgp.md)

### Architecture

- **Struct-first config model**: Configuration is represented as Go structs (`internal/model.RouterConfig`), not text. Text format is just one serialization.
- **SQLite or etcd candidate/running datastore**: SQLite remains the single-node default; etcd can be selected for clustered deployments.
- **Diff-based engine**: The config engine (`internal/engine`) computes minimal diffs between running and candidate configs, applying only what changed.
- **Plugin-based southbound**: VPP and FRR are `engine.Plugin` implementations, each receiving only the relevant diff.
- **FRR apply**: arca-routerd writes `/etc/frr/frr.conf`, validates it with `vtysh --dryrun --inputfile`, and applies it with `frr-reload.py`. See [FRR Apply](#frr-apply-backend).
- **Startup re-apply**: At startup the persisted running configuration is re-applied to VPP and FRR, so a VPP restart or host reboot recovers interfaces, addresses, LCP pairs, and routes.
- **gRPC internal API**: `arca` communicates with the daemon via Unix socket gRPC (`api/v1/router.proto`, default `/run/arca-router/routerd.sock`).
- **2-phase commit**: Validate all plugins → apply all plugins → rollback on any failure.
- **Advanced configuration model**: Clustering, MPLS, VRRP, routing instances, class of service, and Web UI service settings are represented in the struct-first model and diff engine.
- **Cluster datastore selection**: `arca-routerd` and embedded NETCONF share the same SQLite or etcd datastore backend.
- **Observability**: Optional Prometheus `/metrics`, `/healthz`, Web UI dashboard with authenticated config validate/commit APIs, read-only SNMPv2c, and a packaged Grafana dashboard.

Only the current command names are part of this specification: `arca-routerd` and `arca`. Obsolete command entrypoints are not maintained.

> v1.x requires VPP 26.10. Before upgrading:
>
> 1. [Check compatibility](docs/operations/compatibility.md)
> 2. [Back up the configuration](docs/operations/maintenance.md)

---

## Table of Contents

1. [Configuration Syntax](#configuration-syntax)
2. [System Configuration](#system-configuration)
3. [Interface Configuration](#interface-configuration)
4. [Routing Options](#routing-options)
5. [Protocols](#protocols)
   - [BGP](#bgp-configuration)
   - [OSPF](#ospf-configuration)
   - [Static Routes](#static-routes)
6. [Policy Options](#policy-options)
   - [Prefix Lists](#prefix-lists)
   - [Policy Statements](#policy-statements)
7. [Advanced v0.6 Configuration](#advanced-v06-configuration)
8. [Overlay v0.8 Configuration](#overlay-v08-configuration)
9. [Security](#security)
   - [NETCONF Server](#netconf-server)
   - [User Management](#user-management)
   - [Rate Limiting](#rate-limiting)
10. [Configuration Workflow](#configuration-workflow)
11. [Examples](#examples)
12. [Runtime Options and Observability](#runtime-options-and-observability)
13. [Operational Commands](#operational-commands)
14. [Configuration Validation](#configuration-validation)
15. [Troubleshooting](#troubleshooting)
16. [References](#references)
17. [Version History](#version-history)

---

## Configuration Syntax

### General Format

All configuration commands use the Junos-like `set` syntax:

```
set <hierarchy-path> <value>
```

**Hierarchy Levels**:
- System-level: `set system ...`
- Interface-level: `set interfaces ...`
- Routing-level: `set routing-options ...`
- Protocol-level: `set protocols ...`
- Policy-level: `set policy-options ...`
- SNMP-level: `set snmp ...`
- Security-level: `set security ...`

**Comments**:
```
# This is a comment (line starting with #)
```

**Whitespace**: Multiple spaces/tabs are treated as single space

**Case Sensitivity**: Configuration keys are case-sensitive

<a id="syntax-compatibility"></a>
### Syntax Compatibility (pre-1.8)

Since v1.8.0 the statements below follow the Junos MX hierarchy. The earlier forms are still accepted by `set`, `delete`, `load` and the startup configuration file, and they are rewritten at input time: `show configuration`, `show | compare`, exports and the candidate always use the current syntax. The earlier forms are not offered by Tab completion or `?`, and `edit` does not navigate into them.

| Earlier form (still accepted) | Current form |
|---|---|
| `set security users user <name> role <admin\|operator\|read-only>` | `set system login user <name> class <super-user\|operator\|read-only>` |
| `set security users user <name> password <password>` | `set system login user <name> authentication plain-text-password-value <password>` (stored as `encrypted-password`) |
| `set security users user <name> ssh-key "<key>"` | `set system login user <name> authentication <ssh-ed25519\|ssh-ecdsa\|ssh-rsa> "<key>"` |
| `set security netconf ssh enabled true` | `set system services netconf ssh` |
| `set security netconf ssh enabled false` | `set system services netconf ssh disable` |
| `set security netconf ssh <listen-address\|port> <value>` | `set system services netconf ssh <listen-address\|port> <value>` |
| `set system services snmp enabled true` | `set snmp` |
| `set system services snmp enabled false` | `set snmp disable` |
| `set system services snmp community <community>` | `set snmp community <community> authorization read-only` |
| `set system services snmp <listen-address\|port> <value>` | `set snmp <listen-address\|port> <value>` |
| `set interfaces <name> ether-options 802.3ad <aeN>` | `set interfaces <name> gigether-options 802.3ad <aeN>` |
| `... static route <prefix> next-hop <addr> distance <n>` | `... static route <prefix> preference <n>` |
| `... static route <prefix> next-hop <addr> bfd [profile <p>] [source <addr>] [multi-hop]` | `... static route <prefix> bfd-liveness-detection [profile <p>] [local-address <addr>] [multihop]` |
| `... neighbor <addr> bfd [profile <p>]`, `... area <id> interface <name> bfd [profile <p>]` | `... bfd-liveness-detection [profile <p>]` |
| `set class-of-service forwarding-class <name> queue <n>` | `set class-of-service forwarding-classes class <name> queue-num <n>` |
| `set class-of-service traffic-control-profile <name> ...` | `set class-of-service traffic-control-profiles <name> ...` |

Differences in meaning:

- An earlier one-line static route (`route <prefix> next-hop <addr> distance <n> bfd ...`) replaces the whole route, as it did before. In the current syntax `next-hop`, `preference` and `bfd-liveness-detection` are independent statements, so setting one leaves the others in place.
- An earlier `system services snmp` statement other than `enabled true` does not enable SNMP, as before. In the current syntax any `snmp` statement enables the agent unless `snmp disable` is present.
- `encrypted-password` accepts only an Argon2id hash. A clear-text password is entered with `plain-text-password` (prompted) or `plain-text-password-value`, and is hashed when the statement is entered, so the candidate never holds the clear text.

The NETCONF XML and YANG data model (`models/arca-router.yang`) is unchanged.

<a id="junos-statement-forms"></a>
### Junos Forms of arca-router Statements

Some statements keep an arca-router form because one setting covers what Junos spreads over several. Since v1.8.0 their Junos form is accepted as well, under the same rules as the earlier forms above: it is rewritten at input time, and completion offers only the form on the right.

| Junos form (accepted) | Stored and displayed as |
|---|---|
| `set system max-configuration-rollbacks <0-49>` | `set system configuration-database max-configurations <N+1>` |
| `set routing-options validation group <name> session <address> port <port>` | `set protocols bgp rpki-cache <address>:<port>` |
| `set routing-options rib inet.0 static route <IPv4 prefix> ...` | `set routing-options static route <IPv4 prefix> ...` |
| `set routing-options rib inet6.0 static route <IPv6 prefix> ...` | `set routing-options static route <IPv6 prefix> ...` |
| `set interfaces <name> unit <n> family iso address <NET>` | `set protocols isis net <NET>` |
| `set firewall filter <name> ...` | `set firewall family inet filter <name> ...` |

Limits:

- `max-configuration-rollbacks` counts the rollback revisions and `max-configurations` also counts the active one, hence N+1.
- One RPKI cache and one IS-IS NET are kept. The validation group name is not stored, `port` is required and other session options are rejected.
- `rib` accepts `inet.0` and `inet6.0` with a prefix of that family. `delete routing-options rib <table> static` without a prefix is not rewritten.
- The interface named with `family iso` is not stored.

These statements have no Junos form, because the Junos statement has a different meaning or no equivalent exists:

| Statement | Reason |
|---|---|
| `protocols vrrp group <id> ...` | Junos configures VRRP under `interfaces ... address <a> vrrp-group <id>`, with group numbers per interface. An arca-router group number is router-wide and the group names its interface. |
| `policy-options ... from as-path <regex>`, `then community <value>` | Junos takes the name of an `as-path` or `community` object in this position. A regular expression or value there would be ambiguous. |
| `protocols ospf router-id`, `protocols ospf3 router-id` | arca-router extension. `routing-options router-id` is the Junos statement and is also supported. |
| `system services web-ui`, `system services prometheus`, `chassis cluster`, `protocols bfd`, `protocols evpn vni`, `protocols segment-routing`, `protocols bgp flowspec`, `forwarding-options nat44`, `nat64`, `ipfix`, `security rate-limit` | No Junos MX statement with the same meaning. |

---

## System Configuration

### Hostname

**Syntax**:
```
set system host-name <hostname>
```

**Parameters**:
- `<hostname>`: String (alphanumeric, hyphens allowed, 1-63 characters)

**Example**:
```
set system host-name arca-router-01
```

**Default**: `localhost`

---

## Interface Configuration

### Aggregation, tagged units and filters

Assign physical members with `gigether-options 802.3ad ae0` and configure
`aggregated-ether-options lacp active` or `passive` on `ae0`. At least one
partner must be active. Members cannot have units.
On a physical port or aggregate, `unit 7 vlan-id 20` selects VLAN 20 independently
of the unit number. Bind the unit with `set routing-instances BLUE interface ae0.7`.
Without a binding the unit uses the default routing table.

`firewall family <inet|inet6> filter NAME term TERM` accepts `from` matches
on source/destination CIDR, protocol and TCP/UDP ports. The first matching
term in declaration order decides `then accept` or `then discard`.
Attach with `family <inet|inet6> filter <input|output> NAME` on the unit.
Unmatched packets in that family are dropped. No connection state is tracked.
See the [complete configuration and replacement rules](docs/configuration/advanced.md).

### Interface Naming Convention

- `ge-X/Y/Z`: Gigabit Ethernet (1 GbE)
- `xe-X/Y/Z`: 10 Gigabit Ethernet (10 GbE)
- `et-X/Y/Z`: 100 Gigabit Ethernet (100 GbE)

Where:
- `X`: FPC (Flexible PIC Concentrator) slot
- `Y`: PIC (Physical Interface Card) slot
- `Z`: Port number

### Interface Description

**Syntax**:
```
set interfaces <name> description <text>
```

**Parameters**:
- `<name>`: Interface name (e.g., `ge-0/0/0`)
- `<text>`: Description string (any text)

**Example**:
```
set interfaces ge-0/0/0 description "WAN Uplink to ISP"
set interfaces ge-0/0/1 description "LAN Interface"
```

### Interface IP Address (IPv4)

**Syntax**:
```
set interfaces <name> unit <unit-number> family inet address <cidr>
```

**Parameters**:
- `<name>`: Interface name
- `<unit-number>`: Logical unit number (0-4095)
- `<cidr>`: IPv4 address in CIDR notation (e.g., `192.168.1.1/24`)

**Example**:
```
set interfaces ge-0/0/0 unit 0 family inet address 10.0.1.1/24
set interfaces ge-0/0/0 unit 100 family inet address 172.16.1.1/28
```

### Interface IP Address (IPv6)

**Syntax**:
```
set interfaces <name> unit <unit-number> family inet6 address <cidr>
```

**Parameters**:
- `<name>`: Interface name
- `<unit-number>`: Logical unit number (0-4095)
- `<cidr>`: IPv6 address in CIDR notation (e.g., `2001:db8::1/64`)

**Example**:
```
set interfaces ge-0/0/0 unit 0 family inet6 address 2001:db8:1::1/64
set interfaces ge-0/0/1 unit 0 family inet6 address 2001:db8:2::1/64
```

### Hardware Mapping

Interfaces are mapped to physical NICs via `/etc/arca-router/hardware.yaml`:

```yaml
interfaces:
  - name: "ge-0/0/0"
    pci: "0000:03:00.0"
    driver: "avf"          # Intel AVF driver
    description: "WAN Uplink"
  - name: "ge-0/0/1"
    pci: "0000:03:00.1"
    driver: "avf"
    description: "LAN Interface"
  - name: "ge-0/0/2"
    pci: "0000:00:07.0"
    driver: "af_packet"    # Kernel netdev (e.g. virtio NIC in a VM)
    description: "Lab link"
```

**Supported Drivers**:
- `avf`: Intel Adaptive Virtual Function (recommended for Intel NICs). The VF must be bound to `vfio-pci`; arca-routerd attaches it with VPP's device infrastructure and the `iavf` driver (`dev_attach` + `dev_create_port_if`), which ships in the `vpp-drivers` package on Debian. VPP 26.10 removed the former `avf` plugin.
- `rdma`: Mellanox RDMA-capable NICs
- `af_packet`: Attaches VPP to the kernel netdev of the NIC at the given PCI address (for example virtio NICs in VMs). arca-routerd sets the VPP L3 MTU to the host netdev MTU, uses the stable MAC `02:fe:<last 4 bytes of the host MAC>` for the VPP interface and its LCP tap, and disables ARP and IPv6 address generation on the host netdev. The host netdev must be dedicated to VPP; do not use the management NIC.

**Finding PCI Addresses**:
```
lspci | grep Ethernet
```

---

## Routing Options

### Autonomous System (AS) Number

**Syntax**:
```
set routing-options autonomous-system <asn>
```

**Parameters**:
- `<asn>`: AS number (1-4294967295)

**Example**:
```
set routing-options autonomous-system 65000
```

**Used by**: BGP

### Router ID

**Syntax**:
```
set routing-options router-id <ip-address>
```

**Parameters**:
- `<ip-address>`: IPv4 address (used as router identifier)

**Example**:
```
set routing-options router-id 10.0.1.1
```

**Used by**: BGP, OSPF

**Best Practice**: Use loopback or stable interface IP

### Static Routes

**Syntax**:
```
set routing-options static route <prefix> next-hop <ip-address>
set routing-options static route <prefix> preference <value>
set routing-options static route <prefix> bfd-liveness-detection
set routing-options static route <prefix> bfd-liveness-detection local-address <ip-address>
set routing-options static route <prefix> bfd-liveness-detection profile <profile-name>
set routing-options static route <prefix> bfd-liveness-detection multihop
```

**Parameters**:
- `<prefix>`: Destination network in CIDR notation
- `<ip-address>`: Next-hop router IP address
- `<value>`: Optional route preference (1-255, default: 1), applied as the FRR administrative distance

Each statement sets one property of the route, so changing the next hop keeps the preference and the BFD settings. A route takes one next hop. `preference` cannot be combined with `bfd-liveness-detection`.

**Examples**:
```
# Default route
set routing-options static route 0.0.0.0/0 next-hop 10.0.1.254

# Specific route with a custom preference
set routing-options static route 192.168.100.0/24 next-hop 192.168.1.254
set routing-options static route 192.168.100.0/24 preference 10
```

---

## Protocols

### BGP Configuration

#### BGP Group

**Syntax**:
```
set protocols bgp group <group-name> type <type>
```

**Parameters**:
- `<group-name>`: Group identifier (alphanumeric string)
- `<type>`: `internal` (IBGP) or `external` (EBGP)

**Example**:
```
set protocols bgp group IBGP type internal
set protocols bgp group EBGP type external
```

#### BGP Neighbor

**Syntax**:
```
set protocols bgp group <group-name> neighbor <ip-address> peer-as <asn>
set protocols bgp group <group-name> neighbor <ip-address> description <text>
set protocols bgp group <group-name> neighbor <ip-address> local-address <ip-address>
```

**Parameters**:
- `<group-name>`: BGP group name
- `<ip-address>`: Neighbor IP address
- `<asn>`: Neighbor AS number
- `<text>`: Description string
- `<local-address>`: Source IP for BGP session

**Examples**:
```
set protocols bgp group IBGP neighbor 10.0.1.2 peer-as 65001
set protocols bgp group IBGP neighbor 10.0.1.2 description "Internal BGP Peer"
set protocols bgp group IBGP neighbor 10.0.1.2 local-address 10.0.1.1

set protocols bgp group EBGP neighbor 10.0.2.2 peer-as 65002
set protocols bgp group EBGP neighbor 10.0.2.2 description "External BGP Peer - ISP"
```

#### BGP Policy Application

**Syntax**:
```
set protocols bgp group <group-name> import <policy-name>
set protocols bgp group <group-name> export <policy-name>
```

**Parameters**:
- `<policy-name>`: Name of policy-statement to apply

**Example**:
```
set protocols bgp group EBGP import DENY-PRIVATE
set protocols bgp group EBGP export ANNOUNCE-CUSTOMER
```

See [Policy Options](#policy-options) for policy configuration.

The generated FRR configuration includes `no bgp ebgp-requires-policy`, so routes are accepted and advertised without an import or export policy, matching Junos semantics. Export policy terms with `from protocol static`, `direct`, `ospf`, or `ospf3` generate the corresponding `redistribute` statements in the BGP address family. After BGP or policy changes are applied, arca-routerd soft-refreshes the BGP peers.

### OSPF Configuration

#### OSPF Router ID

**Syntax**:
```
set protocols ospf router-id <ip-address>
```

**Parameters**:
- `<ip-address>`: IPv4 address (OSPF router identifier)

**Example**:
```
set protocols ospf router-id 10.0.1.1
```

#### OSPF Area Interface

**Syntax**:
```
set protocols ospf area <area-id> interface <interface-name>
set protocols ospf area <area-id> interface <interface-name> passive
set protocols ospf area <area-id> interface <interface-name> metric <metric>
set protocols ospf area <area-id> interface <interface-name> priority <priority>
```

**Parameters**:
- `<area-id>`: OSPF area ID in dotted-decimal notation (e.g., `0.0.0.0`) or integer (e.g., `0`)
- `<interface-name>`: Interface name (e.g., `ge-0/0/0`)
- `passive`: Do not send OSPF hellos (optional)
- `<metric>`: Link metric (1-65535, optional)
- `<priority>`: DR election priority (0-255, optional)

**Examples**:
```
set protocols ospf area 0.0.0.0 interface ge-0/0/0
set protocols ospf area 0.0.0.0 interface ge-0/0/1 passive
set protocols ospf area 0.0.0.0 interface ge-0/0/1 metric 100
set protocols ospf area 0.0.0.0 interface ge-0/0/1 priority 1
```

### Static Routes

See [Routing Options - Static Routes](#static-routes)

---

## Policy Options

Policy options enable fine-grained control over route filtering, route manipulation, and traffic forwarding.

### Prefix Lists

Define sets of IP prefixes for matching in policy-statements.

**Syntax**:
```
set policy-options prefix-list <name> <prefix>
```

**Parameters**:
- `<name>`: Prefix-list identifier
- `<prefix>`: IP prefix in CIDR notation (IPv4 or IPv6)

**Examples**:
```
# IPv4 prefix-list
set policy-options prefix-list PRIVATE 10.0.0.0/8
set policy-options prefix-list PRIVATE 172.16.0.0/12
set policy-options prefix-list PRIVATE 192.168.0.0/16

# IPv6 prefix-list
set policy-options prefix-list PUBLIC-V6 2001:db8::/32
```

**Note**: If a prefix-list contains both IPv4 and IPv6 prefixes, it is split into `<name>` (IPv4) and `<name>-v6` (IPv6) when generating FRR configuration.

### Policy Statements

Define routing policies with match conditions and actions.

#### Match Conditions

**Syntax**:
```
set policy-options policy-statement <policy-name> term <term-name> from <condition> <value>
```

**Supported Conditions**:
- `prefix-list <name>`: Match routes in prefix-list
- `protocol <protocol>`: Match routes from protocol (`bgp`, `ospf`, `ospf3`, `static`, `connected`, `direct`, `kernel`, `rip`)
- `neighbor <ip>`: Match routes from specific BGP neighbor
- `as-path "<regex>"`: Match AS-path with regular expression

**Examples**:
```
set policy-options policy-statement DENY-PRIVATE term DENY from prefix-list PRIVATE
set policy-options policy-statement FILTER-BGP term MATCH from protocol bgp
set policy-options policy-statement FILTER-AS term MATCH from as-path ".*65001.*"
```

#### Actions

**Syntax**:
```
set policy-options policy-statement <policy-name> term <term-name> then <action> [value]
```

**Supported Actions**:
- `accept`: Accept the route (permit)
- `reject`: Reject the route (deny)
- `local-preference <value>`: Set BGP local-preference (0-4294967295)
- `community <community>`: Set BGP community (AS:value format)

**Examples**:
```
set policy-options policy-statement DENY-PRIVATE term DENY then reject
set policy-options policy-statement DENY-PRIVATE term ALLOW then accept

set policy-options policy-statement PREFER-CUSTOMER term CUSTOMER then local-preference 200
set policy-options policy-statement PREFER-CUSTOMER term CUSTOMER then accept

set policy-options policy-statement TAG-TRANSIT term TRANSIT then community 65000:100
set policy-options policy-statement TAG-TRANSIT term TRANSIT then accept
```

#### Complete Policy Example

```
# Define prefix-list
set policy-options prefix-list CUSTOMER 10.100.0.0/16

# Create policy with match and action
set policy-options policy-statement PREFER-CUSTOMER term CUSTOMER from prefix-list CUSTOMER
set policy-options policy-statement PREFER-CUSTOMER term CUSTOMER then local-preference 200
set policy-options policy-statement PREFER-CUSTOMER term CUSTOMER then accept

# Default term (always include)
set policy-options policy-statement PREFER-CUSTOMER term DEFAULT then accept

# Apply to BGP
set protocols bgp group external import PREFER-CUSTOMER
```

**Best Practice**: Always include a default term with `accept` or `reject` action.

---

<a id="advanced-v06-configuration"></a>
## Advanced v0.6 Configuration

The following hierarchies are part of the v0.6 management-plane model. Parser, serializer, validation, clone, conversion, diff, and candidate command replacement support are implemented. FRR VRRP application, VPP MPLS interface forwarding, VPP routing-instance table plumbing, FRR L3VPN import/export control, VPP class-of-service profile binding and operational visibility, NETCONF live interface state, and VPP queue placement telemetry are implemented.

Class-of-service bindings store the output profile name on the VPP interface. An explicit `policing-rate` and `burst-size` apply a single-rate policer, optionally marking conforming IP traffic with `mark-dscp`. VRRP and L3VPN control-plane configuration are applied through the generated FRR configuration.

MPLS, VRRP, OSPF, routing-instance, and class-of-service interface references must point to interfaces defined under `interfaces`. Unknown interface references fail validation before southbound apply. Routing-instance VPN import/export settings also fail validation before apply when required import/export targets, route distinguishers, or `routing-options autonomous-system` are missing.

### Prometheus Service

```
set system services prometheus enabled true
set system services prometheus listen-address 127.0.0.1
set system services prometheus port 9090
```

`listen-address` must be an IP address or `localhost`. When enabled without an explicit port, the daemon uses port `9090`.

### Web UI Service

```
set system services web-ui enabled true
set system services web-ui listen-address 127.0.0.1
set system services web-ui port 8080
```

`listen-address` must be a loopback address; commit rejects other addresses. The Web UI serves plaintext HTTP, so put a TLS reverse proxy in front of it for remote access. When enabled without an explicit port, the daemon uses port `8080`.

NETCONF, Prometheus metrics, the Web UI, and SNMP follow `system services` and `snmp` on every commit; no daemon restart is needed.

### SNMP Service

```
set snmp community <read-only-community> authorization read-only
set snmp listen-address 127.0.0.1
set snmp port 1161
```

The agent runs when the `snmp` stanza is present. `set snmp disable` keeps the settings and stops the agent; `delete snmp disable` starts it again. The agent answers read requests only, so `read-only` is the one authorization. `listen-address`, `port` and `disable` are arca-router extensions to the Junos `snmp` hierarchy.

`listen-address` must be an IP address or `localhost`. Without an explicit port, the daemon uses the standard UDP port `161`. SNMPv2c requires an explicit community when enabled, and the well-known default communities `public` and `private` are rejected.

### Multi-chassis and VRRP

```
set chassis cluster enabled true
set chassis cluster node node0 address 192.0.2.10
set chassis cluster node node0 priority 120
set chassis cluster sync etcd endpoint http://127.0.0.1:2379

set protocols vrrp group 10 interface ge-0/0/0
set protocols vrrp group 10 virtual-address 192.0.2.1
set protocols vrrp group 10 priority 110
set protocols vrrp group 10 preempt
```

When `chassis cluster` is enabled with `sync etcd endpoint` values, the daemon must be running with `--datastore-backend=etcd`, and the configured sync endpoints must match `--etcd-endpoints`. Commits that would leave a mismatched cluster sync configuration active fail validation.

When `--datastore-backend=etcd` is active, arca-routerd polls the etcd running configuration revision. If another chassis commits a newer running configuration, the daemon reloads the latest snapshot from etcd and applies it through the same engine and southbound plugins used by local commits. The sync loop only reacts to changes in the etcd `running/current` key revision, so a local commit that has updated the engine but has not yet persisted its new running revision is not overwritten by an older snapshot.

VRRP group IDs must be numeric and between `1` and `255`. VRRP priority must be between `1` and `254` when configured; omit it for default behavior. The configured VRRP interface must exist under `interfaces`.

Before applying FRR VRRP configuration, arca-routerd prepares the Linux state expected by FRR `vrrpd`: arca-owned macvlan interfaces named `arv4-<id>-<hash>` or `arv6-<id>-<hash>` are created on the LCP interface, assigned the RFC VRRP virtual MAC, configured with the virtual address as `/32` or `/128`, and brought up. The prepared interface names are persisted in `/var/lib/arca-router/vrrp-interfaces.json` so stale arca-owned macvlan interfaces can be removed after daemon restart. This requires `CAP_NET_ADMIN`, which is included in the packaged systemd unit.

arca-routerd reads FRR VRRP operational state through `vtysh -c "show vrrp json"`. Post-failover convergence is exposed as read-only status, including per-group FRR VRRP state in `/api/status` and the Web UI. HA convergence is considered configured when chassis clustering is enabled and at least one VRRP group exists. It is considered converged only when the cluster has at least two nodes, etcd cluster sync is configured and aligned with the daemon datastore, etcd config synchronization is healthy, every configured FRR VRRP group is observed in an active `Master` or `Backup` state, configured FRR BFD peers are observed and up, and VPP LCP reconciliation has run without errors or inconsistencies.

### MPLS and Routing Instances

Use `protocols isis` and `protocols ldp` for the IPv4 transport domain.
Dedicated `inet-vpn` and `inet6-vpn` iBGP groups exchange tenant routes.
See the [core and PE configuration](docs/configuration/advanced.md#mpls).

`protocols segment-routing` accepts a local IPv6 locator, local SIDs,
MPLS label actions, named policies and destination steering entries.
Each policy supplies one ordered list of 2–16 labels or 1–4 SIDs.
See the [Segment Routing example](docs/configuration/advanced.md#segment-routing).

```
set protocols mpls interface ge-0/0/0

set routing-options autonomous-system 65000
set routing-instances BLUE instance-type vrf
set routing-instances BLUE route-distinguisher 65000:100
set routing-instances BLUE vrf-target target:65000:100
set routing-instances BLUE vrf-target import target:65000:101
set routing-instances BLUE vrf-target export target:65000:102
set routing-instances BLUE vrf-import BLUE-IN
set routing-instances BLUE vrf-export BLUE-OUT
set routing-instances BLUE interface ge-0/0/1
```

Only `instance-type vrf` is accepted in v0.6. Route distinguishers use `<asn>:<number>`. Shared and directional VRF targets use `target:<asn>:<number>`; bare `vrf-target` applies to both import and export, while `vrf-target import` and `vrf-target export` add direction-specific extended-community targets. `vrf-import` and `vrf-export` reference configured `policy-options policy-statement` names and may be repeated to build ordered policy chains.

`protocols mpls interface` enables MPLS forwarding on the corresponding managed VPP interface; the VPP MPLS table 0 is created automatically. Removing the stanza disables MPLS forwarding before the interface is removed from VPP. MPLS and routing-instance interface references must resolve to configured interfaces.

For VPP dataplane plumbing, each routing instance gets IPv4 and IPv6 FIB tables. When `route-distinguisher <asn>:<number>` is configured, `<number>` is used as the deterministic VPP table ID; otherwise arca-router derives a stable non-zero table ID from the routing-instance name. Interfaces listed under the routing instance are rebound to those tables, and configured addresses are removed and restored around table changes so existing addresses move with the binding. Live interface state reports the bound IPv4 and IPv6 VPP table IDs for operator verification. The internal gRPC state API, NETCONF `<get>` `state/routing-instances`, and `arca show routing-instances [name]` summarize routing-instance table IDs, interfaces, targets, and import/export policy chains from the same deterministic table plan.

For Linux and FRR, arca-routerd creates a Linux VRF device named after each routing instance with the instance's VPP table ID, enslaves the instance's LCP taps to it, and removes the device when the instance is deleted. FRR learns the VRF from the kernel.

For FRR control-plane plumbing, routing instances render FRR VRF entries and per-VRF BGP VPN import/export configuration. Bare `vrf-target` applies to both `rt vpn import` and `rt vpn export`; directional targets apply only to their direction. Export requires `route-distinguisher` and automatically enables `label vpn export auto`. `vrf-import` and `vrf-export` are applied as `route-map vpn import` and `route-map vpn export`; when multiple policies are configured, arca-router generates an ordered synthetic route-map for FRR's single route-map slot.

### Class of Service

```
set class-of-service forwarding-classes class expedited-forwarding queue-num 5
set class-of-service traffic-control-profiles WAN shaping-rate 1000000000
set class-of-service traffic-control-profiles WAN scheduler-map WAN-SCHED
set class-of-service interfaces ge-0/0/0 output-traffic-control-profile WAN
```

Forwarding class queues must be between `0` and `7`. Interface bindings must reference an existing traffic-control profile and a configured interface.

`arca show class-of-service` exposes running forwarding classes, traffic-control profiles, interface bindings and capability diagnostics. The VPP 26.10 backend detects the policer API at initialization. Untagged routed physical ports use independent output policers with exclusive use of the VPP policer pool. Alternatively, `af_packet` with `qdisc: true` supports the fixed `linux-htb-ef` map or `linux-htb` with `priority-dscp`, `priority-rate` and `default-rate`. Linux shapes VPP egress and gives the matching IPv4/IPv6 class first access to spare capacity. Other scheduler maps remain `intent-only`. `output-policing` and `linux-htb` describe committed bindings, not live attachment queries. Read counters with `vppctl show policer` or `tc -s qdisc show dev <netdev>`.

`forwarding-options ipfix` manages the default VPP exporter over IPv4 and selects `inet`, `inet6` or `dual` per untagged ingress port. The collector-side command `arca show top-talkers` groups fixed-width IPFIX delta records by observation domain, ingress, VRF and source. See the [configuration guide](docs/configuration/advanced.md#ipfix-top-talkers).

---

<a id="overlay-v08-configuration"></a>
## Overlay v0.8 Configuration

The v0.8 management-plane model includes EVPN/VXLAN VNI intent. Parser, serializer, validation, clone, conversion, diff, NETCONF XML/YANG coverage, and the `/overlays/evpn` structured telemetry path are implemented for L2 and L3 VNIs. FRR EVPN control-plane generation is implemented in the generated FRR configuration: arca-router renders global BGP `l2vpn evpn` with `advertise-all-vni`, explicit L2 VNI route-targets, L3 VNI VRF bindings, and per-VRF EVPN route-targets. VPP VXLAN dataplane apply supports L2 and L3 VNIs with multicast VXLAN or unicast remote VTEPs. For L2 VNIs, the VPP southbound creates a bridge domain using the VNI as the bridge ID, creates the VXLAN tunnel, brings the tunnel interface up, and attaches it to the bridge domain. For L3 VNIs, it creates an L3 VXLAN tunnel, binds the tunnel interface to the routing-instance IPv4/IPv6 table, and deletes stale routing-instance tables only after dependent tunnels are removed.

```
set protocols evpn vni 10010 type l2
set protocols evpn vni 10010 bridge-domain BD-10
set protocols evpn vni 10010 vlan-id 10
set protocols evpn vni 10010 route-distinguisher 65000:10010
set protocols evpn vni 10010 vrf-target target:65000:10010
set protocols evpn vni 10010 vrf-target import target:65000:10011
set protocols evpn vni 10010 vrf-target export target:65000:10012
set protocols evpn vni 10010 source-interface ge-0/0/0
set protocols evpn vni 10010 source-address 192.0.2.1
set protocols evpn vni 10010 multicast-group 239.0.0.10

set protocols evpn vni 20010 type l3
set protocols evpn vni 20010 routing-instance BLUE
set protocols evpn vni 20010 source-interface ge-0/0/0
set protocols evpn vni 20010 remote-vtep 198.51.100.20
```

VNI values must be between `1` and `16777215`. `type l2` requires `bridge-domain` and may include `vlan-id`; `type l3` requires `routing-instance` and must reference a configured routing instance. Route distinguishers use `<asn>:<number>`, route targets use `target:<asn>:<number>`, source interfaces must reference configured interfaces, multicast groups must be valid multicast IPv4 or IPv6 addresses, and remote VTEPs must be valid unicast IPv4 or IPv6 addresses. `multicast-group` and `remote-vtep` are mutually exclusive. All VNIs require `source-interface`. Static VNIs also require either `multicast-group` or `remote-vtep`; `source-address` may be omitted when it can be derived from a configured source-interface address in the same address family as the VXLAN destination. Static L3 VNIs use the referenced routing-instance table for VXLAN encapsulation and tunnel interface table binding. FRR EVPN generation currently maps route-target intent; FRR derives EVPN route distinguishers from local EVPN state.

**Dynamic VNIs**: Omit both static endpoints and specify an IPv4 `source-address` to synchronize the VNI automatically. On a dynamic L2 VNI the daemon imports VTEPs and MACs from zebra. Set `access-interface` to a port without logical units to provision the Linux VNI, attach the VPP port and advertise learned local MACs with timed duplicate suppression. Otherwise supply the kernel VNI externally.

**Tagged access (v0.14)**: Without `vlan-id`, the entire access port belongs to one untagged VNI. On a trunk, specify `vlan-id` for 802.1Q or add `inner-vlan-id` for QinQ (outer 802.1ad, inner 802.1Q). Each ID must be 1–4094. Each tag stack must be unique per port. Ingress tags are local to the access circuit and are not carried inside VXLAN.

Pair dynamic L2 and L3 VNIs using the same `routing-instance` and IPv4 VTEP. Setting `gateway-address` on the access VNI provisions kernel VNIs, VPP BVIs and Type 5 network statements. Add `gateway-address-v6` for dual stack. The worker manages remote router MACs and equal-cost paths per tenant. Without a gateway, an L3 VNI imports IPv4 routes from an externally provisioned Linux VNI. See the [EVPN lab](docs/development/vxlan-lab.md).

---

## Security

### NETCONF Server

#### NETCONF Port

**Syntax**:
```
set system services netconf ssh
set system services netconf ssh listen-address <address>
set system services netconf ssh port <port>
set system services netconf ssh disable
```

**Parameters**:
- `<address>`: IP address or `localhost` to bind (default: `127.0.0.1`)
- `<port>`: TCP port number (1-65535, default: 830)
- `disable`: keeps the settings and stops the server

The embedded NETCONF/SSH server runs when the `system services netconf ssh` stanza is present. `listen-address` and `disable` are arca-router extensions to the Junos hierarchy.

**Example**:
```
set system services netconf ssh port 830
```

**Note**: The NETCONF server is built into `arca-routerd`. When `--netconf-listen` is omitted, NETCONF remains disabled until `system services netconf ssh` is configured. It binds to `127.0.0.1:830` by default unless `listen-address` or `port` is configured. `--netconf-listen` remains the explicit runtime override and enables NETCONF for that daemon process.

NETCONF XML get-config/edit-config supports the v0.6 management-plane model for `system services`, `chassis cluster`, `protocols mpls`, `protocols vrrp`, `routing-instances`, `class-of-service`, the v0.8 `protocols evpn` VNI intent model, and non-sensitive `security netconf` / `security rate-limit` settings. Security user secrets are intentionally not emitted in NETCONF XML replies.

NETCONF `<get>` returns config-derived system/routing state and, when arca-routerd can collect VPP state, live managed interface admin/oper status, physical address, bound `qos-profile`, VPP table bindings (`ipv4-table-id`, `ipv6-table-id`), counters (`rx-packets`, `tx-packets`, `rx-bytes`, `tx-bytes`, `rx-errors`, `tx-errors`, `drops`), and VPP RX/TX queue placement. If live collection fails, interface output falls back to configured addresses with unknown operational status.

The internal gRPC interface state API and `arca show interfaces` use the same managed VPP interface state source, so interface filters use configured names such as `ge-0/0/0` and expose the same bound QoS profile, VPP table binding, packet counters, and queue placement summary for local operators. The internal gRPC class-of-service API, `arca show class-of-service`, and the `/class-of-service` telemetry path expose the same VPP QoS capability diagnostics used by the Web/NMS status API.

The internal gRPC route state API reads FRR JSON route output for both IPv4 and IPv6 tables and returns structured route entries with prefix, next-hop, protocol, metric, interface, and active-path status. Prefix filters must be valid CIDR prefixes; protocol filters accept the FRR protocol names used by the route table, with `ospf3` normalized to `ospf6`.

The internal gRPC BGP neighbor state API reads FRR JSON summary output and returns structured peer address, remote AS, state, uptime, received-prefix, and sent-prefix counters. When FRR reports the same peer under multiple address families, arca-router returns one peer entry with prefix counters combined and the longest observed uptime.

The internal gRPC OSPF neighbor state API reads FRR JSON neighbor output for OSPFv2 and OSPFv3 and returns structured router ID, neighbor address, interface, state, role, priority, dead timer, and uptime fields.

NETCONF `<get>` exposes the same live route table state under `state/routes`, BGP neighbor state under `state/protocols/bgp`, and OSPFv2/OSPFv3 neighbor state under `state/protocols/ospf` and `state/protocols/ospf3`, using the FRR JSON operational readers shared with the internal gRPC state APIs.

The internal gRPC routing-instance state API returns running routing-instance intent with deterministic IPv4/IPv6 VPP table IDs, interface bindings, import/export targets, and import/export policy chains.

The internal gRPC BFD state API returns arca-routerd's cached FRR BFD convergence snapshot, including configured/observed/up/down peer counts, aggregate session-down and RX-fail counters, per-peer state, diagnostics, and convergence issues.

NETCONF `<get>` exposes the same cached BFD operational state under `state/protocols/bfd`, including aggregate counters, per-peer diagnostics, convergence issues, and the last collection error.

The CLI exposes the cached BFD snapshot through `arca show bfd status`. Raw FRR BFD output remains available through `arca show bfd`, `arca show bfd brief`, `arca show bfd counters`, and `arca show bfd peer <ip> [counters]`.

The server hello advertises the arca-router YANG module capability as `urn:arca:router:config:1.0?module=arca-router&revision=2025-12-27`.

### User Management

#### Create User

**Syntax**:
```
set system login user <username> class <class>
set system login user <username> authentication plain-text-password
set system login user <username> authentication plain-text-password-value <password>
set system login user <username> authentication encrypted-password "<hash>"
```

**Parameters**:
- `<username>`: Username (alphanumeric, 3-32 characters)
- `<class>`: Login class (`super-user`, `operator`, `read-only`)
- `<password>`: Optional password (recommended: 8+ characters); if omitted, the user can authenticate using an SSH public key only (key-only user)
- `<hash>`: argon2id password hash, as shown by `show configuration`

In the interactive CLI, `plain-text-password` prompts for the password twice without echoing it. `plain-text-password-value` takes the password on the command line, for scripts. Either way the candidate and the running configuration hold only the argon2id hash, written as `encrypted-password`. `encrypted-password` accepts nothing but such a hash.

**Login classes**:
- `super-user`: Full access (all NETCONF operations including `kill-session`). This is the `admin` role of the RBAC guide and of API responses.
- `operator`: Configuration management (edit, commit, lock, unlock)
- `read-only`: View-only access (get-config, get, close-session)

Users configured under `system login` are synced into the NETCONF user database on commit; users created with `tools/netconf-userdb` are kept. A NETCONF `<commit>` keeps the session's candidate lock, so `<unlock>` after `<commit>` succeeds.

**Examples**:
```
# Create admin user
set system login user alice authentication plain-text-password-value SuperSecret123
set system login user alice class super-user

# Create operator user
set system login user bob authentication plain-text-password-value Operator456
set system login user bob class operator

# Create read-only user
set system login user monitor authentication plain-text-password-value ReadOnly789
set system login user monitor class read-only
```

**Best Practice**: Use strong passwords and follow least-privilege principle.

#### SSH Public Key Authentication

**Syntax**:
```
set system login user <username> authentication <ssh-ed25519|ssh-ecdsa|ssh-rsa> "<public-key>"
```

**Parameters**:
- `<public-key>`: SSH public key in OpenSSH format. The statement must name the type of the key. A user has one public key.

**Example**:
```
set system login user alice authentication ssh-rsa "ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAABAQ... alice@workstation"
```

**Note**: Public key authentication is preferred over password authentication for automated systems.

### Rate Limiting

**Syntax**:
```
set security rate-limit per-ip <limit>
set security rate-limit per-user <limit>
```

**Parameters**:
- `<limit>`: Maximum requests per second (1-1000)

**Example**:
```
set security rate-limit per-ip 10
set security rate-limit per-user 20
```

**Default**:
- Per-IP: 10 requests/second
- Per-user: 20 requests/second

---

## Configuration Workflow

### File-based Configuration

The file at `/etc/arca-router/arca-router.conf` is a bootstrap source. On startup, `arca-routerd` first attempts to load the current running configuration from the configured datastore. If no running configuration exists, it parses the file, applies it through the engine, and persists it to the datastore.

1. Edit `/etc/arca-router/arca-router.conf` before the first daemon start, or after intentionally clearing the datastore.
2. Start or restart daemon: `sudo systemctl restart arca-routerd`
3. Verify: `sudo journalctl -u arca-routerd -n 50`

After the datastore is initialized, use `arca` or NETCONF for normal configuration changes.

For clustered deployments, use the etcd datastore backend:

```bash
arca-routerd \
  --datastore-backend=etcd \
  --etcd-endpoints=https://etcd1:2379,https://etcd2:2379,https://etcd3:2379 \
  --etcd-prefix=/arca-router/
```

If `chassis cluster sync etcd endpoint` is configured, those endpoints must match the daemon's `--etcd-endpoints`; otherwise startup or commit validation fails before the configuration is accepted.

### NETCONF Configuration

NETCONF edits use the same candidate/running datastore and engine as `arca`.

1. Connect via NETCONF client:
   ```bash
   netconf-console --host 192.168.1.1 --port 830 --user alice --password xxx
   ```

2. Edit candidate configuration:
   ```xml
   <rpc message-id="101" xmlns="urn:ietf:params:xml:ns:netconf:base:1.0">
     <edit-config>
       <target><candidate/></target>
       <config>
         <system xmlns="urn:arca:router:config:1.0">
           <host-name>new-hostname</host-name>
         </system>
       </config>
     </edit-config>
   </rpc>
   ```

3. Validate and commit:
   ```xml
   <rpc message-id="102"><validate><source><candidate/></source></validate></rpc>
   <rpc message-id="103"><commit/></rpc>
   ```

### Interactive CLI Configuration

`arca` talks to `arca-routerd` over the Unix socket gRPC API. The default socket is `/run/arca-router/routerd.sock`; use `arca -socket <path>` when the daemon is started with a custom `--grpc-socket`.

1. Enter configuration mode:
   ```text
   $ arca
   admin@router> configure
   Entering configuration mode

   [edit]
   admin@router#
   ```

   The prompt is `user@host>` in operational mode and `user@host#` in
   configuration mode. The current hierarchy level is printed on its own line
   above the configuration prompt.

2. Make changes:
   ```text
   [edit]
   admin@router# set system host-name router-new

   [edit]
   admin@router# edit interfaces ge-0/0/0 unit 0

   [edit interfaces ge-0/0/0 unit 0]
   admin@router# set family inet address 10.0.2.1/24

   [edit interfaces ge-0/0/0 unit 0]
   admin@router# show
   set interfaces ge-0/0/0 unit 0 family inet address 10.0.2.1/24

   [edit interfaces ge-0/0/0 unit 0]
   admin@router# top
   ```

   `set`, `delete` and `show` apply to the current level. `up` leaves one
   complete level (`unit 0`, then `ge-0/0/0`), `up <levels>` leaves several, and
   `exit` returns to the level `edit` was entered from.

3. View changes:
   ```text
   admin@router# show | compare
   ```

4. Validate and commit:
   ```text
   admin@router# commit check
   admin@router# commit
   admin@router# exit
   Exiting configuration mode
   ```

   At the top level `exit` leaves configuration mode; `exit configuration-mode`
   does so from any level. Leaving releases the configuration lock and discards
   uncommitted candidate changes, so the CLI asks for confirmation when there
   are any.

Keywords may be shortened to a unique prefix (`sh conf`, `comm ch`). Tab
completes the current word and `?` lists what may follow without waiting for
Enter; both follow the current mode and hierarchy level. Double-quote a value
that contains a literal `?`.

Supported configuration mode commands:

```
set <config>              Add or modify configuration at this level
delete <config>           Delete configuration by prefix at this level
show [<path>]             Show candidate configuration at this level
show | compare            Show candidate vs running diff
commit                    Commit candidate configuration
commit check              Validate without committing
commit and-quit           Commit and exit configuration mode
commit comment <msg>      Commit with custom message
rollback <N>              Load the configuration N commits back into the candidate
discard-changes           Discard candidate changes
show history [N]          Show commit history
edit <path>               Enter a hierarchy level
up [<levels>]             Move up one or more hierarchy levels
top                       Return to the top hierarchy
exit                      Leave this level, or configuration mode at the top
exit configuration-mode   Leave configuration mode from any level
run <command>             Run an operational command
```

In operational mode, `show configuration [<path>]` shows one hierarchy of the
running configuration, as in `show configuration protocols bgp`.

### Rollback Configuration

**NETCONF**:
```xml
<rpc message-id="104"><discard-changes/></rpc>
```

**Interactive CLI**:
```
[edit]
admin@router# rollback 1
admin@router# commit
```

As in Junos, `rollback <N>` replaces the candidate with the configuration N commits back and leaves the running configuration unchanged. Review with `show | compare` and `commit check`, then `commit` to apply it. `rollback` and `rollback 0` are equivalent to `discard-changes`.

Up to v1.7, `rollback <N>` for N > 0 applied the revision immediately. Scripts that relied on this must add `commit`. `rollback load <N>`, the v1.7 command for loading into the candidate, is still accepted and does the same as `rollback <N>`.

**File-based**:
```
# Restore from backup
sudo cp /etc/arca-router/arca-router.conf.backup /etc/arca-router/arca-router.conf
sudo systemctl restart arca-routerd
```

---

## Examples

### Example 1: Basic Router with BGP

```
# System configuration
set system host-name edge-router-01

# Interface configuration
set interfaces ge-0/0/0 description "WAN Uplink"
set interfaces ge-0/0/0 unit 0 family inet address 198.51.100.1/30
set interfaces ge-0/0/1 description "LAN Interface"
set interfaces ge-0/0/1 unit 0 family inet address 192.168.1.1/24

# Routing options
set routing-options autonomous-system 65000
set routing-options router-id 198.51.100.1

# BGP configuration
set protocols bgp group external type external
set protocols bgp group external neighbor 198.51.100.2 peer-as 65001
set protocols bgp group external neighbor 198.51.100.2 description "ISP Router"

# Static default route
set routing-options static route 0.0.0.0/0 next-hop 198.51.100.2
```

### Example 2: Router with OSPF and Policy

```
# System configuration
set system host-name core-router-01

# Interface configuration
set interfaces ge-0/0/0 description "Core Link"
set interfaces ge-0/0/0 unit 0 family inet address 10.0.1.1/24
set interfaces ge-0/0/1 description "LAN Interface"
set interfaces ge-0/0/1 unit 0 family inet address 192.168.1.1/24

# Routing options
set routing-options router-id 10.0.1.1

# OSPF configuration
set protocols ospf router-id 10.0.1.1
set protocols ospf area 0.0.0.0 interface ge-0/0/0
set protocols ospf area 0.0.0.0 interface ge-0/0/1 passive

# Policy: Deny private prefixes
set policy-options prefix-list PRIVATE 10.0.0.0/8
set policy-options prefix-list PRIVATE 172.16.0.0/12
set policy-options prefix-list PRIVATE 192.168.0.0/16

set policy-options policy-statement DENY-PRIVATE term DENY from prefix-list PRIVATE
set policy-options policy-statement DENY-PRIVATE term DENY then reject

set policy-options policy-statement DENY-PRIVATE term ALLOW then accept
```

### Example 3: Multi-protocol Router with Security

```
# System configuration
set system host-name mpls-pe-router-01

# Interface configuration
set interfaces ge-0/0/0 description "WAN Uplink"
set interfaces ge-0/0/0 unit 0 family inet address 198.51.100.1/30
set interfaces ge-0/0/0 unit 0 family inet6 address 2001:db8:1::1/64

set interfaces ge-0/0/1 description "LAN Interface"
set interfaces ge-0/0/1 unit 0 family inet address 192.168.1.1/24
set interfaces ge-0/0/1 unit 0 family inet6 address 2001:db8:2::1/64

# Routing options
set routing-options autonomous-system 65000
set routing-options router-id 198.51.100.1

# BGP configuration (IPv4 and IPv6)
set protocols bgp group external type external
set protocols bgp group external neighbor 198.51.100.2 peer-as 65001
set protocols bgp group external neighbor 198.51.100.2 description "ISP Router - IPv4"
set protocols bgp group external neighbor 2001:db8:1::2 peer-as 65001
set protocols bgp group external neighbor 2001:db8:1::2 description "ISP Router - IPv6"

# OSPF configuration
set protocols ospf router-id 198.51.100.1
set protocols ospf area 0.0.0.0 interface ge-0/0/1 passive

# Security configuration
set system services netconf ssh port 830

set system login user admin authentication plain-text-password-value AdminPass123
set system login user admin class super-user

set system login user operator authentication plain-text-password-value OpPass456
set system login user operator class operator

set security rate-limit per-ip 10
set security rate-limit per-user 20
```

---

## Runtime Options and Observability

### arca-routerd Runtime Options

The packaged service runs `/usr/sbin/arca-routerd`. The source build produces `build/bin/arca-routerd`.

Common options:

```
--config <path>            Bootstrap config file (default: /etc/arca-router/arca-router.conf)
--hardware <path>          Hardware mapping file (default: /etc/arca-router/hardware.yaml)
--datastore <path>         SQLite datastore (default: /var/lib/arca-router/config.db)
--datastore-backend <mode> Configuration datastore backend: sqlite or etcd (default: sqlite)
--etcd-endpoints <list>    Comma-separated etcd endpoints for --datastore-backend=etcd
--etcd-prefix <prefix>     etcd key prefix (default: /arca-router/)
--etcd-timeout <duration>  etcd connection and operation timeout (default: 5s)
--etcd-username <value>    etcd username
--etcd-password <value>    etcd password
--etcd-cert <path>         etcd TLS client certificate
--etcd-key <path>          etcd TLS client key
--etcd-ca <path>           etcd TLS CA certificate
--grpc-socket <path>       Internal gRPC Unix socket (default: /run/arca-router/routerd.sock)
--grpc-listen <addr>       TCP/TLS gRPC listen address
--grpc-tls-cert <path>     gRPC server TLS certificate
--grpc-tls-key <path>      gRPC server TLS private key
--grpc-client-ca <path>    CA certificate for verifying gRPC client certificates
--grpc-client-identity <value>
                           Comma-separated allowed gRPC client certificate identities
--grpc-client-role <value> Comma-separated gRPC client certificate identity=role mappings
--netconf-listen <addr>    NETCONF/SSH listen address; overrides system services netconf ssh listen-address/port and enables NETCONF
--host-key <path>          NETCONF SSH host key path
--user-db <path>           NETCONF user database path
--frr-apply-mode <mode>    Deprecated: `file` is accepted for compatibility; `transactional` is rejected
--metrics-listen <addr>    Prometheus listen address; overrides system services prometheus config
--web-listen <addr>        Web UI listen address; overrides system services web-ui config
--web-api-token-file <path>
                           Web/NMS API token file (name:role:token or name:role:sha256:<hex>[:not-after=<RFC3339>])
--snmp-listen <addr>       SNMPv2c UDP listen address; disabled when empty
--snmp-community <value>   SNMPv2c read-only community; overrides snmp community; required when SNMP is enabled
--mock-vpp                 Use mock VPP client for tests
```

### FRR Apply Backend

arca-routerd writes the generated FRR configuration to `/etc/frr/frr.conf`, validates it with `vtysh --dryrun --inputfile`, and applies it with `frr-reload.py --stdout --rundir <tmp> --reload`. If `frr-reload.py` is not installed, it falls back to `vtysh -f /etc/frr/frr.conf`. Use FRR 8.4 or later. Debian provides `frr-reload.py` in `frr-pythontools`.

The packaged systemd unit runs the service with `SupplementaryGroups=vpp frrvty frr` and `/etc/frr` in `ReadWritePaths`. The package post-install script adds `arca-router` to these groups, sets `/etc/frr` to `0770 frr:frr` with `dpkg-statoverride`, and sets `/etc/frr/frr.conf` to group `frr`, mode `0660`.

The standard FRR daemon set for arca-router is `bgpd`, `ospfd`, `ospf6d`, `zebra`, `staticd`, `vrrpd`, and `bfdd`. `mgmtd` is not used and does not need to be enabled.

`--frr-apply-mode` is deprecated. The former `transactional` backend, which applied changes through the FRR mgmtd candidate datastore, was removed in v0.11: FRR mgmtd in every release up to 10.3 manages only staticd, zebra, and RIP, so it cannot apply BGP, OSPF, BFD, or VRRP.

### Prometheus and Health

Start the metrics endpoint with:

```bash
arca-routerd --metrics-listen=:9090
```

It can also be enabled from running configuration:

```
set system services prometheus enabled true
set system services prometheus listen-address 127.0.0.1
set system services prometheus port 9090
```

Endpoints:

- `GET /metrics`
- `GET /healthz`

The metrics endpoint exports daemon uptime, running config version, NETCONF counters, config sync gauges for etcd health and running revision, cluster sync gauges for enabled state, node count, etcd sync configuration, datastore alignment, EVPN/VXLAN overlay intent gauges for configured state and VNI counts, FRR VRRP operational gauges, HA convergence gauges, class-of-service intent and VPP QoS capability gauges, and VPP LCP reconciliation gauges for pair count, inconsistency count, check failures, and latest check timestamp.

The packaged Grafana dashboard is installed at:

```
/usr/share/arca-router/grafana/arca-routerd-dashboard.json
```

It includes daemon, NETCONF, config sync, HA, FRR VRRP, EVPN/VXLAN overlay intent, class-of-service intent and VPP QoS capability, and VPP LCP panels backed by the Prometheus metrics endpoint.

### gRPC Telemetry Stream

The internal Unix socket gRPC API includes `TelemetryService.GetTelemetryCatalog` for stream discovery and `TelemetryService.SubscribeTelemetry` for structured streaming telemetry. The catalog returns the event schema version, payload encoding, default paths, default/min/max sample interval hints in milliseconds, supported paths, descriptions, cardinality hints, per-path payload schema IDs, accepted path aliases, and default membership. `GetTelemetryCatalog` accepts repeated path, cardinality, payload schema, and payload encoding filters, plus a default-only filter, so collectors can discover only the paths or path classes they plan to subscribe to; path filters match canonical paths or advertised aliases such as `/evpn`. Events use the `arca.telemetry.v1` envelope with `sequence`, `timestamp`, `path`, `cardinality`, `payload_schema`, `event_type`, `encoding`, `json_payload`, and `payload_bytes`; payloads are JSON. Subscriptions can select paths, set a sample interval, or request a one-shot snapshot. Empty path selection defaults to `/system` and `/config/running`.

Supported paths are `/system`, `/config/running`, `/interfaces`, `/routes`, `/routing/bgp/neighbors`, `/routing/ospf/neighbors`, `/routing/ospf3/neighbors`, `/routing-instances`, `/overlays/evpn`, `/class-of-service`, `/bfd`, `/lcp`, and `/ha`. The server writes events synchronously to the gRPC stream, so gRPC flow control provides the backpressure boundary and the daemon does not keep unbounded per-subscriber event buffers.

Local operators can inspect the same stream with `arca show telemetry path /system path /interfaces`; the CLI prints one JSON envelope per line. `interval <duration>` and `count <events>` request a sampled stream for a bounded number of events, for example `arca show telemetry path /routes interval 5s count 3`. `arca show telemetry paths` prints the local telemetry path catalog with default/min/max sample interval hints, cardinality hints, payload schema IDs, default membership, and descriptions before operators subscribe to high-cardinality paths, and does not require a daemon connection. It accepts `default`, `path <path-or-alias>`, `cardinality <hint>`, `payload-schema <id>`, and `encoding <encoding>` catalog filters, for example `arca show telemetry paths default` or `arca show telemetry paths encoding json`. `arca show telemetry paths live` queries `TelemetryService.GetTelemetryCatalog` to show the connected daemon's advertised catalog and pushes the same filters into the RPC, for example `arca show telemetry paths live cardinality per-route`.

For external NMS polling, the Web API exposes `GET /api/nms/v1/status`. The response is a stable JSON envelope with `schema_version` set to `arca.nms.operational.v1`, `generated_at`, `resource`, and `data`. The `data` object contains the same read-only operational status as `/api/status`, including build metadata, config version, datastore state, config sync, HA, CoS, FRR, VPP LCP, and NETCONF counters.

The Web API also exposes `GET /api/nms/v1/telemetry/paths` for collector discovery. The response is a stable JSON envelope with `schema_version` set to `arca.nms.telemetry-catalog.v1`, `generated_at`, `event_schema_version`, `encoding`, `default_paths`, default/min/max sample interval hints in milliseconds, filtered `path_count`, and the ordered telemetry `paths` catalog with descriptions, cardinality hints, payload schema IDs, accepted aliases, and default membership. Repeated `path`, `cardinality`, `payload_schema`, and `encoding` query parameters filter the returned catalog; `default=true` returns only default subscription paths. `path` values match canonical paths or advertised aliases. For example, `?path=/evpn` returns the EVPN path and `?cardinality=per-route&payload_schema=arca.telemetry.routes.v1&encoding=json` returns JSON route snapshots.

Collectors that need stable payload field metadata can call `GET /api/nms/v1/telemetry/schemas`. The response is a stable JSON envelope with `schema_version` set to `arca.nms.telemetry-schemas.v1`, `generated_at`, `event_schema_version`, `encoding`, `default_paths`, default/min/max sample interval hints in milliseconds, filtered `schema_count`, and ordered `schemas` entries for each telemetry path. Each schema entry repeats the path description, cardinality hint, payload schema ID, accepted aliases, default membership, and the stable top-level JSON `fields` with field name, type hint, and description. The endpoint accepts the same repeated `path`, `cardinality`, `payload_schema`, `encoding`, and `default=true` filters as `/api/nms/v1/telemetry/paths`.

HTTP-only collectors can request one-shot telemetry through `GET /api/nms/v1/telemetry/snapshot`. The endpoint accepts repeated `path` query parameters, such as `?path=/system&path=/interfaces`; when no metadata filter is provided, omitting `path` uses the same default path set as the gRPC telemetry stream. It also accepts `default=true`, repeated `cardinality`, repeated `payload_schema`, and repeated `encoding` query parameters to apply catalog metadata filters directly to the snapshot path set, for example `?cardinality=per-route&payload_schema=arca.telemetry.routes.v1`. It also accepts `timeout` as a Go duration string, defaulting to `5s` with a maximum of `30s`, `max_payload_bytes`, defaulting to `8388608` with a maximum of `67108864`, and `max_events`, defaulting to `64` with a maximum of `1024`, so large paths such as `/routes` and unexpected event fan-out stay bounded. The response is a stable JSON envelope with `schema_version` set to `arca.nms.telemetry-snapshot.v1`, `generated_at`, `event_schema_version`, `encoding`, default paths, default/min/max sample interval hints in milliseconds, emitted `paths`, `event_count`, total `payload_bytes`, `max_payload_bytes`, `max_events`, `timeout_ms`, and `events` carrying the same structured telemetry event fields, per-event `cardinality`, `payload_schema`, and `payload_bytes`, and JSON payloads as the gRPC stream.

`examples/nms` includes a standard-library HTTP collector example for the status, telemetry catalog, telemetry payload schema registry, and bounded telemetry snapshot endpoints. The example decodes catalog, schema, and snapshot default paths plus sample interval hints, validates NMS status envelope metadata, the status `data` object, required status data fields, sections, nested section fields, optional status arrays, non-empty status text, optional RFC3339 status section timestamps and generated_at timing bounds, optional status diagnostic metadata, status datastore consistency, status state and boolean consistency, status sync consistency, status counter relationships, and status aggregate counts, telemetry discovery, snapshot envelope metadata, RFC3339 `generated_at` timestamps, catalog path metadata, schema registry entries, payload field declarations, and per-event snapshot sequence, timestamp, path, cardinality, payload schema, encoding, and payload byte metadata, checks telemetry result counts, default path lists and sample interval hints, emitted paths, payload byte totals, and advertised guardrails against decoded data, can request default-only paths, selected paths or aliases, cardinalities, payload schema IDs, or payload encodings from the telemetry catalog and schema registry, and pushes the same include filters directly to the snapshot endpoint when catalog exclusion or discovery is not needed. It can also exclude selected paths or aliases, cardinalities such as `per-route`, payload schema IDs such as `arca.telemetry.routes.v1`, or payload encodings before requesting a snapshot. Exclude filters use the catalog aliases, so a snapshot path selected as `evpn` can still be filtered with `/overlays/evpn` metadata. When `-otlp-endpoint` is set in snapshot mode, the collector also exports snapshot events as OTLP/HTTP JSON log records to an OpenTelemetry logs endpoint such as `/v1/logs`, using `service.name` from `-otlp-service-name` and `arca.telemetry.cardinality` plus `arca.telemetry.payload_schema` from each event.

### Web UI

Start the Web UI with:

```bash
arca-routerd --web-listen=127.0.0.1:8080
```

It can also be enabled from configuration:

```
set system services web-ui enabled true
set system services web-ui listen-address 127.0.0.1
set system services web-ui port 8080
```

Endpoints:

- `GET /`
- `GET /api/config`
- `GET /api/config/history`
- `GET /api/audit`
- `GET /api/status`
- `GET /api/nms/v1/status`
- `GET /api/nms/v1/telemetry/paths`
- `GET /api/nms/v1/telemetry/schemas`
- `GET /api/nms/v1/telemetry/snapshot`
- `POST /api/config/validate`
- `POST /api/config/commit`

`/api/status` includes build metadata, uptime, running config version, datastore backend, cluster sync state, EVPN/VXLAN overlay intent counts, class-of-service intent state with VPP QoS capability diagnostics, FRR VRRP operational state with per-group state details, HA convergence state, VPP LCP reconciliation state, and NETCONF counters.
`/api/nms/v1/status` wraps the same read-only status in the `arca.nms.operational.v1` schema envelope for external NMS collectors.
`/api/nms/v1/telemetry/paths` wraps the structured telemetry path catalog in the `arca.nms.telemetry-catalog.v1` schema envelope for collector discovery.
`/api/nms/v1/telemetry/schemas` wraps the structured telemetry payload schema registry in the `arca.nms.telemetry-schemas.v1` schema envelope for collector validation and routing.
`/api/nms/v1/telemetry/snapshot` wraps one-shot structured telemetry events in the `arca.nms.telemetry-snapshot.v1` schema envelope for HTTP-only collectors and enforces configurable timeout, payload byte, and event count guardrails.
`/api/config` returns the running configuration as set-command text with the running config version. The dashboard renders the same running configuration in the browser editor.
`/api/config/history` returns recent configuration commits and backs the dashboard commit history panel.
`/api/audit` returns newest-first audit events in the `arca.audit.v1` schema envelope with optional `limit`, `offset`, `user`, `action`, `result`, `since`, and `until` filters. Audit export requires password-backed `admin` authentication.

When `system login` users with a password exist in running configuration, the Web UI requires HTTP Basic authentication. The built-in `read-only`, `operator`, and `admin` roles are authorized for the read-only dashboard and API endpoints.
Configuration writes require `operator` or `admin`. The dashboard editor calls `/api/config/validate` and `/api/config/commit`. `/api/config/validate` accepts `{ "config_text": "set ..." }` and returns validation status plus diff text. `/api/config/commit` accepts `{ "config_text": "set ...", "message": "..." }` and commits through the same internal gRPC candidate workflow used by the CLI.

### SNMP

Start the read-only SNMPv2c endpoint with:

```bash
arca-routerd --snmp-listen=:1161 --snmp-community=<read-only-community>
```

It can also be enabled from running configuration:

```
set snmp listen-address 127.0.0.1
set snmp port 1161
set snmp community <read-only-community> authorization read-only
```

The packaged systemd unit grants `CAP_NET_BIND_SERVICE`, so the standard UDP port 161 can be used when configured. The well-known default communities `public` and `private` are rejected:

```bash
arca-routerd --snmp-listen=:161 --snmp-community=<read-only-community>
```

SNMP is intended for monitoring only and should not be exposed on untrusted networks. The custom arca-router OID subtree exposes daemon, config, NETCONF, EVPN/VXLAN overlay intent, class-of-service intent and VPP QoS capability, FRR VRRP operational, HA convergence, and VPP LCP reconciliation counters.

---

## Operational Commands

### Show Commands (arca)

```
# Interface status
arca show interfaces
arca show interfaces ge-0/0/0

# Routing table
arca show routes
arca show routes protocol bgp
arca show routes prefix 2001:db8::/64
arca show route
arca show route protocol bgp

# BGP summary
arca show bgp neighbors
arca show bgp summary

# BGP neighbors
arca show bgp neighbor <ip>

# OSPF neighbors
arca show ospf neighbor

# VRRP status
arca show vrrp

# EVPN/VXLAN overlay intent
arca show evpn

# VPP LCP reconciliation status
arca show lcp

# HA convergence status
arca show ha

# Class-of-service intent
arca show class-of-service

# Configuration
arca show configuration
```

`show interfaces` prints live managed VPP admin/oper status, bound QoS profile, packet counters, and RX/TX queue placement when available. Name filters use configured interface names such as `ge-0/0/0`. `show routes` prints structured IPv4/IPv6 route state from the internal gRPC state API and supports optional `prefix <cidr>` and `protocol <proto>` filters; `show route` retains raw FRR route output. `show bgp neighbors` prints structured BGP neighbor state from the internal gRPC state API, while `show bgp summary` and `show bgp neighbor <ip>` retain raw FRR output. `show ospf neighbor` and `show ospf3 neighbor` print structured OSPF neighbor state from the same gRPC state API. `show vrrp` prints FRR `show vrrp` output through arca-routerd for local HA inspection. `show evpn` renders the `/overlays/evpn` telemetry snapshot as a VNI summary for local overlay inspection. `show lcp` prints the cached VPP LCP reconciliation state used by HA convergence checks. `show ha` prints the same HA convergence summary used by Web UI, Prometheus, and SNMP, including FRR VRRP, configured FRR BFD peer health, and VPP LCP reconciliation status. `show class-of-service` reports output policing and VPP QoS capabilities.

`show history [N]` prints the commit history, in either mode of the interactive shell and as `arca show history`.

Keywords may be abbreviated wherever the abbreviation is unambiguous, in the interactive shell and on the command line: `arca sh int` runs `arca show interfaces`. Names and values are never expanded.

`show version` prints the hostname and the versions of `arca-routerd` and the CLI. `show system uptime` prints how long the daemon has been running. In configuration mode, `run show <command>` runs any operational show command.

#### Junos command names

The Junos MX names of these commands are accepted and run the command on the right. Output keeps the arca-router layout.

| Junos name | Runs |
|---|---|
| `show bgp neighbor` | `show bgp neighbors` |
| `show bfd session [brief]` | `show bfd brief` |
| `show bfd session detail` or `extensive` | `show bfd` |
| `show bfd session address <ip>` | `show bfd peer <ip>` |
| `show interfaces [<name>] terse` | `show interfaces [<name>]` |
| `show route table inet.0` or `inet6.0` | `show route inet` or `inet6` |
| `show route instance [<name>]` | `show routing-instances [<name>]` |
| `show route receive-protocol bgp <ip>` | `show bgp neighbor <ip> received-routes` |
| `show route advertising-protocol bgp <ip>` | `show bgp neighbor <ip> advertised-routes` |
| `show system rollback <N>` | `show configuration rollback <N>` |

`show route` accepts the address family and `protocol <proto>` in either order. Only the `inet.0` and `inet6.0` tables are available. `show interfaces detail` and `extensive` are rejected because one layout exists. `advertised-routes` needs a v1.8.0 daemon. `show route <destination>` is not supported; use `show routes prefix <cidr>` for an exact match.

### Direct VPP Commands

```
# Interface status
sudo vppctl show interface

# Linux Control Plane (LCP) status
sudo vppctl show lcp

# IP forwarding table
sudo vppctl show ip fib

# IPv6 forwarding table
sudo vppctl show ip6 fib
```

### Direct FRR Commands

```
# Enter FRR CLI
sudo vtysh

# Show running config
show running-config

# Show IP routes
show ip route

# Show BGP summary
show ip bgp summary

# Show BGP neighbors
show ip bgp neighbors

# Show OSPF neighbors
show ip ospf neighbor
```

---

## Configuration Validation

### Syntax Validation

```
# Interactive candidate validation
arca
admin@router> configure
Entering configuration mode

[edit]
admin@router# commit check
```

### Pre-deployment Checks

```
# Validate local package metadata and service expectations
make package-lint

# FRR configuration is generated/applied by arca-routerd; verify on the host using vtysh

# Check BGP session status
sudo vtysh -c "show ip bgp summary"

# Check OSPF neighbors
sudo vtysh -c "show ip ospf neighbor"
```

---

## Troubleshooting

### Check Daemon Status

```
sudo systemctl status arca-routerd
sudo journalctl -u arca-routerd -n 50
```

### Check Datastore and Socket

```
# Running/candidate datastore
sudo ls -l /var/lib/arca-router/config.db

# Internal gRPC socket used by arca
sudo ls -l /run/arca-router/routerd.sock
```

### Check VPP Status

```
sudo systemctl status vpp
sudo vppctl show interface
```

### Check FRR Status

```
sudo systemctl status frr
grep -E '^(bgpd|ospfd|ospf6d|vrrpd|bfdd)=yes' /etc/frr/daemons
sudo vtysh -c "show running-config"
```

### Check Observability Endpoints

```
# Prometheus and health, when --metrics-listen or system services prometheus is enabled
curl http://127.0.0.1:9090/healthz
curl http://127.0.0.1:9090/metrics

# Web UI, when --web-listen or system services web-ui is enabled
curl http://127.0.0.1:8080/api/status
curl http://127.0.0.1:8080/api/config

# SNMP, when --snmp-listen or snmp is configured
snmpget -v 2c -c <read-only-community> 127.0.0.1:1161 1.3.6.1.3.9950.1.3.0
```

### Verify Interface Mapping

```
# Check hardware.yaml mappings
cat /etc/arca-router/hardware.yaml

# Verify PCI addresses
lspci | grep Ethernet

# Check VPP interface binding
sudo vppctl show interface addr
```

---

## References

- [Roadmap](ROADMAP.md)
- [Changelog](CHANGELOG.md)
- [Observability](docs/operations/observability.md)
- [Datastore Design](docs/architecture/datastore-design.md)
- [Configuration Precedence Rules](docs/configuration/config-precedence.md)
- [Policy Options Guide](docs/configuration/policy-options-guide.md)
- [RBAC Guide](docs/automation/rbac-guide.md)
- [Security Model](docs/automation/security-model.md)
- [VPP Setup Guide](docs/getting-started/vpp-setup-debian.md)
- [FRR Setup Guide](docs/getting-started/frr-setup-debian.md)

---

## Version History

- **v0.20.x**: TWAMP Light and forwarding-path diagnostics; no new configuration required
- **v0.19.x**: EVPN multihoming with type 3 ESI, LACP, DF preference and mass withdrawal
- **v0.18.x**: SR-MPLS and SRv6 explicit paths and prefix steering
- **v0.17.x**: IS-IS, LDP and dual-stack MPLS L3VPN
- **v0.16.x**: RPKI origin validation, IPv4 FlowSpec, NAT44 and NAT64
- **v0.15.x**: IPFIX, top talkers, output policing, DSCP marking and AF_PACKET shaping
- **v0.14.x**: Tagged EVPN access, per-VRF routed VLANs, active/passive LACP and stateless dual-stack filters
- **v0.13.x**: Automatic VPP recovery and dynamic EVPN/VXLAN with dual-stack symmetric IRB

- **v0.12.x**: VPP 26.10
  - v0.12.0: requires the VPP 26.10 release series; arca-routerd checks the VPP version at connect and refuses other release series (24.10 is no longer supported)
  - Packages depend on `vpp` and `vpp-plugin-core` (DEB) or `vpp-plugins` (RPM) `>= 26.10, < 27.0`; the DEB also Recommends `vpp-drivers`
  - All Go binapi in `pkg/vpp/binapi` generated from the VPP 26.10 API files; govpp's bundled binapi is no longer used
  - `avf` interface driver uses VPP's `iavf` driver (`vpp-drivers`) through the device infrastructure, since VPP 26.10 removed the `avf` plugin
  - RHEL 10 family setup guide builds VPP 26.10 RPMs from source
  - Direct upgrades from v0.10.x and v0.11.x; v0.9.x and older upgrade to v0.11.x first

- **v0.11.x**: Debian lab validation
  - Validated on Debian 12 (FRR 8.4.4) and Debian 13 (FRR 10.3) with VPP 24.10
  - FRR apply through `frr.conf` and `frr-reload.py`; mgmtd transactional backend removed
  - `af_packet` interface driver, startup re-apply of persisted configuration, Linux VRF devices for routing instances
  - Management services follow `system services` / `security netconf` on commit
  - Debian 12/13 lab validation; RHEL-family el9/el10 RPMs still built
  - v0.11.1: RHEL 10 family support (AlmaLinux 10 / Rocky Linux 10 / RHEL 10): setup guide with VPP 24.10 RPM build, SELinux modules and NetworkManager integration in the RPM

- **v0.6.x**: Advanced feature foundations
  - Management-plane config model for clustering, MPLS, VRRP, routing instances, class of service, and Web UI
  - etcd datastore backend selection for clustered candidate/running configuration
  - Web UI dashboard, JSON status/config endpoints, authenticated validate/commit API, and commit history panel
  - v0.6 config diff and candidate replacement coverage

- **v0.5.x**: Production hardening
  - Current command names: `arca-routerd` and `arca`
  - Generated gRPC API between daemon and CLI
  - SQLite-backed candidate/running datastore with commit history
  - FRR transactional apply through the mgmtd candidate datastore (removed in v0.11)
  - Prometheus, health, SNMP, and Grafana observability
  - Obsolete command entrypoints removed

- **v0.4.x**: Unified architecture
  - Single daemon for VPP, FRR, NETCONF, and gRPC
  - Struct-first configuration model
  - Diff-based apply engine and plugin southbound
  - Thin gRPC CLI client

- **v0.3.1** (2025-12-28): Complete specification
  - NETCONF/SSH subsystem
  - Interactive CLI
  - Policy options (prefix-lists, policy-statements)
  - Security features (RBAC, rate limiting, audit logging)
  - Configuration workflow (commit/rollback)

- **v0.2.x**: VPP and FRR integration
  - Real VPP integration
  - FRR routing protocols (BGP, OSPF)
  - LCP (Linux Control Plane)

- **v0.1.x**: MVP with mock VPP
  - Configuration parser
  - systemd integration
  - RPM/DEB packaging
