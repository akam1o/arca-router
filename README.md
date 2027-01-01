# arca-router

English | [日本語](README.ja.md)

[![Build and Test](https://github.com/akam1o/arca-router/actions/workflows/build.yml/badge.svg?branch=main)](https://github.com/akam1o/arca-router/actions/workflows/build.yml)
[![Release](https://github.com/akam1o/arca-router/actions/workflows/release.yml/badge.svg)](https://github.com/akam1o/arca-router/actions/workflows/release.yml)

## High-Performance Software Router with Junos-like Configuration

arca-router is a Linux software router powered by VPP (Vector Packet Processing) for high-speed packet forwarding and FRR (Free Range Routing) for dynamic routing protocols.

With the `arca` CLI, you configure VPP and FRR through the same Junos-like `set` syntax. Review diffs, validate and commit changes together, or automate them over NETCONF, gRPC or the Web API.

- [Download packages](https://github.com/akam1o/arca-router/releases)
- [Quick start: run your first forwarding test](docs/getting-started/quick-start.md)
- [Upgrade an existing router](docs/operations/maintenance.md)
- [Browse all manuals](docs/README.md)

> **[v1.8.2](CHANGELOG.md)** — Debian 12/13 amd64, VPP **26.10** only. SQLite schema 3 retains **100 revisions** by default. Configuration statements follow the Junos MX hierarchy, `rollback N` takes effect on `commit`, and v1.7 cannot read a configuration committed by v1.8.0 or later. Before upgrading, review the [SQLite migration and rollback procedure](docs/operations/maintenance.md#sqlite-startup), [backup and certificate guide](docs/operations/backup-certificates.md), and [known scale and recovery limits](docs/operations/readiness.md).

## What you can do

- **Safe configuration workflow**: Review candidate diffs, validate with `commit check`, use `commit confirmed` for automatic rollback, and restore previous revisions or managed backups.
- **Routing and overlays**: Configure IPv4/IPv6 static routes, BGP (with policies, [RPKI and IPv4 FlowSpec](docs/configuration/bgp.md)), OSPF, IS-IS, BFD, VRRP, VRF routing instances, MPLS/SR, and EVPN/VXLAN (including 802.1Q/QinQ access and multihoming).
- **Forwarding, NAT and traffic control**: Configure [NAT44 and NAT64](docs/configuration/advanced.md), stateless IPv4/IPv6 firewall filters, LACP, routed VLANs, [output policing and Linux shaping](docs/configuration/advanced.md#qos), and IPFIX with `arca show top-talkers`.
- **Automation and observability**: Automate via NETCONF (RFC 6241 with `:xpath`), gRPC (with mTLS and RBAC), Ansible and Web API. Monitor via CLI, Prometheus, Grafana, SNMP and route-watch checks.

## Examples

### eBGP peering

With `ge-0/0/0` mapped to a dedicated port, configure AS 65001 to peer with AS 65002:

```text
set interfaces ge-0/0/0 unit 0 family inet address 192.0.2.1/30
set routing-options autonomous-system 65001
set routing-options router-id 192.0.2.1
set protocols bgp group WAN type external
set protocols bgp group WAN neighbor 192.0.2.2 peer-as 65002
```

See the [BGP guide](docs/configuration/bgp.md) for the peer configuration, routing policies and verification steps.

### EVPN-VXLAN overlay

Create a dynamic L2 VNI that synchronizes FRR-learned VTEPs and MACs into VPP (with an underlay address on `ge-0/0/0` and tenant access on `ge-0/0/1`):

```text
set protocols evpn vni 10020 type l2
set protocols evpn vni 10020 bridge-domain br20
set protocols evpn vni 10020 source-interface ge-0/0/0
set protocols evpn vni 10020 source-address 192.0.2.1
set protocols evpn vni 10020 access-interface ge-0/0/1
```

See [EVPN / VXLAN configuration](docs/configuration/advanced.md#evpn--vxlan) and the [VXLAN and EVPN lab](docs/development/vxlan-lab.md) for dynamic EVPN, symmetric IRB, 802.1Q/QinQ access and multihoming.

## Architecture

```mermaid
flowchart TD
    CLI["arca CLI"] -->|gRPC| D
    N["NETCONF / gRPC / Web API"] --> D
    D["arca-routerd"] <--> S["SQLite / etcd"]
    D -->|frr-reload.py| F["FRRouting"]
    D -->|Binary API| V["VPP"]
    F <--> K["Linux kernel"]
    K <-->|LCP / Netlink| V
    V <--> P["Dataplane NICs"]
```

`arca-routerd` manages VPP and FRR as separate services. On startup it reapplies the persisted running configuration; `/etc/arca-router/arca-router.conf` bootstraps an empty datastore only.

## Supported platforms

| Component | Requirements |
| --- | --- |
| Linux (x86_64) | Debian 12 / 13 |
| [FD.io VPP](https://fd.io/) | 26.10 (`fdio/2610` on Debian) |
| [FRRouting (FRR)](https://frrouting.org/) | 8.4+ (`frr-pythontools` on Debian) |
| NIC | `af_packet` (Linux / virtio), `avf` (Intel VF), `rdma` (Mellanox) |

See the [feature matrix](docs/reference/feature-matrix.md) for implementation scope and lab evidence.

## Quick start

1. Prepare a VM with a management NIC and two dedicated dataplane NICs. Keep the management NIC out of VPP.
2. [Install VPP, FRR and arca-router](docs/getting-started/install.md).
3. [Map the ports and forward a ping between two hosts](docs/getting-started/quick-start.md).

## Documentation

- [Getting started and feature matrix](docs/getting-started/install.md)
- [Configuration guides](docs/configuration/routing.md) · [BGP](docs/configuration/bgp.md) · [Advanced (VRF / MPLS / EVPN / NAT / QoS)](docs/configuration/advanced.md)
- [Configuration syntax reference](SPEC.md) · [Examples](examples/)
- [Operations: maintenance and upgrades](docs/operations/maintenance.md) · [Backups and certificates](docs/operations/backup-certificates.md) · [Troubleshooting](docs/operations/troubleshooting.md)
- [Automation, monitoring and security](docs/automation/access.md)
- [All manuals](docs/README.md)

## Development

Use the Go toolchain specified in [go.mod](go.mod), then run `make build` and `make test` on Linux.

- [Development guide](docs/development/development.md)
- [Scale, recovery and upgrade labs](docs/development/scale-and-recovery-labs.md)
- [Contributing](CONTRIBUTING.md)
- [Changelog](CHANGELOG.md)
- [Roadmap](ROADMAP.md)

## Support and license

- [Support](SUPPORT.md)
- [Report a vulnerability](SECURITY.md)
- [Apache License 2.0](LICENSE)
