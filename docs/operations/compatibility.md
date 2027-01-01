# Compatibility and Upgrade Policy

This document records the v1.8.x compatibility policy for VPP 26.10 exposed by `arca show compatibility` and `arca check upgrade`.

## Upgrade Sources

v1.8.x lists these direct upgrade sources for preflight. Upgrades from v1.6.x and v1.7.x retain SQLite schema 3:

- v0.10.x
- v0.11.x
- v0.12.x
- v0.13.x
- v0.14.x
- v0.15.x
- v0.16.x
- v0.17.x
- v0.18.x
- v0.19.x
- v0.20.x
- v1.0.x
- v1.1.x
- v1.2.x
- v1.3.x
- v1.4.x
- v1.5.0
- v1.5.1
- v1.5.2
- v1.6.x
- v1.7.x

The v1.6.x and v1.7.x entries rest on automated tests: the datastore format is the same as in v1.7.0, and a unit test reads a configuration stored by v1.7.0. The [package upgrade lab](../development/scale-and-recovery-labs.md#test-debian-package-scripts-and-systemd) accepts v1.8 packages but has not been run against one.

v1.8.0 and later store configurations in the [Junos MX statement hierarchy](https://github.com/akam1o/arca-router/blob/main/SPEC.md#syntax-compatibility). v1.7.x and older cannot read a configuration committed by v1.8.0 or later, so restore the pre-upgrade datastore backup before downgrading. `rollback N` now loads the revision into the candidate and takes effect on `commit`.

Deployments on v0.9.x or older require an intermediate upgrade to v0.11.x before entering v1.x. Before any package upgrade, run:

```bash
arca check upgrade
arca check upgrade backup /var/backups/arca-router/running.conf
```

`arca check upgrade` validates the running configuration, rollback archive, schema compatibility, telemetry catalog metadata, QoS capability snapshot, optional backup destination, and packaged install paths when the command is running on an installed package layout. Keep a fresh running configuration backup and verify package release notes for service restart, VPP, FRR, and datastore requirements.

The first file-backed SQLite start upgrades recognized schema 1 or 2 to
schema 3 and retains **100 revisions including current** by default.
Before starting, read the [backup and migration procedure](maintenance.md#sqlite-startup).
Older daemons require a matching pre-upgrade database. Upgrade both CLI and daemon
for automatic interactive lock cleanup on disconnect. Before downgrading, verify
with `arca show system commit` that no confirmation is pending. Pre-v1.5.1
daemons discard the pending deadline on startup. Restore
the pre-upgrade snapshot when reverting to v1.0.x: it cannot parse
the new `advertisement-interval-ms` VRRP setting. Install matching CLI and
daemon versions for `DiagnosticService.GetForwardingPath`. TWAMP Light
runs on the CLI host. For EVPN multihoming use
FRR 10.3 with `mgmtd`, `zebra` and `bgpd`, Linux bonding and the VPP
LACP and VXLAN plugins. Enable `srmpls_plugin.so`
for SR-MPLS. Enable `isisd` and `ldpd`
before applying the corresponding [core protocols](../configuration/advanced.md#mpls).
Enable `flowprobe` for IPFIX
and `policer` for output policing. Review the [scheduler prerequisites](../configuration/advanced.md#qos)
if using `linux-htb` or `linux-htb-ef`, which now select active schedulers.
Remove managed traffic policies and export settings before downgrading.
Enable the VPP
`lacp` and `acl` plugins before configuring their features. Keep a pre-upgrade
backup: v0.13 cannot enforce v0.14 firewall rules. Restore the matching
configuration and database before bringing an older daemon back into service.

If upgrading from VPP 24.10, upgrade VPP and arca-router in one step. On
Debian, switch the apt source from `fdio/2410` to `fdio/2610` (see
[VPP Setup Guide](../getting-started/vpp-setup-debian.md)), then keep the existing `/etc/vpp/startup.conf`:

```bash
VPP_VERSION=26.10.0-27~g69027bb09
sudo apt-get update
sudo apt-get install -o Dpkg::Options::=--force-confold \
  vpp=${VPP_VERSION} vpp-plugin-core=${VPP_VERSION} \
  libvppinfra=${VPP_VERSION} vpp-drivers=${VPP_VERSION} \
  ./arca-router_*.deb
sudo systemctl restart vpp arca-routerd
```

If an upgrade fails after package replacement, reinstall the previous package artifact or restore the previous repository pin, then use `arca show configuration rollback <N>` or `arca backup configuration rollback <N> <path>` output to recover a known-good configuration.

## Compatibility Guarantees

- Documented `set` command syntax and NETCONF configuration XML remain backward-compatible within v1.x. Since v1.8.0, statements documented in earlier releases are accepted as input and stored and displayed in the Junos MX hierarchy. Feature-specific host and plugin prerequisites still apply.
- Documented CLI operational commands remain scriptable, but automation should prefer gRPC, NETCONF, or schema-versioned NMS JSON where available.
- gRPC remains under `arca.router.v1`; telemetry events use `arca.telemetry.v1`.
- NMS JSON schemas remain additive within their v1 schema IDs.
- Removals require release-note documentation and at least one minor release with a deprecation warning or compatibility alias.

## Management Transport Security

- Local `arca` access continues to use the restricted Unix socket by default.
- `arca-routerd --grpc-listen=<host:port> --grpc-tls-cert=<cert> --grpc-tls-key=<key>` enables TCP/TLS gRPC access. Add `--grpc-client-ca=<ca>` to require and verify client certificates. The server TLS private key must be restricted to `0600`. Add `--grpc-client-identity=<identity>[,<identity>...]` to restrict accepted client certificates to exact URI, CN, DNS SAN, or email SAN identities. Add `--grpc-client-role=<identity>=<role>[,<identity>=<role>...]` to enforce method-level RBAC for remote gRPC clients; supported roles are `read-only`, `operator`, and `admin`.
- `arca -grpc-address=<host:port>` uses TLS for remote gRPC access, with optional `-grpc-ca`, `-grpc-server-name`, `-grpc-client-cert`, and `-grpc-client-key`.
- `arca-routerd --web-api-token-file=<path>` enables Web/NMS API automation tokens. The token file must be restricted to `0600`. The file format is one `name:role:token` or `name:role:sha256:<hex>[:not-after=<RFC3339>]` entry per line, where `role` is `read-only`, `operator`, or `admin`. Plain token values must be at least 32 characters, must not contain whitespace, and should be generated from random bytes, for example `openssl rand -base64 32`. Prefer `sha256:<hex>` entries for stored files, with `not-after` for bounded rotation windows; requests still use the original bearer token through `Authorization: Bearer <token>` or `X-API-Key: <token>`. During request authentication the daemon checks token file metadata and reloads the file when it changes, so atomic file replacement can rotate or revoke tokens without restarting the daemon.

## Support Matrix

| Component | Supported | Required | Notes |
| --- | --- | --- | --- |
| Operating system | Debian 12 (bookworm), Debian 13 (trixie), amd64 | systemd, dpkg | Only these two DEBs are published for v1.x. |
| VPP | 26.10 release series | `vpp`, `vpp-plugin-core`, linux-cp plugin; `vpp-drivers` for `avf` | binapi is generated from VPP 26.10; other release series need regenerated binapi. arca-routerd refuses other release series at connect. On Debian, install from the FD.io `fdio/2610` repository (see [VPP Setup Guide](../getting-started/vpp-setup-debian.md)). The `avf` driver uses VPP's `iavf` driver, which ships in `vpp-drivers`. |
| FRR | 8.4+ | `bgpd`, `ospfd`, `ospf6d`, `zebra`, `staticd`, `vrrpd`, `bfdd`, `frr-pythontools` (Debian) | Configuration is applied through `/etc/frr/frr.conf` and `frr-reload.py`. Check feature-specific daemon requirements above, including `mgmtd` for the tested EVPN multihoming setup. |
| SQLite datastore | schema 1–3 | current schema 3 | Startup rebuilds recognized older layouts. Restore a pre-upgrade snapshot for downgrade. |
| NETCONF | base:1.0 and base:1.1 | candidate, validate, rollback-on-error, standard `:xpath` | Standard `:xpath` is advertised by default with verified ncclient/libnetconf2 evidence. Startup datastore is intentionally unsupported and unadvertised. |

## MPLS prerequisite

For LDP and L3VPN use a VPP 26.10 build with the
[FD.io MPLS MFIB fix](https://github.com/FDio/vpp/commit/02ee58d565f2322b0f9143ed59a8439668d52d16).
The release-series check alone cannot detect this backport. On stock
`26.10.0-27~g69027bb09` the PE crashed in `mfib_table_unlock` when the
last Linux MPLS route disappeared. MPLS has no multicast FIB to unlock.

For source revision `69027bb09`, apply the
[26.10 backport](../../build/vpp/vpp-26.10-mpls-mfib.patch) in the VPP source
tree before rebuilding the matching packages:

```bash
git apply --check /path/to/arca-router/build/vpp/vpp-26.10-mpls-mfib.patch
git apply /path/to/arca-router/build/vpp/vpp-26.10-mpls-mfib.patch
make pkg-deb
```

Install the matching VPP and core plugin packages together and restart
VPP. The arca-router package does not replace system VPP plugins.

## Path diagnostics lab

Run on a disposable Debian 13 host with Python 3.13, util-linux, iproute2,
ethtool, iputils, FRR 10.3 and VPP 26.10 with AF_PACKET, LCP, ACL, MPLS,
SRv6 and `srmpls_plugin.so`. Use absolute paths outside `/tmp` and `/run`.

```bash
CGO_ENABLED=0 go build -o scripts/arca ./cmd/arca
CGO_ENABLED=0 go test -c -o scripts/path.test ./internal/northbound/grpc
sudo unshare -npf --kill-child --mount-proc python3 "$PWD/scripts/twamp-lab.py" "$PWD/scripts/arca"
sudo unshare -nm --propagation private -pf --kill-child --mount-proc python3 "$PWD/scripts/forwarding-lab.py"
```

Two isolated veth paths had 20 and 3 ms netem delay with 1 ms variation.
The primary reflector suppressed every fifth reply. Over three 20-probe
rounds, delivery was 48/60 and 60/60. Mean RTT ranged from 20.15 to
21.50 ms and 2.85 to 3.32 ms respectively. The recommendation changed
only on round three. These are individual runs, not latency guarantees.

The second lab used separate Linux and VPP interfaces for the FRR RIB
and the forwarding plane. CE capture and VPP counters agreed:

| Destination | Prediction | In / out packets | CE capture |
| --- | --- | --- | --- |
| `198.51.100.2` | EDGE pass, resolved | 3 / 3 | 3 echo requests, all answered |
| `198.51.100.3` | EDGE block | 3 / 0 | None |
| `198.51.100.99` | EDGE pass, unresolved | 3 / 3 | 3 ARP requests only |

Each matching ACL counter increased by three. The SR-MPLS and SRv6
diagnostics predicted 1492 and 1420 bytes on a 1500-byte egress.
The CE captured labels 16003/16004 and an SRH with first destination
`2001:db8:1::2`. The [diamond lab](#segment-routing-diamond) separately
measured payload limits through the full paths.

## EVPN multihoming lab

The [isolated EVPN lab](../development/vxlan-lab.md) ran on Debian 13,
FRR 10.3 and VPP 26.10.0-27~g69027bb09. Each cell shows seconds to
the expected DF, tunnel count and bidirectional ping, followed by lost
broadcasts at 50 ms intervals. These are individual runs, not upper bounds.

| Attachment | CE link down | Link up | Leaf isolated | Leaf restored |
| --- | --- | --- | --- | --- |
| All-active | 7.138 / 131 | 6.136 / 23 | 5.139 / 63 | 7.741 / 23 |
| CE-selected single-active | 6.938 / 126 | 0.530 / 0 | 5.139 / 86 | 4.942 / 0 |

No duplicate or reflected broadcast was observed in the eight transitions.
Both modes resumed forwarding state after worker restart and removed remote
MACs after both attachments withdrew. The non-DF delivered a destination
learned only on its all-active partner. Leaf isolation disconnected the
CE, control and VXLAN links; it was not a host reboot. The lab used
1/3-second BGP keepalive/hold timers and disabled the FRR MH startup delay.
Single-active relies on stable CE aggregator selection, not a BGP
single-active label. Only one untagged L2 VNI per segment is supported.

## Segment routing diamond

On Debian 13 with VPP `26.10.0-27~g69027bb09` and FRR 10.3, the
four VPP routers used OSPFv2 and OSPFv3 over LCP. Linux forwarding was
disabled. The underlay preferred A–B–D over A–C–D. Two customer hosts
sent and received probes. The lab used the [configuration parser and VPP plugin](../configuration/advanced.md#segment-routing)
for the SR delta and captured packets on both candidate paths.

| Payload | Initial | B–D down | B–D restored | Maximum inner IP packet |
| --- | --- | --- | --- | --- |
| Ordinary IPv4 and IPv6 | B | C | B | 1500 bytes |
| IPv4 with labels 16003, 16004 | C | C | C | 1492 bytes |
| IPv6 via End, End.DT6 | C | C | C | 1420 bytes |

Each phase returned three replies per destination, carried a 1500-byte
outer packet, rejected one extra byte and passed a subsequent small probe.
The VPP IPv4, IPv6 and MPLS MTUs inherit the packet MTU. Setting each
one separately in the CLI reset the others in this build. Replaying the
same intent from a fresh plugin process preserved the policies. Removing
both policies restored ordinary forwarding to both selected destinations.

File-backed SQLite stores `<database>.segments.json` alongside the database.
Startup adopts a matching configuration only for the same Linux boot, VPP
PID and process start time. Keep VPP SR objects under exclusive management;
restart VPP before replaying if the checkpoint is missing or state was changed
externally. Remove SR configuration before downgrading.

Run in a disposable Debian 13 VM with Python 3.12+, `ethtool`, `iproute2`,
`iputils-ping`, `util-linux`, FRR and VPP installed. Use a directory outside
`/tmp` and `/run` because both are overmounted inside the lab:

```bash
lab=$(mktemp -d /var/tmp/arca-sr.XXXXXXXX)
go test -c -o "$lab/segment.test" ./internal/southbound/vpp
cp scripts/segment-lab.py "$lab/"
sudo timeout 240 unshare -n -m --propagation private -p -f --kill-child --mount-proc \
  python3 -u "$lab/segment-lab.py"
```

## IS-IS and LDP control plane (v0.17)

On Debian 13 with FRR 10.3, three isolated routers loaded the generated
configuration. Both edge routers learned the remote /32 through IS-IS.
Linux installed MPLS encapsulation with labels 17 and 16 respectively
and received all three echo replies in each direction. Label values are
allocated dynamically. This baseline uses Linux veth links and the Linux
MPLS forwarding table.

Run on a disposable Linux host with `zebra`, `isisd`, `ldpd` and `vtysh`:

```sh
sudo modprobe mpls_router
sudo modprobe mpls_iptunnel
go test -c -o ./core.test ./pkg/frr
sudo env ARCA_CORE_LAB="$PWD/scripts/core-lab.py" ./core.test -test.run '^TestCoreLab$' -test.v
```

With `ARCA_CORE_VPP=1`, the middle router used VPP `26.10.0-27~g69027bb09`
instead of Linux forwarding. The Go client configured AF_PACKET and LCP,
registered OSI protocol `0x83` twice to test idempotence and enabled MPLS
on both transit interfaces. `linux_nl_plugin.so` imported the label routes.
The lab checks both label entries before measuring traffic: a probe sent
before VPP installed the entry was dropped in an earlier run.

| Event | Observed result |
| --- | --- |
| Three echo requests each way | All six replies received. Both VPP end-of-stack label counters increased by six. |
| Right-hand link disabled | The left router lost the remote /32 and VPP removed the corresponding label. |
| Link restored | Both label paths were ready after 49.85 seconds. The same probes and counter checks passed again. |

The measured time includes IS-IS and LDP recovery. It is a single
observation, not a convergence guarantee. This run used Linux edge
routers and `ethtool` to turn off veth TX checksum offload.

## MPLS L3VPN lab

Use the same test executable with FRR 10.3 `bgpd` and the patched VPP
plugin described above. On Debian amd64, `ARCA_CORE_LINUX_NL` can point
to a matching, locally rebuilt `linux_nl_plugin.so`. The test bind-mounts
it inside each router's private mount namespace. Omit this variable if
the installed plugin already includes the fix.

```bash
sudo modprobe vrf
sudo modprobe mpls_router
sudo modprobe mpls_iptunnel
sudo env ARCA_CORE_LAB="$PWD/scripts/core-lab.py" \
  ARCA_CORE_VPN=1 ARCA_CORE_PE=1 ARCA_CORE_VPP=1 \
  ARCA_CORE_LINUX_NL=/absolute/path/to/linux_nl_plugin.so \
  ./core.test -test.run '^TestCoreLab$' -test.v
```

All three routers use VPP AF_PACKET and LCP. Linux IP forwarding is
disabled. Four customer namespaces reuse `10.100.1.2` and `10.100.3.2`
and the corresponding `2001:db8:1::2` and `2001:db8:3::2` addresses.
BLUE uses RT `65000:100` and initial TTL/hop limit 64; RED uses
`65000:101` and 128. The test checks the responding tenant, not just
reachability. The PE worker runs the same FRR readers and GoVPP
reconciliation as `arca-routerd`.

On Debian 13, FRR 10.3 and VPP `26.10.0-27~g69027bb09` with the
`linux_nl` backport, the full run took 203.68 seconds:

| Event | Observed result |
| --- | --- |
| Initial forwarding | All 24 replies received. BLUE returned TTL 62 and RED 126 for both address families. Each of the four service-label counters on each PE advanced by six. |
| Right PE uplink disabled | The remote /32 and transit label disappeared. The left PE withdrew the remote IPv4 and IPv6 prefixes in both VRFs. |
| Link restored | Both transport labels were ready after 28.58 seconds. All 24 replies and the eight service-label counter checks passed again. |
| BLUE import disabled on the left PE | Neither family reached the remote BLUE host. RED still returned three replies per family at the same destinations. Re-enabling import restored both BLUE prefixes. |
| Both PE reconciliation workers restarted with VPP running | Selective withdrawal and restoration passed again. All 24 final replies and all eight counter checks passed. |

## NAT64 lab (v0.16 development)

On Debian 13 with VPP `26.10.0-27~g69027bb09`, an IPv6-only client
sent UDP from `[2001:db8:64::2]:8000` to `[64:ff9b::c633:6402]:9000`.
An IPv4 server at `198.51.100.2:9000` checked the translated source
address `198.51.100.10` and echoed the payload. The client checked the
IPv6 reply source and payload. The CLI reported one binding and one
session, retaining translated port 63327 across `arca-routerd` SIGKILL
and SQLite recovery. The port is allocated dynamically.

With an eight-second UDP timeout, both counts reached zero within 20
seconds. The lab changed the timeout to 300 seconds, tested translation
again, rolled back and verified the original timeout. Replacing VPP
restored the pool with an empty session table. After reattaching the
TAPs, a fresh UDP exchange succeeded and both counts returned to one.
Deleting the configuration removed the pool.

Run on a disposable Linux host with the binaries outside `/tmp`:

```bash
sudo env ARCA_RPKI_DAEMON="$(command -v arca-routerd)" ARCA_RPKI_CLI="$(command -v arca)" \
  unshare --net --mount --propagation private --pid --fork --kill-child --mount-proc \
  python3 scripts/rpki-lab.py --nat64 --exhaust
```

With `--exhaust`, one VPP thread and one IPv4 pool address, 64,511
distinct UDP source ports received replies. A new binding timed out
while an existing binding still carried replies. The CLI reported
64,511 bindings and 64,511 sessions, limiting detail to 256 rows.
Omit `--exhaust` for the shorter test.

## NAT44-ED lab (v0.16 development)

On Debian 13 with VPP `26.10.0-27~g69027bb09`, two isolated Linux
namespaces use separate TAPs. The outside host has no route back to
the inside subnet. It checks that UDP from `10.0.0.2:8000` arrives at
`198.51.100.2:9000` from `198.51.100.10`, then echoes the payload.
The inside host checks both the payload and the reply endpoint.

The CLI showed one active translation before and after `arca-routerd`
SIGKILL and SQLite recovery. After the eight-second UDP timeout the
pool showed zero active sessions, packets and bytes. With the timeout
changed to 30 seconds, 64 flows received replies (128 packets, 4,224
bytes); the 65th timed out. Rollback restored the eight-second timeout.
Replacing VPP restored the pool configuration with an empty session table.
Deleting `forwarding-options nat44` disabled NAT44-ED.

Add `--exhaust` to test UDP port exhaustion separately. With one VPP
thread, a 65,536-session limit, one pool address and one remote endpoint,
all 64,512 UDP ports (1024–65535) received replies. A second inside
address could not open a new translation. VPP reported `out of ports`
and an existing translation still received a reply. The pool showed
64,512 active sessions, 129,026 packets and 4,128,832 bytes.

Run on a disposable Linux host with the binaries outside `/tmp`:

```bash
sudo env ARCA_RPKI_DAEMON="$(command -v arca-routerd)" ARCA_RPKI_CLI="$(command -v arca)" \
  unshare --net --mount --propagation private --pid --fork --kill-child --mount-proc \
  python3 scripts/rpki-lab.py --nat44
```

## IPv4 FlowSpec lab (v0.16 development)

On Debian 13 with FRR 10.3 and VPP `26.10.0-27~g69027bb09`, an isolated
BGP speaker advertises ICMP rules to `198.51.100.1/32`. A separate TAP
sends probes through the VPP classifier and input ACL. The static filter
denies `.3` and permits `.4`. An output policer on the same interface
changes from 10 to 12 Mbit/s while the ingress rate limit is active.

Each burst uses 100 probes with 1,024 bytes of ICMP data. The lab compares
the reply count with the advertised rate over the measured send interval,
including a 2,048-byte burst. Every missing reply must correspond to a
VPP `violate` increment. The control source must receive all 100 replies.

The static deny counter advanced from 1 to 11. Two simultaneous rules
matched sources `198.51.100.2/32` and `198.51.100.5/32`. The lab probed
the second classifier after each restart.

| Event | Ingress rate | Replies out of 100 |
| --- | --- | ---: |
| Replace discard with 8,000 bytes/s | 64 kbit/s | 14 |
| Kill and restart `arca-routerd` with SQLite | 64 kbit/s | 14 |
| Update to 32,000 bytes/s | 256 kbit/s | 50 |
| Replace VPP and recreate the tagged TAP | 256 kbit/s | 49 |
| Withdraw via MP_UNREACH | No limit | 100 |
| Re-advertise and delete `protocols bgp flowspec` | No limit | 100 |

These are post-recovery measurements, not a guarantee of uninterrupted
enforcement during process replacement.

Run on a disposable Linux host with the binaries outside `/tmp`:

```bash
sudo env ARCA_RPKI_DAEMON="$(command -v arca-routerd)" ARCA_RPKI_CLI="$(command -v arca)" \
  unshare --net --mount --propagation private --pid --fork --kill-child --mount-proc \
  python3 scripts/rpki-lab.py --flowspec
```

This mode shares the RPKI lab's isolation and BGP setup. It does not
require the RPKI module.

## RPKI origin validation lab (v0.16 development)

Debian 12 (FRR 8.4.4) and Debian 13 (FRR 10.3) passed the same test
with `frr-rpki-rtrlib`, isolated `zebra` and `bgpd`, and the real
`arca-routerd` and `arca` binaries. Each peer advertised its prefix once:
`203.0.113.0/24` and `2001:db8:2::/48`, both from AS 65002. The lab
checked the current validation state, per-peer routes, Linux FIB and ICMP.

| Change | State | IPv4 and IPv6 |
| --- | --- | --- |
| Authorize AS 65002 | valid | Accepted, reachable |
| Replace with AS 65003 | invalid | Filtered, unreachable |
| Withdraw both records and refresh inbound routes | unknown | Accepted, reachable |
| Restore AS 65002 | valid | Accepted, reachable |
| Reconnect and resync with AS 65003 | invalid | Filtered, unreachable |
| Commit an explicit permit for invalid paths | invalid | Accepted, reachable |
| `rollback 1` | invalid | Filtered, unreachable |

Both Debian hosts passed all seven rows using VPP `26.10.0-27~g69027bb09`
with Linux forwarding disabled after every commit and rollback. For each
family, accepted paths appeared in both FIBs and carried traffic; rejected
paths remained in the received view but disappeared from both FIBs.

The fast test invokes the inbound refresh helper after record withdrawal.
It also checks reachability during an RTR disconnect with a two-second
retry interval. By default the traffic uses a Linux veth pair.

Set `ARCA_RPKI_VPP=1` to put the BGP speaker and a dual-stack probe
host on separate VPP TAPs. Linux forwarding is disabled on the router.
The lab uses `linux_cp_plugin.so`, `linux_nl_plugin.so` and `lcp-sync`
to import routes from zebra, checks both VPP FIBs and sends end-to-end
ICMP probes. Run on a disposable Linux host with Python 3.11+, FRR,
`frr-reload.py`, the RPKI module and VPP 26.10:

```sh
go test -c -o ./rpki.test ./pkg/frr
sudo env ARCA_RPKI_LAB="$PWD/scripts/rpki-lab.py" ARCA_RPKI_VPP=1 \
  ARCA_RPKI_DAEMON="$(command -v arca-routerd)" ARCA_RPKI_CLI="$(command -v arca)" \
  ./rpki.test -test.run '^TestRPKILab$' -test.v
```

Keep the executables outside `/tmp`. Omit `ARCA_RPKI_VPP` and both
binary variables to run the FRR file applier directly without the
CLI change and rollback steps.

For the long tests, add one of these environment variables to the
`sudo env` command and pass `-test.timeout 20m` to `rpki.test`:

- `ARCA_RPKI_LONG=timer` withdraws the covering records and waits for
  the daemon's five-minute timer instead of calling the helper.
- `ARCA_RPKI_LONG=expiry` closes the RTR listener after changing the
  authorized origin. The RTR v1 End of Data advertises a 300-second
  refresh, two-second retry and 600-second expiry. Keep the listener
  offline until the third five-minute refresh, then check for a Reset
  Query before returning a new full table.

The peer sends BGP keepalives throughout. A private mount records the
daemon's `vtysh` arguments and timestamps while executing the real
binary. Neither test changes the system clock.

On Debian 13 / FRR 10.3, the timer test recorded both IPv4 and IPv6
`clear bgp … soft in` calls at the first five-minute tick. With no new
BGP announcements, both retained paths were accepted as `unknown`
after VRP withdrawal and changed to `valid` when the VRPs returned.

The Debian 13 expiry run used FRR 10.3, RTRlib 0.8.0 and VPP
`26.10.0-27~g69027bb09`. The cache authorized AS 65003 while the
peer continued advertising AS 65002. Times below start at the last
RTR update, not at daemon startup.

| Elapsed | Observation for IPv4 and IPv6 |
| --- | --- |
| 310 s and 585 s | Both paths remained filtered and neither probe crossed VPP. |
| 600.6 s | RTRlib logged removal of the expired prefix records. |
| After the third five-minute tick, still offline | Both paths were `unknown`, installed in both FIBs and reachable through VPP. |
| 904.7 s | RTRlib sent a Reset Query. A full table authorizing AS 65002 restored `valid` and both probes succeeded. |

The second scheduled refresh preceded record expiry. The third refresh
checked the retained paths without a new BGP announcement. The test
policy accepts `unknown`; a policy rejecting it would give a different
forwarding result.

## Traffic management lab (v0.15 development)

Three isolated VPP routers per host ran `scripts/irb-lab.py` with `--ipfix`.
Each monitored two dual-stack ingress ports. Five echo requests and five
replies per family matched the IPv4 and IPv6 ingress counters and the
decoded IPFIX records (180 packets, 18,000 octets across nine routers).
No data sets remained unresolved. The lab also switched to IPv4-only on
one port and IPv6-only on the other, then removed and restored one probe.

A separate UDP run sent 1,000 packets per router after rolling back to a
1 Mbit/s output policy with a 16,000-byte burst. Every received packet
carried DSCP 46. Receiver totals matched VPP conform and violate counters.

| Host | Received | Dropped as excess |
| --- | ---: | ---: |
| Debian 12 | 425 | 2,575 |
| Debian 13 | 422 | 2,578 |
| AlmaLinux 10 | 420 | 2,580 |

On Debian 13 the candidate daemon reopened the SQLite datastore written
by the SHA256-verified v0.14.0 DEB daemon. The isolated TAP test received
IPFIX data and verified distinct DSCP values (46 and 18) on two ports
after `rollback 1`, daemon SIGKILL and restart, replacement of VPP with
different interface indices, and a cold start of both processes. This
tests datastore compatibility, not package installation. FRR was simulated.

The initial `linux-htb-ef` test routed traffic through VPP to
an AF_PACKET veth with Linux HTB and FQ-CoDel. On each of the nine routers,
IPv4 and IPv6 ran separately. Each four-second run offered 8 Mbit/s of
UDP payload per class (4,000 datagrams of 1,000 bytes) to a 4 Mbit/s link.
The receiver used the sender's monotonic clock for one-way latency.

| Class | Received | Lost | Mean payload rate | Range of per-run p95 |
| --- | ---: | ---: | ---: | ---: |
| EF (DSCP 46, ECN 2) | 25,702 | 46,298 | 2.856 Mbit/s | 6.49–12.38 ms |
| Default (DSCP 0) | 8,670 | 63,330 | 0.963 Mbit/s | 18.41–37.67 ms |

In all 18 runs, receiver losses matched each leaf qdisc's drop counter.
The test rejected an existing foreign qdisc, adopted a matching tree,
rolled an 8 Mbit/s change back to 4 Mbit/s and checked forwarding after
removal. These measurements cover virtual links, not hardware queues.

The current `scripts/irb-lab.py <test-binary> --htb` repeats the load with
simultaneous dual-stack IPFIX export and a custom `linux-htb` profile.
The 4 Mbit/s link reserves 1.6 Mbit/s for DSCP 26 and 1.2 Mbit/s for the
default class. Each class uses a distinct source per family. The collector
accounted for all 144,000 ingress packets (149,472,000 IP octets) before
egress shaping. Receiver losses matched the two qdisc drop counters in all
18 runs. Payload rates exclude headers.

| Class | Received | Lost | Mean payload rate | Range of per-run p95 |
| --- | ---: | ---: | ---: | ---: |
| AF31 (DSCP 26, ECN 2) | 23,994 | 48,006 | 2.666 Mbit/s | 6.85–8.42 ms |
| Default (DSCP 0) | 10,391 | 61,609 | 1.155 Mbit/s | 19.86–33.95 ms |

On Debian 13, `scripts/evpn-crash-lab.py` used a private PCI lookup for a
veth pair. The real daemon created the AF_PACKET port, changed DSCP 26 to
34 and rolled it back. The Linux scheduler continued counting echo replies
after daemon SIGKILL, VPP replacement and restart of both processes.

## Ethernet lab (v0.14.0 candidate)

Each VM ran three isolated VPP routers with Linux 802.3ad peers. All nine
passed the [Ethernet tests](../configuration/advanced.md): dual-stack forwarding,
ordered TCP matches, UDP port checks, implicit discard, counters, ACL rollback
and teardown. The VM tests do not qualify physical switches or NICs.
The following measurements are from the initial failover run.

| Host | VPP | Time to observe one distributing member | Worst loss per 140 probes |
| --- | --- | --- | --- |
| Debian 12 | `26.10.0-27~g69027bb09` | 3.213–3.222 s | 54 |
| Debian 13 | `26.10.0-27~g69027bb09` | 2.410–3.016 s | 50 |
| AlmaLinux 10 | `26.10.0-28~gfc97036` | 2.211–3.214 s | 60 |

All nine also passed the extended tests: passive LACP with an active Linux
peer, live member removal and restoration, IPv4/IPv6 VRF isolation, a VLAN
20 → 21 → 20 change, counter continuity across action changes and rollback,
and recovery after a simultaneous member and VLAN change hit a foreign ACL.

On Debian 13, the candidate reopened SQLite from the published v0.13.0
daemon without the source config. The CLI configured passive LACP, VLAN 20
in VRF BLUE and an input ACL. One commit changed the tag, mode and membership;
`rollback 1` restored forwarding. Filtering survived daemon SIGKILL. After VPP
replacement with different interface indices, the checks including a discard
counter increment completed in 10.36 s. The discard counter reached five
without duplication after the daemon and VPP restarts. Stopping both processes
and starting them again restored five hits; the next probe raised it to six.
FRR commands were simulated in this test.

**Historical EL10 lab (outside v1.0 support):** the reduced VPP plugin set (`plugin default { disable }`
with selected plugins enabled) crashed in `ip6-punt-acl` during the output
ACL test. Use the default plugin set with Linux CP and Linux NL enabled and
VRRP disabled. The lab also disables DPDK for TAP-based testing. The
unmodified EL10 build remains affected.

With the default plugins and the lab overrides above, all three AlmaLinux
10.3 routers on `26.10.0-28~gfc97036` passed 18 feature checks in total.
On each egress TAP, `ip4-output` and `ip6-output` showed their respective
ACL plugin nodes only while the filters were applied. Both address families
blocked the test probes and resumed forwarding after rollback.

On the same EL10 build, `vppctl show features` listed `ip6-punt-acl`
**after** `error-punt` in the original reduced profile. Adding only
`policer_plugin.so` to that profile placed `ip6-punt-acl` before
`ip6-punt-policer`, followed by `linux-cp-punt-l3`, `ip6-punt-redirect`
and finally `error-punt`. All three leaves passed in each of three runs:
18 dual-stack punt arc checks and 54 egress ACL state checks in total.
The policer plugin registers ordering constraints even
without a configured rate limit. This is a lab workaround, not a fix for
the original profile. Use `--ethernet --reduced-ethernet` to repeat it.

#### EL10 punt ordering: isolated VPP candidate

In `src/vnet/config.c`, `vnet_config_init` uses the last registered
feature in the sorted arc as its default end node. Without the optional
policer the ACL lost its ordering constraint relative to redirect.
The [local VPP patch](../../build/vpp/vpp-26.10-punt-acl.patch) orders
each punt ACL directly before its family's redirect in the dependency
graph. Other features may still appear between them. This changes
`libvnet`, not the output ACL plugin or the arca-router packages.

On AlmaLinux 10.3, the original reduced plugin list **without policer**
passed three runs of three leaves with the patched library. All 18
punt arcs showed Linux CP, ACL, redirect and `error-punt` in that order.
All 54 egress state checks matched the expected off/on/off sequence.
The probes confirmed blocking and recovery, and rollback preserved the
foreign ACL. With the installed library, the guard rejected all three
leaves before traffic. The private build has not been validated as a
distribution package; keep the default plugin set in production.

Two additional runs used the same patched library, once with the
standard TAP lab plugins and once with the reduced list plus policer.
Both passed on all three leaves, including foreign ACL preservation
and partial-apply rollback. Across the three profiles, all 15 leaf tests
and 90 egress ACL state checks passed.

Two subsequent counter tests compared the installed library with the
standard TAP profile against the private library without policer in the
reduced profile. In each run, all three leaves recorded exactly three
IPv4 and three IPv6 discard hits apiece (18 per run). After rollback
the egress counters disappeared and both families forwarded again.
`scripts/ethernet-report.py` confirmed the 36 feature states and 36
discard hits across the two logs. The earlier runs did not record these
counter deltas.

Build on a disposable builder VM with no routing services. A private
mount namespace does not isolate memory. In the full RPM build of this
revision, `build/external/packages/ipsec-mb.mk` invokes `make -j` without
a job count. On an 8 GiB VM this exhausted memory and the kernel killed
VPP. The RPM build was stopped and is not a passing test. Before retrying
on a separate builder, bound the nested make jobs and enforce a memory
limit on the entire build process tree.

For the library-only comparison, use a disposable copy of the matching VPP
`26.10.0-28~gfc97036` source with its build dependencies. From the VPP
source root, with `ARCA` pointing to the arca-router checkout:

```bash
git apply --check "$ARCA/build/vpp/vpp-26.10-punt-acl.patch"
git apply "$ARCA/build/vpp/vpp-26.10-punt-acl.patch"
CC=clang CXX=clang++ cmake -S src -B obj -G Ninja -DCMAKE_BUILD_TYPE=release
ninja -C obj -j3 vnet
```

Transfer the library to a dedicated EL10 lab host with the matching VPP
build and the Ethernet integration test binary. The example assumes the
same relative `obj/lib64` path on the lab host.
Keep the library, script and binary outside `/tmp`, `/var/tmp` and
`/run`, which the lab masks. In the following example `TEST` is the
absolute path to the test binary. The mount exists only in the private
namespace; the command does not install the library.

```bash
sudo unshare --mount --propagation private bash -ec '
  mount --bind "$1" /usr/lib64/libvnet.so.26.10.0
  python3 "$2" "$3" --ethernet --reduced-ethernet --without-policer
' lab "$PWD/obj/lib64/libvnet.so.26.10.0" "$ARCA/scripts/irb-lab.py" "$TEST"
```

## Verified Lab (v0.11)

v0.11 was validated on two KVM virtual machines, Debian 13.8 with FRR 10.3 and
Debian 12.15 with FRR 8.4.4, both running VPP `24.10.0-1~gb3a21b9b0~b12` from
the FD.io bookworm repository and connected back-to-back through `af_packet`
interfaces. Verified: eBGP IPv4/IPv6 including import/export policy,
OSPFv2/OSPFv3, BFD, VRRP failover and preempt, routing instances (VRF), MPLS
enablement, restart recovery of VPP/FRR/arca-routerd, NETCONF (ncclient), gRPC
mTLS with role mapping, Web/API RBAC, SNMP, and Prometheus.

## Known Limitations

- **EVPN/VXLAN**: FRR discovers VNIs through kernel VXLAN devices. Static
  VPP tunnels alone do not exchange EVPN routes. In v0.13 the
  [EVPN synchronization worker](../development/vxlan-lab.md) automatically imports remote VTEPs and MACs
  from zebra. With `access-interface` it also provisions the kernel VNI
  and advertises MACs learned on that VPP port. Paired access and L3 VNIs
  support dual-stack symmetric IRB over an IPv4 underlay.
- **Class-of-service**: v0.14.x stores intent only. v0.15 supports
  [output policing and DSCP marking](../configuration/advanced.md#qos)
  with the VPP policer plugin. AF_PACKET ports with Linux scheduling enabled
  also support the fixed `linux-htb-ef` and configurable `linux-htb` maps.
  VPP's [hardware traffic management framework](https://github.com/FDio/vpp/blob/master/src/vnet/tm/FEATURE.yaml)
  requires a driver implementation. The presence of `tm_sys` API messages
  alone does not establish device support.

## Development upgrade evidence

The following historical runs used SQLite schema 2 and the VPP 26.10 API.
The [maintenance lab](maintenance.md) switched from extracted
v0.20.0 binaries on Debian 12, Debian 13 and AlmaLinux 10 and restored the
original binaries and database under traffic. Use a matching database
backup for rollback. These runs do not exercise package scripts, systemd
or an in-place downgrade of the modified database.

The separate KVM guest test installs the actual v0.20.0 package, upgrades
to a development package, and restores the old package and database.
It exercises maintainer scripts and the systemd service with the packaged
user and permissions. Debian 12 and 13 each received 1,500/1,500 ICMP replies.
AlmaLinux 10.3 received 4,500/4,500 with SELinux enforcing.
On all three guests `d38d4c0` restored the v0.20.0 CLI export, reproduced
its SHA256 and refused to overwrite another backup before package rollback.

For IPv4 VRRP on AF_PACKET, review the [host prerequisites](../configuration/routing.md#vrrp)
before switching either peer. The daemon checks the effective LCP parent
`arp_ignore` setting when applying the group. The operator remains
responsible for persistent sysctls and reverse-path filtering on the macvlan.

The [IPv4 failover lab](../development/scale-and-recovery-labs.md#test-ipv4-gateway-failover)
on `5bdc578` met the five-second forwarding and fifteen-second healthy
master targets on Debian 12, Debian 13 and AlmaLinux 10.3. The slowest
observations were 3,120 ms and 3,523 ms respectively. All three runs used
one etcd member and checked ten minutes each before and after rejoin.

The [managed IRB lab](../development/vxlan-lab.md)
tests a cold FRR and VPP upgrade with overlapping dual-stack tenants.
The [four-hour churn tests](../development/scale-and-recovery-labs.md#four-hour-configuration-churn)
on Debian 12, Debian 13 and AlmaLinux 10.3 each completed 2,880 commits without
ICMP loss during churn. The results cover the listed builds and topologies
only. Separate [90-minute management tests](readiness.md)
verified both binaries from the extracted `7696e49` packages and matched
3,240 commit versions across telemetry, Web, NMS and Prometheus with
810,300/810,300 ICMP replies across the three platforms.
KVM package tests upgraded v0.20.0 to `73daaf8` and restored v0.20.0
with an online SQLite backup on all three platforms. The restored files
matched their saved manifests before startup; all 7,500 ICMP probes received replies.
The Debian 13 nine-hour run showed no operational issues and is sufficient for v1.0 resource validation.

## Deferred Gates

On Debian 12, 10,000-route changes can disrupt forwarding with dynamic ARP. See [Netlink buffer sizing](../getting-started/vpp-setup-debian.md#netlink-buffer-sizing).
The HA and restart measurements in the maintenance guide cover only the
documented virtual links, versions and failure modes. They are not service
availability guarantees.

See the [original deferred gates](../archive/v0.11-deferred-gates.md) for the evidence
requirements. NETCONF startup datastore support remains intentionally
unsupported.

## Audit Export

The authenticated Web API exposes `GET /api/audit` for admin-only audit export. Query parameters:

- `limit`: 1-1000, default 100
- `offset`: default 0
- `user`, `action`, `result`: exact filters
- `since`, `until`: RFC3339 timestamps

Responses use schema `arca.audit.v1` and return newest events first.
