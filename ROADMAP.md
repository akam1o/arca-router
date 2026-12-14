# Roadmap

This roadmap covers upcoming work. See [CHANGELOG.md](CHANGELOG.md) for
released features and fixes.

## Pending validation

- Resolve Debian 12 VPP Netlink loss during 10,000-route changes. Verify
  both clean notifications and uninterrupted forwarding with dynamic ARP
  on the packaged configuration. See the [route-scale tests](docs/operations/maintenance.md#test-static-route-scale).
- [Physical NIC backlog](docs/physical-nic-lab.md): batch the IPFIX congestion
  test and native VPP traffic management evaluation when hardware is available.

## Planned releases

### v1.0.0 - Production Readiness

- **Release criteria:** Review the [validation results](docs/operations/readiness.md)
  against the final candidate and record any remaining limitations.
