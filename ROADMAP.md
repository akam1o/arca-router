# Roadmap

This document tracks planned feature work after the v0.5 production hardening
release. Delivered changes are tracked in [CHANGELOG.md](CHANGELOG.md).

## v0.6.x - Advanced Features

Focus: expand the hardened unified daemon into higher-level router features.

- **Multi-chassis / clustering**
  - Management-plane config model for cluster nodes and etcd sync
  - arca-routerd datastore backend selection for etcd-backed config synchronization
  - Runtime config synchronization through etcd running revision polling
  - Commit-time consistency guard between cluster sync config and the active etcd datastore backend
  - Cluster and config sync observability through Web UI status and Prometheus metrics
  - FRR VRRP config generation through the generated FRR configuration
  - VRRP Linux macvlan preparation for FRR vrrpd
  - FRR VRRP operational state polling for control-plane HA
  - VPP LCP cache reconciliation status through Web UI, Prometheus, and SNMP
  - Post-failover FRR/VPP convergence validation through Web UI, Prometheus, and SNMP
- **MPLS / VPN**
  - Management-plane config model for MPLS interfaces and L3VPN service stanzas
  - Commit-time safety gates for unsupported routing-instance southbound apply
  - MPLS interface label forwarding through VPP
  - L3VPN integration across FRR and VPP
  - Junos-like config model for VPN services
- **QoS / Traffic Engineering**
  - Management-plane config model for forwarding classes, traffic-control profiles, and interface bindings
  - VPP class-of-service profile binding for managed interfaces
  - Bound QoS profile visibility in interface operational state
  - VPP RX/TX queue placement telemetry for managed interfaces
  - Class-of-service intent status through CLI, Web UI, Prometheus, SNMP, and Grafana
  - Scheduler and policer enforcement deferred to v0.8 capability detection and fallback until supported VPP binapi coverage is available
- **Observability services**
  - Config-driven NETCONF listen port from `security netconf ssh port`
  - Live managed VPP interface status and counters in NETCONF `<get>`
  - Config-driven Prometheus service enablement for metrics and health checks
  - Config-driven SNMP service enablement for read-only SNMPv2c monitoring
  - VPP LCP reconciliation gauges in Prometheus, Web UI, and SNMP
- **Web UI**
  - Read-only browser-based monitoring and JSON status endpoint
  - Read-only running configuration API and dashboard preview
  - gRPC-backed validate and commit API integration
  - Browser-based configuration editor
  - Commit history API and dashboard panel
  - HTTP Basic authentication and RBAC integration

## v0.7.x - Core Router Parity

Focus: close common router feature gaps before adding more advanced overlays.

- **IPv6 parity**
  - Interface addresses, static routes, BGP IPv6, and OSPFv3
  - IPv6-aware route policy and prefix-list handling
  - CLI, gRPC, and NETCONF coverage for IPv6 configuration
- **VRF / routing instances**
  - Routing-instance data model
  - FRR VRF binding and VPP table mapping
  - Per-instance policy, import, and export controls
- **BFD**
  - BFD sessions for BGP, OSPF, static routes, and HA workflows
  - CLI, gRPC, and NETCONF configuration paths
  - Operational state and failure counters

## v0.8.x - Overlay and Streaming Telemetry (implementation complete)

Focus: deliver data-center overlay support and richer external observability.

- **EVPN / VXLAN**
  - L2/L3 VNI configuration model with CLI, validation, diff, and NETCONF/YANG coverage
  - FRR EVPN control-plane generation in the generated FRR configuration
  - VPP VXLAN L2/L3 multicast and unicast remote-VTEP dataplane plumbing
- **Streaming telemetry**
  - Structured gRPC telemetry event stream with JSON payload schemas for selected config, daemon, and routing state paths
  - Subscription path filtering, sample intervals, one-shot snapshots, and gRPC flow-control backpressure
  - OpenTelemetry OTLP/HTTP snapshot exporter example
  - Expanded stable event schemas for additional dataplane and protocol state changes
- **QoS dataplane enforcement**
  - VPP scheduler, policer, and counter capability detection
  - Interface metadata binding for output QoS policy intent when scheduler/policer services are unavailable
  - Operational QoS counter visibility through interface telemetry where VPP stats expose them
  - Version-specific fallback and diagnostics for the VPP 24.10 binapi surface
- **NMS integration**
  - Stable operational API shape for external systems
  - Telemetry payload schema registry for collector validation and routing
  - Integration examples for collectors and dashboards
- **Scale validation**
  - Route scale and telemetry cardinality regression coverage
  - NETCONF session count regression coverage
  - NMS telemetry snapshot timeout, payload byte, and event count guardrails

## v0.9.x - NETCONF/YANG and Operational Safety

Focus: mature management-plane correctness and operator safety.

- **Full YANG validation**
  - Schema-based semantic validation
  - Namespace-aware model traversal
  - XPath and subtree filter maturity
  - Externally advertised XPath filtering remains a safe absolute-path subset
    in v0.9: supported expressions are model-rooted paths with simple equality
    predicates, and the standard NETCONF `:xpath` capability is not advertised
  - Introduce an internal XPath engine to move the implementation toward Full
    XPath 1.0 behavior without advertising the standard capability yet
    - Candidate Go packages: `github.com/antchfx/xmlquery` with
      `github.com/antchfx/xpath`
    - Build complete `<get-config>` and `<get>` XML first, then evaluate XPath
      expressions against that XML and require a node-set result
    - Keep the engine experimental in v0.9 until NETCONF response shaping,
      safety limits, and client compatibility are proven
- **NETCONF maturity**
  - Candidate/running semantics hardening
  - Capability advertisement accuracy
  - Interoperability tests with external NETCONF clients: required `ncclient`
    PR CI plus scheduled/manual Junos PyEZ (`junos-eznc`) smoke coverage
- **Operational safety**
  - Config backup and restore
  - Startup config and rollback archive
  - NETCONF startup datastore is intentionally not advertised in v0.9; daemon
    startup continues to load the persisted running snapshot or config file, and
    NETCONF `<startup/>` RPC targets remain `operation-not-supported`
  - Upgrade preflight checks
  - Failed commit diagnostics
  - QoS enforcement preflight, rollback, and post-commit diagnostics
- **Change impact preview**
  - Route-policy and route-map dry-run
  - Route diff summaries before commit
  - Warnings for disruptive changes

## v0.10.x - Stabilization and Compatibility

Focus: complete final pre-stable stabilization and compatibility work.

- **Security hardening**
  - TLS/mTLS for gRPC (implemented for optional TCP listener; Unix socket remains the default local transport)
  - Token or API key authentication for automation (implemented for Web/NMS API Bearer and `X-API-Key` access)
  - RBAC audit export (implemented for admin-only Web API export)
  - Crypto policy alignment where required (implemented for etcd and gRPC TLS policy)
- **Upgrade path**
  - Supported upgrades from previous minor releases
  - Datastore schema migration guardrails
  - Package preflight checks (implemented for packaged install path detection in `arca check upgrade`)
  - Rollback guidance for failed upgrades (implemented in `arca check upgrade` output and compatibility docs)
  - NETCONF startup datastore support is intentionally out of scope; `:startup`
    is not advertised and `<startup/>` RPC targets return
    `operation-not-supported`
- **Compatibility guarantees**
  - CLI and configuration compatibility policy
  - API versioning and deprecation policy
  - Supported VPP and FRR version matrix
  - Standard NETCONF `:xpath` support advertises
    `urn:ietf:params:netconf:capability:xpath:1.0` in `<hello>` by default
    after ncclient/libnetconf2 evidence covers interoperability expectations,
    DoS guardrails, and external client behavior
- **Long-run soak and failure testing**
  - HA failover soak (manual runbook documented; lab execution deferred to v0.11)
  - FRR and VPP restart recovery (manual runbook documented; lab execution deferred to v0.11)
  - Datastore lock recovery (startup cleanup covered in tests; release runbook documented)
  - Resource leak and churn testing (manual runbook documented; lab execution deferred to v0.11)
- **Release readiness**
  - Documentation freeze (checklist documented; final release sign-off records
    accepted v0.11 deferred gates)
  - Support matrix (published through compatibility policy and release readiness docs)
  - Operational runbooks (v0.10 runbook documented)

## v0.11.x - Debian Lab Validation

Focus: validate arca-router on real Debian hosts and fix what the lab exposed.

- **Lab validation**
  - Two KVM VMs (Debian 12.15 with FRR 8.4.4, Debian 13.8 with FRR 10.3) on
    VPP 24.10 from the FD.io bookworm repository, linked back-to-back through
    `af_packet`
  - Verified eBGP IPv4/IPv6 with import/export policy, OSPFv2/OSPFv3, BFD,
    VRRP failover and preempt, VRF, MPLS enablement, restart recovery of
    VPP/FRR/arca-routerd, NETCONF (ncclient), gRPC mTLS role mapping, Web/API
    RBAC, SNMP, and Prometheus
- **Platform**
  - Debian 12 and Debian 13 (amd64); RHEL-family x86_64 el9/el10 RPMs are
    also published
  - FRR applied through `frr.conf` and `frr-reload.py`; the mgmtd transactional
    backend was removed because FRR mgmtd cannot apply BGP, OSPF, BFD, or VRRP
  - Package configures FRR group and `/etc/frr` access and disables VPP's
    `vrrp_plugin.so`
  - `af_packet` interface driver for kernel netdevs such as virtio NICs
- **Fixes**
  - Persisted configuration re-applied to VPP and FRR at startup
  - Management services follow `system services` / `security netconf` on commit
  - Junos BGP semantics (`no bgp ebgp-requires-policy`), protocol
    redistribution from export policies, and soft refresh after policy changes
  - Linux VRF devices for routing instances; MPLS table created automatically
  - NETCONF users synced from `security users`; lock handling after commit
- **Future work**
  - EVPN end-to-end: FRR learns VNIs only from kernel VXLAN devices, so EVPN
    routes are not exchanged with VPP VXLAN tunnels yet
- **v0.11.1**
  - RHEL 10 family support (AlmaLinux 10 / Rocky Linux 10 / RHEL 10): setup
    guide with VPP 24.10 RPM build, SELinux modules and NetworkManager
    integration in the RPM

## v0.11.x - Deferred Lab Compatibility Gates

Focus: complete the gates intentionally deferred from v0.10 because they need a
dedicated lab environment.

- **Lab execution**
  - Execute HA failover soak on clustered packages and attach convergence,
    daemon log, and metrics evidence
  - Execute FRR and VPP restart recovery on release-candidate packages with
    protocol neighbors or traffic generation
  - Execute 24-hour resource churn and leak checks with CLI, NETCONF, Web/NMS,
    and telemetry traffic
- **NETCONF compatibility**
  - Keep startup datastore intentionally unsupported unless a future design
    reopens it with independent storage, migration, lock, validate, and
    copy-config semantics.
  - Re-run standard XPath evidence when client libraries or XPath DoS guardrails
    change.

## v0.12.x - VPP 26.10

Focus: move the dataplane from VPP 24.10 to the VPP 26.10 release series.

- **VPP 26.10 support**
  - arca-routerd accepts only the VPP 26.10 release series at connect
  - Packages depend on VPP `>= 26.10, < 27.0`; Debian installs come from the
    FD.io `fdio/2610` repository
- **Regenerated binapi**
  - All Go binapi in `pkg/vpp/binapi` generated from the VPP 26.10 API files
    with `scripts/generate-binapi.sh`; govpp's bundled binapi is no longer used
- **AVF via iavf**
  - The `avf` interface driver attaches the VF through VPP's device
    infrastructure and the `iavf` driver (`vpp-drivers`), since VPP 26.10
    removed the `avf` plugin
- **RHEL 10 family**
  - Setup guide builds VPP 26.10 RPMs from source

## EVPN/VXLAN milestones

1. Establish a repeatable two-host L2 dataplane test. Verify static VXLAN
   forwarding, MAC learning, the effective MTU and cleanup using VPP 26.10.
2. Isolate the control plane. Test VNI discovery, Type 3 (IMET) routes and
   Type 2 MAC advertisement and withdrawal between two FRR versions.
3. Connect the planes. Dynamic VNIs automatically import remote
   VTEPs and MACs into VPP and removes them on withdrawal.
4. With `access-interface` the plugin provisions the Linux VNI and exports
   local VPP MACs. The [three-router lab](docs/vxlan-lab.md) verifies full-mesh
   forwarding, selective withdrawal and rejoining after a VNI config change.
5. With or without EVPN, the daemon detects VPP replacement and replays committed
   state with rediscovered interface indices. The isolated restart lab
   verifies automatic tunnel and MAC recovery.
6. Persisted startup resumes matching dynamic VNIs after daemon SIGKILL.
   The three-router lab checks BUM replication, split horizon, withdrawal
   before a MAC move and an overlapping move triggered by tenant traffic.
7. The mobility lab exercises repeated moves, per-MAC suppression and timed
   recovery. IPv4 symmetric IRB passes six-direction forwarding and selective
   Type 5 withdrawal and restoration using a dedicated L3 VNI.
8. Managed IRB provisions Linux VNIs and access gateways, originates dual-stack
   networks and reconciles equal-cost paths. The disposable three-leaf lab
   exercises forwarding-state adoption, path withdrawal, recovery and drain.
9. Exercise real daemon SIGKILL with dual-stack tenants, overlapping address
   spaces across VRFs, and long-running churn. Verify upgrades against FRR
   and VPP releases before declaring managed IRB stable.
