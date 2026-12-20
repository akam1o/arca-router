# arca-router

English | [日本語](README.ja.md)

[![Build and Test](https://github.com/akam1o/arca-router/actions/workflows/build.yml/badge.svg?branch=main)](https://github.com/akam1o/arca-router/actions/workflows/build.yml)

[![Release](https://github.com/akam1o/arca-router/actions/workflows/release.yml/badge.svg)](https://github.com/akam1o/arca-router/actions/workflows/release.yml)

## High-Performance Software Router with Junos-like Configuration

arca-router is a Linux software router powered by VPP (Vector Packet Processing) for high-speed packet forwarding and FRR (Free Range Routing) for dynamic routing protocols.

With the `arca` CLI, you can configure VPP and FRR using the same Junos-like `set` commands. This makes high-performance Linux routers easier to deploy and operate. Review and commit changes together, or automate them over NETCONF or gRPC.

- [Download packages](https://github.com/akam1o/arca-router/releases)
- [Run your first forwarding test](docs/getting-started/quick-start.md)
- [Upgrade an existing router](docs/operations/maintenance.md)
- [Browse the manuals](docs/README.md)

> **v1.6.0** — Debian 12/13 amd64, VPP **26.10** only. First start upgrades SQLite to schema 3 and keeps **100 revisions** by default. Read the [migration and rollback procedure](docs/operations/maintenance.md#sqlite-startup), [backup guide](docs/operations/backup-certificates.md) and [forwarding limitations](docs/operations/readiness.md) before upgrading.

Use [RPKI and IPv4 FlowSpec](docs/configuration/bgp.md) to validate route origins and control inbound traffic.
For address translation, see [NAT44 and NAT64](docs/configuration/advanced.md).

Use IPFIX and `arca show top-talkers` to identify traffic sources. [Traffic management](docs/configuration/advanced.md#qos) supports VPP output policing and two-class Linux shaping on AF_PACKET ports.

Use 802.1Q or QinQ for EVPN access. For per-VRF routed VLANs, active/passive LACP and stateless IPv4/IPv6 filters, see the [Ethernet examples](docs/configuration/advanced.md).

## What you can do

- Review a candidate diff, validate it, commit changes and restore an earlier configuration.
- Configure IPv4/IPv6 routing, BGP policies, OSPF, BFD, VRRP and routing instances.
- Inspect interfaces and routes from the CLI. Export metrics through Prometheus or monitor via SNMP and the Web UI.

## Example: one side of an eBGP link

With `ge-0/0/0` mapped to a dedicated port, configure AS 65001 to peer with AS 65002:

```text
set interfaces ge-0/0/0 unit 0 family inet address 192.0.2.1/30
set routing-options autonomous-system 65001
set routing-options router-id 192.0.2.1
set protocols bgp group WAN type external
set protocols bgp group WAN neighbor 192.0.2.2 peer-as 65002
```

See the [BGP lab](docs/configuration/bgp.md) for the peer, policy and verification steps.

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

`arca-routerd` manages VPP and FRR as separate services. On startup it reapplies the saved running configuration. The configuration file bootstraps an empty datastore.

## Supported platforms

| Component | Requirements |
| --- | --- |
| Linux (x86_64) | Debian 12 / 13 |
| [FD.io VPP](https://fd.io/) | 26.10 (`fdio/2610` on Debian) |
| [FRRouting (FRR)](https://frrouting.org/) | 8.4+ (`frr-pythontools` on Debian) |
| NIC | `af_packet` (Linux / virtio), `avf` (Intel VF), `rdma` (Mellanox) |

See the [feature matrix](docs/reference/feature-matrix.md) for the scope of lab verification.

## Quick start

1. Prepare a VM with a management NIC and two dedicated dataplane NICs. Keep the management NIC out of VPP.
2. [Install VPP, FRR and arca-router](docs/getting-started/install.md).
3. [Map the ports and forward a ping between two hosts](docs/getting-started/quick-start.md).

## Documentation

- [Configuration guide](docs/configuration/routing.md)
- [Syntax reference](SPEC.md)
- [Examples](examples/)
- [Backups and rollback](docs/operations/maintenance.md)
- [Troubleshooting](docs/operations/troubleshooting.md)
- [Automation and monitoring](docs/automation/access.md)
- [All manuals](docs/README.md)

## Development

Use the Go toolchain specified in [go.mod](go.mod), then run `make build` and `make test` on Linux.

- [Development guide](docs/development.md)
- [Contributing](CONTRIBUTING.md)
- [Changelog](CHANGELOG.md)
- [Roadmap](ROADMAP.md)

## Support and license

- [Support](SUPPORT.md)
- [Report a vulnerability](SECURITY.md)
- [Apache License 2.0](LICENSE)
