# Observability

[v1.4 monitoring plan](../development/v1.4-monitoring.md) · [v1.4 監視計画](../development/v1.4-monitoring.ja.md)

arca-routerd exposes optional read-only observability endpoints. They are disabled by default.

## Prometheus

Start the daemon with a Prometheus listen address:

```bash
arca-routerd --metrics-listen=:9090
```

Prometheus can also be enabled from running configuration:

```text
set system services prometheus enabled true
set system services prometheus listen-address 127.0.0.1
set system services prometheus port 9090
```

Endpoints:

- `GET /metrics`
- `GET /healthz`

Exported metrics:

- `arca_routerd_up`
- `arca_routerd_uptime_seconds`
- `arca_routerd_go_heap_live_bytes` (live heap at the last completed garbage collection)
- `arca_routerd_go_gc_cycles_total` (completed collections since startup)
- `arca_routerd_go_goroutines` (current goroutine count)
- `arca_router_config_version`
- `arca_router_config_sync_etcd_enabled`
- `arca_router_config_sync_etcd_healthy`
- `arca_router_config_sync_etcd_revision`
- `arca_router_config_sync_running_revision`
- `arca_router_config_sync_error`
- `arca_router_config_sync_last_check_timestamp_seconds`
- `arca_router_config_sync_last_apply_timestamp_seconds`
- `arca_router_cluster_enabled`
- `arca_router_cluster_nodes`
- `arca_router_cluster_sync_etcd_configured`
- `arca_router_cluster_sync_aligned`
- `arca_router_overlay_evpn_configured`
- `arca_router_overlay_evpn_vnis`
- `arca_router_overlay_evpn_l2_vnis`
- `arca_router_overlay_evpn_l3_vnis`
- `arca_router_overlay_evpn_multicast_vnis`
- `arca_router_ha_configured`
- `arca_router_ha_converged`
- `arca_router_ha_vrrp_groups`
- `arca_router_ha_convergence_issues`
- `arca_router_frr_vrrp_configured_groups`
- `arca_router_frr_vrrp_observed_groups`
- `arca_router_frr_vrrp_active_groups`
- `arca_router_frr_vrrp_issues`
- `arca_router_frr_vrrp_error`
- `arca_router_frr_vrrp_last_check_timestamp_seconds`
- `arca_router_frr_bfd_configured_peers`
- `arca_router_frr_bfd_observed_peers`
- `arca_router_frr_bfd_up_peers`
- `arca_router_frr_bfd_down_peers`
- `arca_router_frr_bfd_session_down_events`
- `arca_router_frr_bfd_rx_fail_packets`
- `arca_router_frr_bfd_issues`
- `arca_router_frr_bfd_error`
- `arca_router_frr_bfd_last_check_timestamp_seconds`
- `arca_router_vpp_lcp_pairs`
- `arca_router_vpp_lcp_inconsistencies`
- `arca_router_vpp_lcp_reconcile_error`
- `arca_router_vpp_lcp_last_reconcile_timestamp_seconds`
- `arca_router_vpp_netlink_available`, `arca_router_vpp_netlink_last_sample_timestamp_seconds`
- `arca_router_vpp_netlink_socket_drops`, `arca_router_vpp_netlink_observed_drops_total`
- `arca_router_vpp_netlink_replacements_total`, `arca_router_vpp_netlink_last_replacement_timestamp_seconds`
- `arca_router_vpp_netlink_last_drop_timestamp_seconds`
- `arca_router_route_watch_state{destination,state}` (only with `--route-watch`; one of `ok`, `pending`, `mismatch`, `unavailable` is 1)
- `arca_router_route_watch_checked_timestamp_seconds{destination}`
- `arca_router_route_watch_last_mismatch_timestamp_seconds{destination}`
- `arca_router_route_watch_last_recovery_timestamp_seconds{destination}`
- `arca_router_route_watch_prefix_available{destination,source}`, `arca_router_route_watch_prefix_equal{destination,pair}` (only available pairs)
- `arca_router_zebra_process_observed`, `arca_router_zebra_process_changes_total`, `arca_router_zebra_checked_timestamp_seconds` (requires `--route-watch`)
- `arca_router_zebra_netlink_candidate_available`, `arca_router_zebra_netlink_candidate_socket_drops`, `arca_router_zebra_netlink_candidate_observed_drops_total` (requires `--route-watch`; subscription match only, socket ownership unverified)
- `arca_router_class_of_service_configured`
- `arca_router_class_of_service_forwarding_classes`
- `arca_router_class_of_service_traffic_control_profiles`
- `arca_router_class_of_service_interface_bindings`
- `arca_router_class_of_service_intent_only`
- `arca_router_class_of_service_metadata_binding_supported`
- `arca_router_class_of_service_queue_scheduler_supported`
- `arca_router_class_of_service_policer_supported`
- `arca_router_class_of_service_counters_supported`
- `arca_router_class_of_service_capability_error`
- `arca_router_class_of_service_capability_last_check_timestamp_seconds`
- `arca_router_netconf_active_sessions`
- `arca_router_netconf_active_connections`
- `arca_router_netconf_total_connections`
- `arca_router_netconf_successful_handshakes`
- `arca_router_netconf_failed_handshakes`
- `arca_router_netconf_listening`

The two handshake metrics are counters. Prometheus 2.53.3 can warn that
their names lack a conventional counter suffix when Grafana computes `rate()`.
Check `# TYPE` in `/metrics` to confirm the type. The v1 names are preserved.

The packaged Grafana dashboard is installed at:

```text
/usr/share/arca-router/grafana/arca-routerd-dashboard.json
```

Import the JSON in Grafana and select the Prometheus data source. Export
local edits before replacing an existing dashboard with UID `arca-routerd`.
The v1.4.0 DEBs ship dashboard revision 4. Revision 5 in v1.4.1
uses **Disabled** for inactive etcd sync and **Not configured** for inactive
HA and CoS. On revision 4, check the corresponding enablement gauges before
interpreting `Unhealthy`, `Issues` or `Enforced`.

The 12 panels added in revision 4 cover VPP recovery, VRRP role changes, Netlink
events, BGP sessions and prefixes, sample age and availability. Read the
step charts by instance: a rise records an observed event count increase,
and restarting routerd resets the counters. API timeouts and process exits
can overlap. Restore duration is measured in milliseconds from replacement
PID observation through successful replay. Use separate probes for packet
forwarding recovery.

The four event time panels use instant queries and exclude zero timestamps.
Check sample availability and age before interpreting a gap. BGP data is
split by family; a complete withdrawal shows zero, while an unavailable
summary omits the received prefix series. VRRP age measures time since
the last check attempt; BGP and Netlink use the last successful sample.

### Prometheus alerts (v1.4 development)

The DEB ships an optional rule file. Copy it to the Prometheus host if
needed. Merge these entries into the existing Prometheus configuration.
This example uses a local routerd listener on port **9091** to leave port
9090 free for Prometheus. Set the routerd listener accordingly.

```yaml
rule_files:
  - /usr/share/arca-router/prometheus/arca-routerd.rules.yml
scrape_configs:
  - job_name: arca-routerd
    scrape_interval: 15s
    static_configs:
      - targets: ['127.0.0.1:9091']
```

Run `promtool check config /etc/prometheus/prometheus.yml` before reloading
Prometheus. Check the Rules page and configure notification routing separately
in Alertmanager. If using another job name, edit the `up` selector in a
site-managed copy. A target removed from discovery no longer produces `up`.

| Alert (prefix `ArcaRouter`) | Severity | Condition |
|---|---|---|
| `ScrapeFailed` | critical | Scrapes fail for 1 minute |
| `GRPCCertificateExpiring` | warning | Active gRPC server leaf has at most 30 days left for 1 minute (v1.5) |
| `GRPCCertificateReloadFailed` | critical | [Verified rotation](backup-certificates.md) fails for 1 minute (v1.5) |
| `EtcdSyncFailed` | critical | Enabled sync lacks a healthy, error-free status for 1 minute |
| `BGPSummaryUnavailable` | warning | A configured family has incomplete data or a sample at least 45 seconds old for 1 minute |
| `BGPPeerDown` | critical | A fresh, complete family has fewer established than configured peers for 1 minute |
| `VPPProcessExit` | warning | VPP exit counter increased in the last 5 minutes |
| `ZebraProcessChange` | warning | Observed zebra identity changed in the last 5 minutes (`--route-watch`) |
| `VPPReplayFailed` | critical | Replay failure counter increased in the last 5 minutes |
| `NetlinkDrops` | warning | Observed drop counter increased in the last 5 minutes |
| `VPPNetlinkReplacement` | warning | VPP route socket changed in the last 5 minutes, including planned VPP restarts |
| `ZebraCandidateDrops` | warning | Drops increased on a matching route socket in the last 5 minutes (`--route-watch`, ownership unverified) |
| `RouteMismatch` | warning | A `--route-watch` destination remains in mismatch for 1 minute |

Rules run every 15 seconds. Keep the router and Prometheus clocks synchronized.
Adjust the freshness threshold for slower scrapes. Event alerts can remain
active after recovery until the increase leaves the window. VRRP changes
and zero BGP prefixes alone do not trigger alerts. Run `make prometheus-test`
in the source tree to check the rules against synthetic samples.

A socket can disappear between samples before the monitor observes its
final drops. Check process changes and socket replacements even when drop
counters stay flat. A replacement alone does not prove loss. Correlate
candidate drops with zebra's `recvmsg overrun` logs and verify both
families in zebra, Linux and VPP before taking action.

### BGP unicast summaries (v1.4 development)

While the Prometheus endpoint is enabled and unicast peers are configured,
routerd runs `show bgp summary json` every five seconds with a two-second
deadline. Scrapes read cached values. Only configured default VRF unicast
peers count. The five gauges below use the prefix `arca_router_frr_bgp_`
and a single `family` label (`ipv4` or `ipv6`).

| Name | Meaning |
|---|---|
| `configured_peers` | Number of configured peers in this family |
| `available` | 1 for a complete sample, 0 when disabled, pending or unavailable |
| `last_success_timestamp_seconds` | Unix time of the last complete sample, initially zero; resets when the configured peer set changes |
| `established_peers` | Peers whose FRR state is Established |
| `received_prefixes` | Sum of FRR `pfxRcd` across peers; duplicate prefixes count once per peer |

The last two series are omitted for an unavailable family. A missing configured
peer or an Established peer without `pfxRcd` makes that family unavailable.
A reported Idle peer counts as configured and down. A complete withdrawal
can produce zero prefixes while all sessions remain established. The sum
does not measure unique routes or FIB installation.

For example, to check for fewer established peers than expected using a
recent sample:

```promql
(arca_router_frr_bgp_established_peers < arca_router_frr_bgp_configured_peers)
and (arca_router_frr_bgp_available == 1)
and (time() - arca_router_frr_bgp_last_success_timestamp_seconds < 15)
```

Monitor missing or stale summaries separately for families with
`arca_router_frr_bgp_configured_peers > 0`. Check the Prometheus target's
`up` series for scrape failures.

### VRRP role changes (v1.4 development)

These series aggregate local group transitions across IPv4 and IPv6:

| Metric | Type |
|---|---|
| `arca_router_frr_vrrp_master_transitions_total` | Counter, Backup → Master |
| `arca_router_frr_vrrp_backup_transitions_total` | Counter, Master → Backup |
| `arca_router_frr_vrrp_last_master_transition_timestamp_seconds` | Gauge, last observation of a change to Master |
| `arca_router_frr_vrrp_last_backup_transition_timestamp_seconds` | Gauge, last observation of a change to Backup |

Timestamps are Unix seconds, zero until observed. Counters reset on daemon
restart. Initial samples, FRR configuration apply or rollback and the first
valid sample after a missing, inactive or failed observation establish a
baseline. Only consecutive active roles count. An initial election can
include a Backup → Master transition. A killed master cannot report demotion.

Use `increase(arca_router_frr_vrrp_master_transitions_total[10m])` per instance
to investigate elections. A role change between FRR samples can be missed.
Use UDP probes to time forwarding recovery.

### VPP recovery (v1.4 development)

With the VPP plugin active, `/metrics` reads these observations from memory.
Counters start at zero when routerd starts. The names below share the
`arca_router_vpp_` prefix.

| Name | Type | Interpretation |
|---|---|---|
| `process_exits_total` | counter | Detected local VPP exits |
| `api_timeouts_total` | counter | First warning in each API timeout episode |
| `replay_failures_total` | counter | Failed replay attempts after replacement PID verification |
| `replay_successes_total` | counter | Successful configuration replays on a replacement PID |
| `last_restore_timestamp_seconds` | gauge | Unix time of last successful replay; initially zero |
| `last_pid_to_restore_seconds` | gauge | First observed replacement PID to successful replay, including retries; absent before first success |

An exit can also trigger an API timeout. Do not sum these counters to
count outages. Same-PID reconnection and initial configuration do not count
as replays. Failed attempts leave the last successful measurements intact.
The duration matches `pid_to_restore_ms` in seconds and excludes time before
the first PID observation. Use independent probes for forwarding downtime.

For example, `increase(arca_router_vpp_replay_failures_total[5m]) > 0`
shows recent failed attempts, including those followed by a successful retry.
Check `arca_router_vpp_last_restore_timestamp_seconds` alongside the duration.

### Route notifications

`arca show lcp` and Prometheus share a one-second daemon sampler. It matches
the `linux-cp netlink route socket` inode in VPP `show file` to the subscribed
NETLINK_ROUTE socket in `/proc/net/netlink`. Scrapes use the cached result.
Check `available` and sample age first. An unavailable sample omits
`socket_drops` but preserves the previous successful timestamp and totals.

`socket_drops` is the current socket's kernel counter. `observed_drops_total`
counts increases since the daemon's initial baseline, including drops on a
newly seen socket. `replacements_total` records inode changes independently.
If the old socket disappears between samples, even a zero drop total can
accompany lost notifications. A VPP restart also changes the socket.
Event timestamps are observation times in Unix seconds (zero until observed).
Compare with VPP logs and `arca show forwarding-path` before concluding
that a route is missing. LCP pair consistency alone does not verify routes.

Source path:

```text
observability/grafana/arca-routerd-dashboard.json
```

## gRPC Telemetry Stream

The internal Unix socket gRPC API exposes `TelemetryService.GetTelemetryCatalog` for stream discovery and `TelemetryService.SubscribeTelemetry` for local collectors and NMS sidecars. The catalog returns the event schema version, payload encoding, default paths, default/min/max sample interval hints in milliseconds, supported paths, descriptions, cardinality hints, per-path payload schema IDs, accepted aliases, and default membership. `GetTelemetryCatalog` accepts repeated path, cardinality, payload schema, and payload encoding filters plus a default-only filter when collectors only need a subset of the advertised paths; path filters match canonical paths or aliases such as `/evpn`. Events use the `arca.telemetry.v1` schema envelope with `sequence`, `timestamp`, `path`, `cardinality`, `payload_schema`, `event_type`, `encoding`, `json_payload`, and `payload_bytes` fields. Payloads are encoded as JSON. The `/class-of-service` payload includes VPP QoS capability support, diagnostics, errors, and last-check time alongside CoS intent.

Supported paths:

- `/system`
- `/config/running`
- `/interfaces`
- `/routes`
- `/routing/bgp/neighbors`
- `/routing/ospf/neighbors`
- `/routing/ospf3/neighbors`
- `/routing-instances`
- `/overlays/evpn`
- `/class-of-service`
- `/bfd`
- `/lcp`
- `/ha`

Subscriptions can select paths, set a sample interval, or request a one-shot snapshot. Empty path selection defaults to `/system` and `/config/running`. The server writes directly to the gRPC stream, so gRPC flow control is the backpressure boundary and arca-routerd does not build unbounded event buffers.

Local operators can inspect the same stream through the CLI. The command prints one JSON envelope per line:

```bash
arca show telemetry paths
arca show telemetry paths live
arca show telemetry paths default
arca show telemetry paths path /evpn
arca show telemetry paths cardinality per-route
arca show telemetry paths live payload-schema arca.telemetry.routes.v1
arca show telemetry paths encoding json
arca show telemetry path /system path /interfaces
arca show telemetry path /routes interval 5s count 3
arca show telemetry path /overlays/evpn
arca show evpn
```

`arca show telemetry paths` prints the same local path catalog used by the stream implementation, including sample interval hints, cardinality hints, payload schema IDs, default membership, and descriptions, without requiring a daemon connection. It accepts `default`, `path <path-or-alias>`, `cardinality <hint>`, `payload-schema <id>`, and `encoding <encoding>` filters. `arca show telemetry paths live` queries `TelemetryService.GetTelemetryCatalog` from the connected daemon and pushes those filters into that RPC.

## Web UI

Start the read-only Web UI with an explicit listen address:

```bash
arca-routerd --web-listen=127.0.0.1:8080
```

It can also be enabled through configuration:

```text
set system services web-ui enabled true
set system services web-ui listen-address 127.0.0.1
set system services web-ui port 8080
```

Endpoints:

- `GET /`
- `GET /api/config`
- `GET /api/config/history`
- `GET /api/status`
- `GET /api/nms/v1/status`
- `GET /api/nms/v1/telemetry/paths`
- `GET /api/nms/v1/telemetry/schemas`
- `GET /api/nms/v1/telemetry/snapshot`
- `POST /api/config/validate`
- `POST /api/config/commit`

The Web UI is intended for trusted management networks. It exposes the same daemon status used by the metrics endpoint, including datastore backend, etcd config sync health, cluster sync alignment, EVPN/VXLAN overlay intent counts, FRR VRRP and BFD operational state, class-of-service intent with VPP QoS capability diagnostics, HA convergence, and VPP LCP reconciliation state. It also exposes the running configuration in set-command format through `/api/config`, renders it in the dashboard editor, shows recent commit history from `/api/config/history`, and can validate or commit edited set-command text.

`/api/nms/v1/status` returns the same read-only operational status in a schema-versioned envelope with `schema_version`, `generated_at`, `resource`, and `data` fields. External NMS collectors should use this endpoint when they need a stable API shape instead of scraping the dashboard page.
`/api/nms/v1/telemetry/paths` returns the supported structured telemetry paths, `generated_at`, the filtered `path_count`, default path set, event schema version, payload encoding, default/min/max sample interval hints in milliseconds, per-path cardinality hints, payload schema IDs, and accepted aliases so collectors can discover stream inputs before subscribing over gRPC or invoking the CLI for local validation. The endpoint accepts `default=true` plus repeated or comma-separated `path`, `cardinality`, `payload_schema`, and `encoding` query parameters to return a filtered catalog; empty filter values are ignored, and path filters match canonical paths or aliases, for example `?path=/evpn`.
`/api/nms/v1/telemetry/schemas` returns the structured telemetry payload schema registry for collector validation and routing. The envelope includes `generated_at`, `default_paths`, default/min/max sample interval hints, and the filtered `schema_count`. Each schema entry includes the telemetry path, description, cardinality hint, payload schema ID, accepted aliases, default membership, and stable top-level JSON field names with type hints and descriptions. The endpoint accepts the same `default=true`, `path`, `cardinality`, `payload_schema`, and `encoding` filters as the path catalog.
`/api/nms/v1/telemetry/snapshot` returns a one-shot structured telemetry snapshot for HTTP-only collectors. Use repeated `path` query parameters, for example `?path=/system&path=/interfaces`; when no metadata filter is provided, omitting `path` uses the same default telemetry paths as the gRPC stream. `default=true`, `cardinality`, `payload_schema`, and `encoding` apply the same normalized catalog metadata filters directly to the snapshot path set, for example `?cardinality=per-route&payload_schema=arca.telemetry.routes.v1`. `timeout` defaults to `5s` and is capped at `30s`. `max_payload_bytes` defaults to `8388608` and is capped at `67108864`; `max_events` defaults to `64` and is capped at `1024`. The response echoes `generated_at`, `default_paths`, default/min/max sample interval hints, `event_count`, total `payload_bytes`, per-event `cardinality`, `payload_schema`, and `payload_bytes`, `max_payload_bytes`, `max_events`, and `timeout_ms`.

An HTTP-only collector example is included in `examples/nms`. It decodes catalog, schema, and snapshot default paths plus sample interval hints, validates NMS status envelope metadata, the status `data` object, required status data fields, status build metadata, sections, nested section fields, optional status arrays, non-empty status text, optional RFC3339 status section timestamps and generated_at timing bounds, optional status diagnostic metadata, status datastore consistency, status state and boolean consistency, status sync consistency, status counter relationships, status QoS capability diagnostics, and status aggregate counts, telemetry discovery, snapshot envelope metadata, RFC3339 `generated_at` timestamps, snapshot event timing bounds, catalog path metadata, known path alias, cardinality, and payload schema mappings, schema registry entries, unique payload field names and supported type declarations, and per-event snapshot sequence, timestamp, path, cardinality, payload schema, encoding, and payload byte metadata, checks telemetry result counts, unique absolute default path lists and sample interval hints, unique emitted paths, payload byte totals, and non-negative capped advertised guardrails against decoded data, can pass include-default, path, cardinality, payload schema, or encoding filters into telemetry catalog and schema discovery, and pushes the same include filters directly to the snapshot endpoint when catalog exclusion or discovery is not needed. Schema discovery responses also echo default paths and sample interval hints for collectors that validate payloads before choosing a polling set. It can also exclude selected paths, aliases, cardinalities, payload schema IDs, or encodings before requesting a bounded snapshot; exclusions resolve catalog aliases before matching metadata. When exporting snapshots to OTLP/HTTP logs, the collector adds `arca.telemetry.cardinality` and `arca.telemetry.payload_schema` as log attributes.

HA convergence is evaluated when chassis clustering is enabled and at least one VRRP group is configured. The status is converged only when there are at least two cluster nodes, etcd cluster sync is configured and aligned with the daemon datastore, the etcd config synchronizer is healthy, FRR VRRP operational state reports every configured group as active, and VPP LCP reconciliation has run without errors or inconsistencies.

When the running configuration contains password-backed `security users`, the Web UI requires HTTP Basic authentication. Automation can also use `arca-routerd --web-api-token-file=<path>` with a `0600` file containing one `name:role:token` or `name:role:sha256:<hex>[:not-after=<RFC3339>]` entry per line. Plain token values must be at least 32 characters, must not contain whitespace, and should be generated from random bytes, for example `openssl rand -base64 32`. Prefer storing `sha256:<hex>` token hashes in the file, with `not-after` for bounded rotation windows; clients still present the original token as `Authorization: Bearer <token>` or `X-API-Key: <token>`. During request authentication the daemon checks token file metadata and reloads the file when it changes, so atomic file replacement can rotate or revoke tokens without restarting the daemon. The `read-only`, `operator`, and `admin` roles can access the read-only dashboard and API endpoints.

```bash
curl -u monitor:ReadOnly789 http://127.0.0.1:8080/api/status
curl -H "Authorization: Bearer ${NMS_TOKEN}" http://127.0.0.1:8080/api/status
curl -u monitor:ReadOnly789 http://127.0.0.1:8080/api/nms/v1/status
curl -u monitor:ReadOnly789 http://127.0.0.1:8080/api/nms/v1/telemetry/paths
curl -u monitor:ReadOnly789 'http://127.0.0.1:8080/api/nms/v1/telemetry/schemas?path=/evpn'
curl -u monitor:ReadOnly789 'http://127.0.0.1:8080/api/nms/v1/telemetry/snapshot?path=/system&path=/interfaces&path=/overlays/evpn&timeout=5s&max_payload_bytes=8388608&max_events=64'
curl -u monitor:ReadOnly789 http://127.0.0.1:8080/api/config
curl -u monitor:ReadOnly789 http://127.0.0.1:8080/api/config/history
```

Configuration writes require an `operator` or `admin` role. The Web API uses the same internal gRPC candidate workflow as the CLI: create a session, acquire the candidate lock, edit candidate text, validate, diff, and commit.

```bash
curl -u operator:OpPass456 \
  -H 'Content-Type: application/json' \
  -d '{"config_text":"set system host-name edge02"}' \
  http://127.0.0.1:8080/api/config/validate

curl -u operator:OpPass456 \
  -H 'Content-Type: application/json' \
  -d '{"config_text":"set system host-name edge02","message":"web update"}' \
  http://127.0.0.1:8080/api/config/commit

curl -H "Authorization: Bearer ${OPERATOR_TOKEN}" \
  -H 'Content-Type: application/json' \
  -d '{"config_text":"set system host-name edge02","message":"automation update"}' \
  http://127.0.0.1:8080/api/config/commit
```

## SNMP

Start the daemon with an SNMP listen address:

```bash
arca-routerd --snmp-listen=:1161 --snmp-community=<read-only-community>
```

SNMP can also be enabled from running configuration:

```text
set system services snmp enabled true
set system services snmp listen-address 127.0.0.1
set system services snmp port 1161
set system services snmp community <read-only-community>
```

For the standard port 161, the packaged systemd unit already grants `CAP_NET_BIND_SERVICE`:

```bash
arca-routerd --snmp-listen=:161 --snmp-community=<read-only-community>
```

SNMP support is read-only SNMPv2c and is intended for monitoring only. The well-known default communities `public` and `private` are rejected. Do not expose SNMP on untrusted networks.

Standard MIB-II OIDs:

| OID | Name |
|-----|------|
| `1.3.6.1.2.1.1.1.0` | `sysDescr.0` |
| `1.3.6.1.2.1.1.2.0` | `sysObjectID.0` |
| `1.3.6.1.2.1.1.3.0` | `sysUpTime.0` |
| `1.3.6.1.2.1.1.5.0` | `sysName.0` |

arca-router custom OIDs currently use the provisional experimental base `1.3.6.1.3.9950.1` until an official enterprise OID is assigned:

| OID | Name |
|-----|------|
| `1.3.6.1.3.9950.1.1.0` | `arcaRouterdUp` |
| `1.3.6.1.3.9950.1.2.0` | `arcaRouterdUptime` |
| `1.3.6.1.3.9950.1.3.0` | `arcaRouterConfigVersion` |
| `1.3.6.1.3.9950.1.4.0` | `arcaRouterNetconfListening` |
| `1.3.6.1.3.9950.1.5.0` | `arcaRouterNetconfActiveSessions` |
| `1.3.6.1.3.9950.1.6.0` | `arcaRouterNetconfActiveConnections` |
| `1.3.6.1.3.9950.1.7.0` | `arcaRouterNetconfTotalConnections` |
| `1.3.6.1.3.9950.1.8.0` | `arcaRouterNetconfSuccessfulHandshakes` |
| `1.3.6.1.3.9950.1.9.0` | `arcaRouterNetconfFailedHandshakes` |
| `1.3.6.1.3.9950.1.10.0` | `arcaRouterdVersion` |
| `1.3.6.1.3.9950.1.11.0` | `arcaRouterVppLcpPairs` |
| `1.3.6.1.3.9950.1.12.0` | `arcaRouterVppLcpInconsistencies` |
| `1.3.6.1.3.9950.1.13.0` | `arcaRouterVppLcpReconcileError` |
| `1.3.6.1.3.9950.1.14.0` | `arcaRouterVppLcpLastReconcile` |
| `1.3.6.1.3.9950.1.15.0` | `arcaRouterHaConfigured` |
| `1.3.6.1.3.9950.1.16.0` | `arcaRouterHaConverged` |
| `1.3.6.1.3.9950.1.17.0` | `arcaRouterHaVrrpGroups` |
| `1.3.6.1.3.9950.1.18.0` | `arcaRouterHaConvergenceIssues` |
| `1.3.6.1.3.9950.1.19.0` | `arcaRouterFrrVrrpConfiguredGroups` |
| `1.3.6.1.3.9950.1.20.0` | `arcaRouterFrrVrrpObservedGroups` |
| `1.3.6.1.3.9950.1.21.0` | `arcaRouterFrrVrrpActiveGroups` |
| `1.3.6.1.3.9950.1.22.0` | `arcaRouterFrrVrrpConvergenceIssues` |
| `1.3.6.1.3.9950.1.23.0` | `arcaRouterFrrVrrpStatusError` |
| `1.3.6.1.3.9950.1.24.0` | `arcaRouterFrrVrrpLastCheck` |
| `1.3.6.1.3.9950.1.25.0` | `arcaRouterClassOfServiceConfigured` |
| `1.3.6.1.3.9950.1.26.0` | `arcaRouterClassOfServiceForwardingClasses` |
| `1.3.6.1.3.9950.1.27.0` | `arcaRouterClassOfServiceTrafficControlProfiles` |
| `1.3.6.1.3.9950.1.28.0` | `arcaRouterClassOfServiceInterfaceBindings` |
| `1.3.6.1.3.9950.1.29.0` | `arcaRouterClassOfServiceIntentOnly` |
| `1.3.6.1.3.9950.1.30.0` | `arcaRouterFrrBfdConfiguredPeers` |
| `1.3.6.1.3.9950.1.31.0` | `arcaRouterFrrBfdObservedPeers` |
| `1.3.6.1.3.9950.1.32.0` | `arcaRouterFrrBfdUpPeers` |
| `1.3.6.1.3.9950.1.33.0` | `arcaRouterFrrBfdDownPeers` |
| `1.3.6.1.3.9950.1.34.0` | `arcaRouterFrrBfdSessionDownEvents` |
| `1.3.6.1.3.9950.1.35.0` | `arcaRouterFrrBfdRxFailPackets` |
| `1.3.6.1.3.9950.1.36.0` | `arcaRouterFrrBfdConvergenceIssues` |
| `1.3.6.1.3.9950.1.37.0` | `arcaRouterFrrBfdStatusError` |
| `1.3.6.1.3.9950.1.38.0` | `arcaRouterFrrBfdLastCheck` |
| `1.3.6.1.3.9950.1.39.0` | `arcaRouterOverlayEvpnConfigured` |
| `1.3.6.1.3.9950.1.40.0` | `arcaRouterOverlayEvpnVnis` |
| `1.3.6.1.3.9950.1.41.0` | `arcaRouterOverlayEvpnL2Vnis` |
| `1.3.6.1.3.9950.1.42.0` | `arcaRouterOverlayEvpnL3Vnis` |
| `1.3.6.1.3.9950.1.43.0` | `arcaRouterOverlayEvpnMulticastVnis` |
| `1.3.6.1.3.9950.1.44.0` | `arcaRouterClassOfServiceMetadataBindingSupported` |
| `1.3.6.1.3.9950.1.45.0` | `arcaRouterClassOfServiceQueueSchedulerSupported` |
| `1.3.6.1.3.9950.1.46.0` | `arcaRouterClassOfServicePolicerSupported` |
| `1.3.6.1.3.9950.1.47.0` | `arcaRouterClassOfServiceCountersSupported` |
| `1.3.6.1.3.9950.1.48.0` | `arcaRouterClassOfServiceCapabilityError` |
| `1.3.6.1.3.9950.1.49.0` | `arcaRouterClassOfServiceCapabilityLastCheck` |

Example:

```bash
snmpget -v 2c -c <read-only-community> 127.0.0.1:1161 1.3.6.1.3.9950.1.3.0
snmpwalk -v 2c -c <read-only-community> 127.0.0.1:1161 1.3.6.1.3.9950.1
```
