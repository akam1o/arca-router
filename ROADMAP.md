# Roadmap

This roadmap covers upcoming work. See [CHANGELOG.md](CHANGELOG.md) for
released features and fixes.

## Pending validation

- [Physical NIC backlog](docs/physical-nic-lab.md): batch the IPFIX congestion
  test and native VPP traffic management evaluation when hardware is available.
- Recheck IPv6 output ACLs on EL10 with a reduced VPP plugin set after
  the `ip6-punt-acl` crash is resolved. See the [lab results](docs/compatibility.md#ethernet-lab-v0140-candidate).

## Planned releases

### v1.0.0 - Production Readiness

- Run sustained traffic and configuration churn across supported platforms.
  Publish throughput, latency, convergence and resource-use measurements.
- Exercise upgrades, rollback, HA failover and independent restarts of
  FRR, VPP and `arca-routerd` under load.
- **Release criteria:** Document tested scale limits, recovery objectives,
  compatibility guarantees and known limitations with reproducible results.

## Outstanding validation

- Test managed IRB with dual-stack tenants, overlapping prefixes across VRFs,
  daemon SIGKILL, sustained route churn and FRR/VPP upgrades.
- Run clustered HA failover tests and 24-hour resource leak checks with
  CLI, NETCONF, Web/NMS and telemetry traffic.
- Recheck NETCONF XPath interoperability when client libraries or query
  safety limits change.
