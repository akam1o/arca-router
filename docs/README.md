# arca-router manuals

English | [日本語](README.ja.md)

Choose a task below. Start with a dedicated management interface and keep it separate from the ports assigned to VPP.

## First installation

1. [Check platform requirements and lab evidence](reference/feature-matrix.md)
2. [Install on Debian or EL10](getting-started/install.md)
3. [Connect two hosts and test forwarding](getting-started/quick-start.md)

### Platform-specific instructions

- [Debian: configure VPP](vpp-setup-debian.md)
- [Debian: configure FRR](frr-setup-debian.md)
- [EL10: build VPP and install the router](setup-rhel10.md)

## Configuration

- [Static routes, OSPF, BFD, VRRP](configuration/routing.md)
- [BGP peering and import policy](configuration/bgp.md)
- [Policy reference](policy-options-guide.md)
- [VRF / MPLS / EVPN / VXLAN / QoS](configuration/advanced.md)
- [Configuration syntax](../SPEC.md)
- [Configuration precedence](config-precedence.md)

## Operations

- [v1.0 validation results](operations/readiness.md)
- [CLI, backup, restore and upgrade](operations/maintenance.md)
- [Compatibility and upgrade requirements](compatibility.md)
- [Troubleshoot by symptom](operations/troubleshooting.md)

## Automate and monitor

- [NETCONF, gRPC, Web API and Prometheus](automation/access.md)
- [NETCONF XPath interoperability](netconf-xpath-interop.md)
- [Metrics, SNMP and telemetry](observability.md)
- [Ansible integration](ansible-integration.md)
- [NMS examples](../examples/nms/README.md)

## Security

- [Security model (Japanese)](security-model.md)
- [Role-based access control (RBAC)](rbac-guide.md)
- [Key management](key-management.md)

## Architecture

- [Architecture overview](../README.md)
- [Datastore](datastore-design.md)
- [Linux Control Plane (LCP)](lcp-design.md)
- [FRR–VPP route sync](frr-vpp-route-sync.md)

## Development and releases

- [Build and test](development.md)
- [VXLAN and EVPN lab with two or three routers](vxlan-lab.md)
- [govpp and VPP compatibility](govpp-compatibility.md)
- [JSON Schema conventions](json-schema-convention.md)
- [Release process](release-process.md)
- [Changelog](../CHANGELOG.md)
- [Roadmap](../ROADMAP.md)

## Historical release records

For historical context only. Use the current installation and upgrade instructions above for v0.20.x.

- [v0.11 Deferred checks](v0.11-deferred-gates.md)
- [v0.10 Runbook](v0.10-operational-runbook.md)
- [v0.10 Readiness](v0.10-release-readiness.md)
- [v0.10 Sign-off](v0.10-release-signoff.md)
