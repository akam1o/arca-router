# Roadmap

English | [日本語](ROADMAP.ja.md)

[v1.0.0](CHANGELOG.md) prioritizes forwarding during configuration changes
and reversible upgrades. The v1.1 and v1.2 milestones below reflect the
original plan. Route diagnostics, IPv6 punt checks and the HA and BGP
tests shipped together in v1.0.0.

## v1.2.1 — Revised recovery targets

The maximum reply gap during a single-instance restart includes both VPP shutdown and startup and recovery by arca-router. The old 500 ms restart target is no longer a P0 criterion for arca-router. Instead, prioritize failover to a standby through BFD and VRRP integration.

The 100 ms advertisement interval used in earlier lab trials was an explicit VRRPv3 setting, not a BGP route advertisement timer. Keep the default intervals and evaluate using BFD path failure detection to trigger VRRP failover.

| Scenario | Measurement | Future target |
| --- | --- | --- |
| P0 · HA failover | Failure to forwarding on the standby. Measure primary status reporting separately | Within 500 ms (previously one second) |
| P1 · Single-instance VPP restart | Maximum reply gap during planned restarts and abrupt stops | Within one second (previously 500 ms) |
| VPP failure detection | Failure to detection by arca-routerd | Within 100 ms |
| Configuration recovery | New VPP API availability to completion of configuration replay | Within 500 ms |
| Individual arca-routerd and FRR restarts, etcd quorum loss | Continuous probes during each failure | Maintain zero reply sequence gaps |

Measure shutdown, startup, link recreation and configuration recovery separately. Investigate startup improvements with upstream VPP. Recovery logs report `pid_to_restore_ms` from the first observation of the new PID through configuration recovery, including retries. This excludes the delay between API availability and that observation, so it cannot establish compliance on its own. Historical results retain their original criteria.

## Original targets and results for v1.0.1–v1.2.0

`1.2.0~dev` identifies test builds. See the [per-OS results and failures](docs/operations/readiness.md).

| Order | Goal | Criteria and progress |
| --- | --- | --- |
| 1 · v1.0.1 | Bulk changes and reversible upgrades | `fbdddd3` passed three runs per OS from v1.0.0, including static 10k, restored packages, SQLite, VPP startup files, unchanged VPP invocation and 9,000/9,000 replies in total. |
| 2 · v1.1.0 | Shorter interruptions | VRRP resumed in 399–798 ms across all six `fbdddd3` trials on both OSes. All 24 VPP restarts missed 500 ms: 640–812 ms with the standard lab plugins and 524–860 ms with ten plugins. |
| 3 · v1.2.0 | 100,000 BGP prefixes per family | At 16 MiB effective, `fbdddd3` passed staged growth to 100k and full withdrawal on both OSes. Maximum gaps: Debian 12 446.690 ms, Debian 13 560.044 ms. Three repeated 15k changes per OS also passed. Earlier Debian 12 gap failures remain documented. |

## Original milestones through v1.0.0

**Development snapshot `0931548` (2026-12-15).** See the
[Debian test results and package hashes](docs/operations/readiness.md)
and [replay and recovery procedures](docs/operations/maintenance.md).
On each OS, three fresh guests passed upgrade and rollback and the
10,000-route static test using package defaults. Isolated tests reproduced
both types of route synchronization incidents and exercised a three-member
etcd partition. The largest passing staged BGP run was 25,000 routes per
address family on both systems. The results apply to virtual interfaces
and the measured batch sizes; physical NIC validation is still open.

## v1.0.0 — Production readiness

Target Debian 12 and 13 (amd64), VPP 26.10 and SQLite schema 2.
Preserve documented `set` syntax and NETCONF configuration XML across
v1.x under the [compatibility policy](docs/compatibility.md#compatibility-guarantees).

### P0 — Keep existing traffic flowing during route changes

On Debian 12, all six dynamic ARP runs in the paired neighbor test
converged, yet all six lost replies between successful probes.
Splitting changes into five batches also failed to eliminate Netlink loss.

1. Compare the default receive buffer with a persistent configuration
   targeting an effective 8 MiB. Check the actual size after restart.
2. Repeat the [10,000-route test](docs/operations/maintenance.md#test-static-route-scale)
   on both systems using the proposed package defaults, dynamic ARP and
   one batch each for addition and withdrawal.
3. Require matching zebra, Linux and VPP tables, `--require-clean-netlink`
   and no sequence gaps on the continuous probe to an existing destination
   in every run. Record initial ARP resolution separately.

### P0 — Verify the release candidate

- On both systems, rehearse the v0.20.0 upgrade and restore the old
  packages and SQLite backup. Verify the saved commit ID and forwarding.
- Compare the candidate with the [validation results](docs/operations/readiness.md).
  Recheck affected restart, VRRP and management tests. The nine-hour
  Debian 13 run meets the duration target.
- Publish the candidate revision, package hashes, results by OS, known
  limitations and rollback instructions before tagging.

## Work brought forward into v1.0.0

| Priority | Deliverable | Completion criteria |
| --- | --- | --- |
| P1 · v1.1 | Diagnose route synchronization from the CLI and Prometheus | Reproduce a notification loss and a persistent table mismatch separately. Show when each occurred and verify recovery against the lab logs. |
| P1 · v1.1 | Automate upgrade checks | Check live VPP IPv6 punt feature order locally. Distinguish valid, invalid and unavailable results in fixture tests. |
| P2 · v1.2 | Extend HA coverage beyond one etcd member and one-way traffic | Test quorum loss, network partition and rejoin with three members. Record both traffic directions, write availability and configuration versions after recovery. |
| P2 · v1.2 | Establish routing scale limits | Increase IPv4 and IPv6 BGP workloads in steps with multiple next hops. Publish the largest passing workload per OS with convergence time, loss and memory use. |

## In parallel — Physical NIC validation

Run [NIC-01 and NIC-02](docs/physical-nic-lab.md) when hardware is available.
Start with IPFIX accounting and per-class forwarding under congestion.
Evaluate native VPP traffic management only on a supported driver and
record the NIC, firmware and recovery results before claiming support.
