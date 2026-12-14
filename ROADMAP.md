# Roadmap

This roadmap covers upcoming work. See [CHANGELOG.md](CHANGELOG.md) for
released features and fixes.

## Pending validation

- [Physical NIC backlog](docs/physical-nic-lab.md): batch the IPFIX congestion
  test and native VPP traffic management evaluation when hardware is available.
- Recheck IPv6 output ACLs on EL10 with a reduced VPP plugin set after
  the `ip6-punt-acl` crash is resolved. See the [lab results](docs/compatibility.md#ethernet-lab-v0140-candidate).

## Planned releases

These versions describe the proposed sequence. Each milestone includes a
forwarding test so that configuration support can be distinguished from
working dataplane behavior.

### v0.20.0 - Path Diagnostics and Optimization

- Measure delay, jitter and loss with TWAMP. Use the measurements to
  evaluate alternate paths and prevent repeated path changes.
- Add `show forwarding-path source <ip> destination <ip>` with VRF and
  ingress context. Explain the FRR route, VPP next hop, encapsulation,
  effective MTU and applicable filter or QoS decisions.
- **Verify:** Compare the predicted path with packet traces and interface
  counters, including a filtered flow and a missing next hop.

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
