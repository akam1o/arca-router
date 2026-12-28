# arca-router manuals

English | [日本語](README.ja.md)

Choose a task below. Start with a dedicated management interface and keep it separate from the ports assigned to VPP.

## Getting started

1. [Feature matrix and lab evidence](reference/feature-matrix.md)
2. [Install on Debian](getting-started/install.md)
3. [Quick start: forward a packet between two hosts](getting-started/quick-start.md)

### Debian service setup

- [VPP setup on Debian](getting-started/vpp-setup-debian.md)
- [FRR setup on Debian](getting-started/frr-setup-debian.md)

## Configuration

- [Static routes, OSPF, BFD, VRRP](configuration/routing.md)
- [BGP peering, RPKI, FlowSpec and policies](configuration/bgp.md)
- [VRF, MPLS, Segment Routing, EVPN/VXLAN, NAT, QoS, IPFIX and Ethernet](configuration/advanced.md)
- [Policy options reference](configuration/policy-options-guide.md)
- [Configuration precedence](configuration/config-precedence.md)
- [Configuration syntax specification](../SPEC.md)

## Operations

- [Change, recover and upgrade a router](operations/maintenance.md)
- [Configuration backups, confirmed commits and gRPC certificates](operations/backup-certificates.md)
- [Troubleshoot by symptom](operations/troubleshooting.md)
- [Compatibility and upgrade policy](operations/compatibility.md)
- [Observability: metrics, SNMP and telemetry](operations/observability.md)
- [Validation results (v1.0–v1.3)](operations/readiness.md)

## Automation and security

- [Management access and monitoring (NETCONF, gRPC, Web API, Prometheus)](automation/access.md)
- [NETCONF XPath interoperability](automation/netconf-xpath-interop.md)
- [Ansible integration](automation/ansible-integration.md)
- [Security model](automation/security-model.md)
- [Role-based access control (RBAC)](automation/rbac-guide.md)
- [SSH host key management](automation/key-management.md)
- [NMS examples](../examples/nms/README.md)

## Architecture

- [Architecture overview](../README.md#architecture)
- [Datastore design](architecture/datastore-design.md)
- [Linux Control Plane (LCP)](architecture/lcp-design.md)
- [FRR–VPP route synchronization](architecture/frr-vpp-route-sync.md)

## Development and labs

- [Development guide](development/development.md)
- [Scale, recovery and upgrade labs](development/scale-and-recovery-labs.md)
- [v1.4 monitoring and diagnostics notes](development/v1.4-monitoring.md)
- [v1.5 security inventory](development/v1.5-security.md)
- [VXLAN and EVPN lab](development/vxlan-lab.md)
- [Physical NIC validation backlog](development/physical-nic-lab.md)
- [govpp and VPP compatibility](development/govpp-compatibility.md)
- [JSON Schema conventions](development/json-schema-convention.md)
- [Release process](development/release-process.md)
- [Changelog](../CHANGELOG.md)
- [Roadmap](../ROADMAP.md)

## Release archive

For historical context only. Use the current installation and upgrade instructions above for v1.x.

- [v0.11 Deferred gates](archive/v0.11-deferred-gates.md)
- [v0.10 Operational runbook](archive/v0.10-operational-runbook.md)
- [v0.10 Release readiness](archive/v0.10-release-readiness.md)
- [v0.10 Release sign-off](archive/v0.10-release-signoff.md)
