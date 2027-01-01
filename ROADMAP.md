# Roadmap

English | [日本語](ROADMAP.ja.md)

**Latest stable release: [v1.8.2](https://github.com/akam1o/arca-router/releases/tag/v1.8.2) (2027-01-01 JST)**

Target platforms: Debian 12 and 13 (amd64), VPP 26.10 and SQLite schema 3. Read the [SQLite upgrade procedure](docs/operations/maintenance.md#sqlite-startup) before first start. The [v1.x compatibility policy](docs/operations/compatibility.md#compatibility-guarantees) preserves documented `set` syntax and NETCONF configuration XML.

## Milestones

Route diagnostics, IPv6 punt order checks and some HA and BGP tests originally planned for v1.1 and v1.2 shipped in v1.0.0. Subsequent work prioritizes production reliability, larger networks and operations automation.

| Version | Focus | Priority | Original target | Status |
| --- | --- | --- | --- | --- |
| v1.0.1 | Stability and fixes | P0 | Dec 2026 | Released 2026-12-16 |
| v1.1.0 | High availability and recovery | P0 | Jan 2027 | Released 2026-12-16. Single-instance and HA targets revised after release |
| v1.2.0 | Routing scale | P0 | Feb 2027 | Released 2026-12-16. Staged growth to 100,000 per family passed |
| v1.2.1 | VPP recovery after API socket replacement | P1 | Additional patch | Released 2026-12-16. The 500 ms configuration recovery goal awaits live validation |
| v1.3.0 | HA, recovery and configuration integrity | P0 | Mar 2027 | Released 2026-12-17. [RC2 tested on Debian 12/13](docs/operations/readiness.md); BFD timing remains open |
| v1.4.0 | Automation and observability | P1 | Apr 2027 | Released 2026-12-19. [Monitoring and diagnostics](docs/development/v1.4-monitoring.md) |
| v1.5.0 | Configuration backups and certificate management | P1 | May 2027 | Released 2026-12-20 |
| v1.5.1 | CLI filters and confirmed commits | P1 | — | Released 2026-12-20 |
| v1.5.2 | Management recovery, candidate locks and rollback staging | P1 | — | Released 2026-12-20 |
| v1.6.0 | SQLite migration and configuration history | P1 | — | Released 2026-12-20 |
| v1.7.0 | Route monitoring and Prometheus efficiency | P1 | — | Released 2026-12-23 |
| v1.8.0 | Junos MX command alignment | P1 | — | Released 2027-01-01. Automated tests only; not yet run on the Debian lab routers |
| v1.8.1 | Compatibility policy for v1.8 | P1 | — | Released 2027-01-01. Automated tests only; the package upgrade lab has not been run against a v1.8 package |
| v1.8.2 | Package upgrade lab for v1.8 | P1 | — | Released 2027-01-01. Lab scripts and documents only; the lab has not been run against a v1.8 package |
| v1.9.0–v1.12.0 | Junos-style CLI improvements and alignment with arca-firewall | P1 | TBD | Proposed |
| TBD | Service provider networking | P2 | Jun 2027 | Proposed |
| v2.0.0 | Next-generation architecture and large deployments | P2 | Second half of 2027 | Design exploration |

Release dates use JST. Future versions, dates and performance targets are proposals subject to test results and hardware availability.

## Near-term priorities after v1.8.0

After v1.5.2, we corrected the [FRR startup race in the recovery lab](docs/operations/backup-certificates.md) and measured VPP exit detection separately from configuration replay using the released packages. Continue to use the existing Debian VMs to reduce interruptions and improve resilience during bulk route changes.

| Priority | Objective | How to measure it |
| --- | --- | --- |
| P0 | Accelerate HA failover | Prioritize BFD and VRRP integration. Target **500 ms or less** from failure to forwarding on the standby. Measure primary status reporting separately. |
| P1 | Improve single-instance VPP recovery | Target a maximum reply gap of **one second or less** during planned restarts and abrupt stops on both OSes. Time shutdown, startup, link recreation and configuration recovery separately. Investigate startup improvements with upstream VPP. |
| P1 | Confirm repeatability at 100,000 BGP prefixes per family | Repeat staged growth and full withdrawal. Investigate earlier gaps over one second on Debian 12. Require matching routes, uninterrupted sessions, no Netlink drops or socket replacements, no reply sequence gaps and a maximum reply gap of one second. |
| P1 | Prepare asymmetric BGP scale trials | [32 MiB effective passed six bursts; 16 MiB overflowed on Debian 12](docs/development/scale-and-recovery-labs.md#netlink-capacity-and-vpp-main-heap-at-500000-routes). Support independent family counts, expand IPv4 test pools and measure transient memory before increasing scale. |
| P1 | Expand etcd and HA fault tests | Combine leader failure, delay, packet loss, partition and rejoin. Check forwarding, write availability and recovered configuration. |
| Originally P0, separate trial | 24-hour stability | Check for sustained abnormal memory growth and forwarding impact on both OSes. Outside the previous test scope and still unscheduled. |

## Proposed Junos-style CLI improvements

Run this work alongside existing recovery and performance tests. Align shared workflows with the [arca-firewall roadmap](https://github.com/akam1o/arca-firewall/blob/main/ROADMAP.md).

| Proposed version | Scope | Exit criteria |
| --- | --- | --- |
| v1.8.0 (released) | Navigation, input assistance, statement hierarchy and rollback | Make `up` leave a complete level such as `group upstream` or `unit 0`. Show `[edit …]` on its own line and use the same candidates for Tab, `?` and unambiguous abbreviations. Move users, NETCONF, SNMP, static route options, LAG membership, BFD bindings and forwarding classes to the Junos MX hierarchy while still accepting the earlier statements. Load `rollback N` into the candidate and leave running state unchanged until `commit`. Accept the Junos names of the existing operational show commands, and the Junos form of statements that keep an arca-router form. Expand abbreviations in one-shot commands. |
| v1.9.0 | Editing and configuration files | Edit routing policy terms with `activate`, `deactivate`, `insert` and `rename`. Preserve order and activation state through `save` and `load set`, including terminal input. Verify merge versus replacement with `load merge` and `load override`. |
| v1.10.0 | Operations and diagnostics | Check `show interfaces terse`, table and protocol filters for `show route`, and advertised and received BGP routes against live state. Support router source and VRF selection for `ping` and `traceroute` and distinguish execution on the CLI host. |
| v1.11.0 | Commit workflow | After `rollback N`, verify on a live system that `show \| compare` and `commit check` leave running state unchanged. Test timeout and explicit confirmation of `commit confirmed`. |
| v1.12.0 | Shared schema and cross-product tests | Use shared interface, static route, BGP, OSPF, VRF and routing policy examples to test hierarchical editing, completion and `display set` round trips on both products. Decide which components to share in a Go module. |

**Compatibility:** Up to v1.7, `rollback N` for N > 0 applied immediately and `rollback load N` staged the revision. v1.8.0 changes the default: `rollback N` stages the revision and needs `commit`, and `rollback load N` remains as an alias. Scripts that relied on the immediate form must add `commit`.

## Releases and validation results

| Release | Changes | Isolated lab results |
| --- | --- | --- |
| v1.2.1 | Bound the old connection probe to 50 ms after socket replacement and remove a duplicate QoS capability query | Pending live measurements. `pid_to_restore_ms` includes retries from first observing the new PID through recovery, excluding the delay from API availability to that first observation. |
| v1.2.0 | Large BGP trials, evidence replay and upgrade preflight from v1.1.x | Both OSes passed staged growth to **100,000 prefixes per family** and full withdrawal. Maximum reply gaps: 446.690 ms on Debian 12 and 560.044 ms on Debian 13. Three repeated changes of 15,000 prefixes per family also passed on each OS. |
| v1.1.0 | Configurable VRRPv3 advertisement intervals and recovery on VPP API socket replacement | VRRP forwarding resumed in **399–798 ms** across six trials. Separately, **all 24 VPP restarts missed 500 ms**: 640–812 ms with the standard lab plugins and 524–860 ms with ten plugins. |
| v1.0.1 | Raise the VPP startup floor for `net.core.rmem_max` to 8 MiB and correct HTTP responses to etcd timeouts | Three trials per OS passed upgrades from v1.0.0, 10,000 static routes and restoration of the previous package, SQLite and VPP startup files. VPP kept its invocation ID through upgrade and rollback, with 9,000/9,000 replies overall. |
| v1.0.0 | Route synchronization diagnostics, IPv6 punt order checks and three-member etcd partition and recovery tests | Three trials per OS passed upgrade and rollback from v0.20.0 and 10,000 static routes. Staged BGP growth reached 25,000 prefixes per family. |

The v1.0.0 measurements used candidate `0931548`. The v1.0.1–v1.2.0 rows report tests of integrated candidate `fbdddd3` (`1.2.0~dev`), not independent runs of each released DEB. The 100,000-prefix trials used virtual interfaces and a 16 MiB effective Netlink socket. Above 10,000 prefixes, each step added 5,000 per family. Physical NICs and 24-hour operation remain untested.

## Original goals and follow-up work for v1.0.1–v1.2.0

### Stability and reversible upgrades (v1.0.1)

- **Regression tests:** Keep Netlink drops and reply sequence gaps at zero during single-batch addition and withdrawal of 10,000 static routes with dynamic ARP. Recheck effective receive buffers after VPP restarts and timeouts during large HTTP commits.
- **Upgrades:** Exercise upgrades between released packages and rollback of the package and SQLite three times per OS. Update installation and recovery instructions. Record maximum reply gaps separately from missing replies during upgrades.
- **Quality:** The original plan listed 40 Ruff findings. `ruff check scripts tests` passed before v1.2.0. Keep required CI checks passing.

### High availability and recovery (v1.1.0)

Forwarding stops while the only VPP instance restarts. The maximum reply gap includes both VPP shutdown and startup and recovery by arca-router. The previous 500 ms threshold is therefore no longer a P0 criterion for arca-router alone. The targets below apply to future trials. Published results retain their original criteria.

The 100 ms advertisement interval used in earlier lab trials was an explicit VRRPv3 setting, not a BGP route advertisement timer. Keep the default intervals and evaluate using BFD path failure detection to trigger VRRP failover.

| Failure or operation | Measurement | New target |
| --- | --- | --- |
| HA failover | Failure to forwarding on the standby | Within 500 ms (previously one second) |
| VPP failure detection | Failure to detection by arca-routerd | Within 100 ms |
| Configuration recovery | New VPP API availability to completion of configuration replay | Within 500 ms |
| Single-instance VPP restart | Maximum gap between consecutive probe replies | Within one second (previously 500 ms) |
| Individual arca-routerd and FRR restarts, etcd quorum loss | Continuous probes during each failure | Maintain zero reply sequence gaps |

- **VRRP:** Test BFD integration, failover on interface or upstream route loss, recovery hold-down to prevent flapping, and IPv6 VRRP.
- **VPP and FRR:** Shorten configuration replay, LCP resynchronization and ARP/NDP relearning. Validate FRR Graceful Restart in real deployments. Detect and repair configuration drift automatically and roll back safely if recovery fails.
- **Configuration management:** Verify that partitions cannot produce conflicting writes. Exercise concurrent commits from multiple management clients and automate backup and restore.

### BGP scale and performance

| Stage | IPv4 prefixes | IPv6 prefixes | Status |
| --- | ---: | ---: | --- |
| 1 | 10,000 | 10,000 | Passed |
| 2 | 25,000 | 25,000 | Passed in stages |
| 3 | 50,000 | 50,000 | Passed in stages |
| 4 | 100,000 | 100,000 | Staged growth, single burst and full withdrawal passed on v1.5.2 in isolated VMs |
| 5 | 250,000 | 250,000 | Both Debian VMs passed staged growth, a single burst, peer reconnect and three full withdrawal cycles |
| 6 | 1,000,000+ | 250,000+ | Long-term full-table workload target |

- **Convergence and resource use:** Verify all routes across zebra, Linux and VPP. Optimize addition, withdrawal and Netlink processing. Measure memory during updates and recovery after churn. Publish CPU and memory sizing guidance.
- **Route churn:** Extend the repeated 15,000-prefix changes to simultaneous reconnects from many peers, multipath ECMP and distribution across VRFs. The two next hops per family in the existing trial did not use ECMP.

## v1.3.0 — HA, recovery and configuration integrity

- Test 100 ms VRRP advertisements with link, route and BFD failures, delayed re-entry and IPv6. Keep BGP advertisement timers unchanged.
- Verify LCP replay and rollback, ARP/NDP learning and FRR Graceful Restart. Measure API readiness separately from the first observed VPP PID.
- Exercise etcd leader election, impaired links, quorum loss and concurrent commits. Restore SQLite snapshots to new paths after integrity checks.

## Parallel work — Physical NICs, forwarding performance and QoS

Start hardware tests alongside VM work as soon as equipment is available.

- [NIC-01 and NIC-02](docs/development/physical-nic-lab.md): compare IPFIX accounting with per-class forwarding under congestion and evaluate native VPP hardware traffic management on supported drivers.
- Compare DPDK NICs, PCI passthrough, SR-IOV VFs, RSS and multiple queues. Tune NUMA placement, CPU pinning and huge pages. Record link failure and recovery results with NIC models, firmware and drivers.
- Publish a repeatable procedure based on RFC 2544. Cover 1/10/25/100 Gbit/s, 64–1,518-byte and jumbo frames, IPv4 and IPv6, and combinations of ACL, NAT, QoS and IPFIX. Report throughput (Gbit/s and Mpps), latency (mean, p95, p99), CPU and memory.

## v1.4.0 — Automation and observability

[Monitoring and validation results](docs/development/v1.4-monitoring.md)

- **Shipped:** VPP recovery, VRRP and BGP metrics, Prometheus alerts, Grafana panels and local diagnostic reports.
- **Follow-up:** Ansible Collection, versioned backups, Syslog and webhooks. Evaluate Terraform, gNMI and OpenConfig separately.

## v1.5.0 — Configuration backups and certificate management

- [Manage local backup generations and rotate gRPC server certificates](docs/operations/backup-certificates.md). Keep scheduling and rotation opt-in.
- Verify restore into a candidate, retention, expiry alerts and continued service during a failed certificate update.

The [security inventory](docs/development/v1.5-security.md) tracks later work including AAA, extended RBAC, audit, routing security, SBOMs and signing.

## Service provider networking proposal

- Test large MPLS L3VPN deployments, BGP route reflectors, many VRFs and tenant isolation.
- Exercise EVPN/VXLAN multihoming failures and SR-MPLS and SRv6 interoperability with other vendors' routers.
- Improve BGP FlowSpec operations and TWAMP quality monitoring. Measure NAT44 and NAT64 session scale.

## v2.0.0 — Next-generation architecture and large deployments

Preserve v1.x compatibility while exploring these designs and their feasibility:

- Stronger control and data plane separation, centralized management of multiple data planes, distributed configuration and router clusters
- Hitless upgrades, stateful HA and NAT session synchronization
- Large multitenant deployments, a plugin architecture and migration paths for redesigned APIs and configuration schemas

## Development and release policy

Maintain configuration and API compatibility within v1.x. Evaluate feature completion, required CI checks, regression tests and upgrade and rollback trials before release. Update English and Japanese documentation together, identifying tested builds, conditions, measurements, missed targets and untested scenarios.

[Changelog](CHANGELOG.md) · [Results and failures by OS](docs/operations/readiness.md) · [Upgrade, rollback and replay procedures](docs/operations/maintenance.md)
