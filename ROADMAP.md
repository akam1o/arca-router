# Roadmap

This roadmap covers upcoming work. See [CHANGELOG.md](CHANGELOG.md) for
released features and fixes.

## Pending validation

- Verify dynamic ARP recovery after a Linux Netlink socket error during a
  10,000-route burst. The [scale lab](docs/operations/maintenance.md#test-static-route-scale)
  currently pins neighbors in both Linux and VPP.
- [Physical NIC backlog](docs/physical-nic-lab.md): batch the IPFIX congestion
  test and native VPP traffic management evaluation when hardware is available.
- Recheck IPv6 output ACLs on EL10 with a reduced VPP plugin set after
  the `ip6-punt-acl` crash is resolved. See the [lab results](docs/compatibility.md#ethernet-lab-v0140-candidate).

## Planned releases

### v1.0.0 - Production Readiness

- Run sustained traffic and configuration churn across supported platforms.
  Publish throughput, latency, convergence and resource-use measurements.
- **Release criteria:** Document tested scale limits, recovery objectives,
  compatibility guarantees and known limitations with reproducible results.

## Outstanding validation

- Run 24-hour resource leak checks with
  CLI, NETCONF, Web/NMS and telemetry traffic.
- Recheck NETCONF XPath interoperability when client libraries or query
  safety limits change.
