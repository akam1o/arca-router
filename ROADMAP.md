# Roadmap

This roadmap covers upcoming work. See [CHANGELOG.md](CHANGELOG.md) for
released features and fixes.

## Planned releases

These versions describe the proposed sequence. Each milestone includes a
forwarding test so that configuration support can be distinguished from
working dataplane behavior.

### v0.14.0 - Ethernet and Firewall Filters

- Add 802.1Q access and trunk ports, VLAN subinterfaces and QinQ tag
  handling. Map tagged access circuits to EVPN bridge domains.
- Support link aggregation with LACP and expose member state in the CLI.
- Compile ordered, stateless IPv4 and IPv6 firewall filter terms into VPP
  ACLs. Expose per-term counters and support configuration rollback.
- **Verify:** On three routers, check VLAN isolation, tag preservation,
  forwarding after a member link fails and filter behavior after rollback.

### v0.15.0 - Traffic Management and Visibility

- Apply `class-of-service` intent in VPP: classification, DSCP marking,
  policing, shaping and priority queues.
- Export IPFIX flow records and show top talkers by interface and VRF.
- **Verify:** Saturate a link with competing flows, measure throughput,
  drops and latency per class, and compare exported records with counters.

### v0.16.0 - Internet Edge

- Add RPKI origin validation to BGP import policy and expose validation
  state for accepted and rejected routes.
- Map BGP FlowSpec rules to VPP filters and policers. Remove the associated
  dataplane rules on withdrawal.
- Add NAT44 and NAT64 with session and address-pool statistics.
- **Verify:** Exercise origin-state changes, FlowSpec withdrawal and
  bidirectional translation, including pool exhaustion and session expiry.

### v0.17.0 - Service Provider Routing

- Add IS-IS and LDP, and synchronize label forwarding between FRR and VPP.
- Extend VRFs to MPLS L3VPN with MP-BGP VPNv4/VPNv6 and route-target policy.
- **Verify:** Use a PE–P–PE topology to check label operations, isolation
  between tenants with overlapping prefixes and recovery after a link failure.

### v0.18.0 - Segment Routing

- Add SR-MPLS and SRv6 locators, local SIDs and explicit segment lists.
- Steer selected traffic through a policy while other traffic follows the IGP.
- **Verify:** In a diamond topology, compare actual paths and effective MTU
  for both traffic classes before and after a path failure.

### v0.19.0 - EVPN Multihoming

- Build on LACP and EVPN with Ethernet Segment Identifiers, Type 1 and
  Type 4 routes, designated forwarder election and mass withdrawal.
- Support single-active and all-active attachment across two leaves.
- **Verify:** Fail a link and then a leaf. Measure convergence and check
  for duplicate delivery, loops and stale MAC entries after recovery.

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
