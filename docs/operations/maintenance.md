# Change, recover and upgrade a router

English | [日本語](maintenance.ja.md)

## Which configuration wins?

The packaged service reads `/etc/arca-router/hardware.yaml` for port mapping. Its default SQLite datastore is `/var/lib/arca-router/config.db`. If a running configuration exists, startup reapplies it to VPP and FRR. Only an empty datastore bootstraps from `/etc/arca-router/arca-router.conf`. Editing the generated `/etc/frr/frr.conf` is not persistent.

## Collect local diagnostics (v1.4 development)

Run on the router with access to its Unix socket. Choose a new file in a
private directory. The second example also reads an **already enabled**
routerd metrics listener on `127.0.0.1:9091`.

```sh
arca collect diagnostics incident.json
arca collect diagnostics incident-with-metrics.json metrics-port 9091
```

The `arca.diagnostics.v1` JSON report includes UTC collection times, the
CLI build, installed Debian package versions for arca-router, VPP and FRR,
and aggregate HA, VRRP, BFD, LCP, Netlink and route watch status. Installed
versions can differ from running builds. A null check time means no sample.
`metrics-port` adds selected numeric series including VPP replay, VRRP
transitions, BGP families and configuration sync. These are snapshots of
current counters and last observations. Use Prometheus for a time series.

The command accepts `-socket` before `collect` and rejects remote gRPC.
It excludes configuration text, credentials, peer and destination addresses,
logs and raw error messages. Review operational data before sharing. Files
are created with mode `0600`; existing paths, including symlinks, are refused.
Exit 0 means collection succeeded even if a reported service is unhealthy.
Exit 1 means a collection or write failure: look for a partial report and
its `failed_sections` list. Exit 2 means invalid arguments.

## Review a change

Run `arca` from the shell, then enter these commands interactively. Stop if the diff includes unexpected changes or validation fails.

Use the arrow keys to recall commands within this session. Older versions
saved commands in `/tmp/.arca-history`, which may contain sensitive values.
Review that file separately during an upgrade. The CLI no longer reads or
writes it. The router's commit history remains available across sessions.

```text
configure
set interfaces ge-0/0/0 description "Lab uplink"
show | compare
commit check
commit comment "Label lab uplink" and-quit
```

After a successful commit, `and-quit` releases the configuration lock and returns you to operational mode. Run `show configuration` and `show interfaces` there, then repeat the [ping test](../getting-started/quick-start.md).

## Back up before maintenance

Use a new file in a private directory. Backups can contain secrets and the CLI refuses overwrites. `check upgrade backup` checks the destination; `backup configuration` writes the file.

Use a filesystem that supports hard links. The CLI writes a mode `0600`
temporary file in the same directory, syncs and closes it, then links it
to the requested name without replacing an existing entry. Preflight
checks hard-link support and treats dangling symlinks as occupied names.
If the CLI is killed, check for sensitive `.arca-backup-*.tmp` files
before sharing the directory. A secret replaced by `<redacted>` cannot
be restored; the CLI rejects such exports and flags them in rollback
archives. Use `backup configuration` rather than redirecting `show` output.

With `-grpc-address`, the backup destination is on the CLI host. The CLI
checks the router's running configuration over TCP and warns that package
checks were skipped. Run `arca check upgrade` again on the router using
its Unix socket to check the installed file types, binary execute bits
and configuration and state directories.

```bash
umask 077
mkdir -p "$HOME/arca-backups"
cd "$HOME/arca-backups"
arca show compatibility
arca check upgrade
arca check upgrade backup "$PWD/before.conf"
arca backup configuration "$PWD/before.conf"
test -s before.conf
```

Resolve preflight errors first. Also save `hardware.yaml`, VPP startup settings, FRR daemon settings and the previous packages off the router. The configuration export does not include those files.

### Save the SQLite database

**Before upgrading to v1.6.0**, read the [first-start procedure](#sqlite-startup).
Startup upgrades the file format and enables retention of 100 revisions by default.

For a standalone SQLite router, also save the full database to preserve
commit history and audit records. This does not back up etcd. Freeze
configuration changes and finish pending sessions before the final export
and snapshot. From the repository checkout on the router, use Python 3.11+
with `sqlite3` and adjust the source if the service overrides `-datastore`:

```bash
set -o pipefail
dest=$(sudo mktemp -d /root/arca-backup.XXXXXXXX) &&
  sudo python3 scripts/backup-sqlite.py /var/lib/arca-router/config.db "$dest/config.db" |
  sudo tee "$dest/manifest.json"
```

The SQLite backup API includes committed data still in the write-ahead log
(WAL) while the daemon runs. Copying the live main file alone can miss it.
The script checks the standalone snapshot's integrity, schema (1, 2 or experimental 3)
and current commit against its history before publishing a `0600` file
using a hard link. Use a fresh private directory. An existing file or
sidecar is rejected. Record the reported commit ID and SHA256 with the
package version and protect the snapshot as a secret. If the copy times
out under write load, stop writes before retrying.

For schema 3 the helper checks incremental auto-vacuum, history foreign
keys, the current sequence and pending confirmation references. It preserves
the original deadline and retained history, including gaps in sequence
numbers. Restore keeps the same schema. Keep a matching backup for the previous daemon.

Keep the original JSON manifest in trusted storage. After transferring
the snapshot, verify the offline copy against that manifest before use:

```bash
sudo python3 scripts/backup-sqlite.py --verify "$dest/manifest.json" "$dest/config.db"
```

With the v1.3 helper, stage an independent offline copy using
`sudo python3 scripts/backup-sqlite.py --restore "$dest/manifest.json" "$dest/config.db" "$dest/restored.db"`.
The helper verifies both copies and refuses an existing destination or SQLite sidecars. Set the service owner before activating the restored file with the daemon stopped.

Use `--verify` on a standalone copy only, never on the live database.
It rejects symlinks, group or other permissions, and SQLite sidecars.
It checks the digest before opening SQLite read-only, then repeats the
integrity and history checks and compares the schema and commit ID.
If either check fails, do not install the snapshot.

For rollback, stop `arca-routerd` and prevent package scripts from
starting it. Keep the failed database and any `-wal`, `-shm` and `-journal`
files together in a separate directory. Restore the previous package and
its verified snapshot to the configured path, with the service account's
ownership, restrictive permissions and the correct SELinux context.
Never reuse sidecars from a different database. Restart the service and
check `arca show configuration`, `arca check upgrade` and forwarding.
Changes made after the snapshot are absent from the restored database.

### Check feature prerequisites

For a core router, run the target CLI's `arca check upgrade` against the
running daemon. It lists manual checks based on the current configuration:
verify `isisd=yes` for IS-IS and `ldpd=yes` for LDP in `/etc/frr/daemons`.
For MPLS, check the target VPP build records for the
[last-label withdrawal fix](../compatibility.md#mpls-prerequisite).
The `26.10` version string cannot identify the backport. For SR-MPLS,
check `vppctl show plugins` for `srmpls_plugin.so` on the staged router.
The CLI does not inspect remote files or clear these warnings automatically.

For large route changes, review [Netlink buffer sizing](../vpp-setup-debian.md#netlink-buffer-sizing).
From v1.0.1 local preflight warns below `net.core.rmem_max=8388608`. It cannot verify
the live VPP socket and skips the kernel check over TCP.

If the running configuration attaches an IPv6 output filter, preflight
lists the affected logical units. Check `vppctl show features` for punt ordering.
Keep the default plugin set, enable Linux CP and Linux NL, and disable
`vrrp_plugin.so`. This refers to VPP, not FRR's `vrrpd`.

Compare `arca show telemetry paths live` with the target CLI's
`arca show telemetry paths`. Preflight warns about a different event schema
or encoding, duplicate paths, and changes to payload schemas or cardinality
on shared paths. It requires `/system`, `/interfaces` and `/config/running`
for the readiness probes. Other paths may be added without a warning.

## Restore a file or a revision

Start `arca` in the backup directory. Restore replaces the entire candidate, including pending edits. To use history instead, inspect `arca show configuration rollback 1` from the shell and substitute `restore configuration rollback 1` for the file restore below.

```text
configure
restore configuration before.conf
show | compare
commit check
commit comment "Restore known good configuration" and-quit
```

## Upgrade to v1.2.x

v1.2 retains SQLite schema 2 and VPP 26.10. Documented
`set` syntax and NETCONF configuration XML remain compatible within v1.x.
The package tests start from v0.20.0 or v1.0.0; they do not exercise every
supported source release.

1. Direct upgrades support v0.10.x through v0.20.x, v1.0.x and v1.1.x. For older versions, first upgrade to v0.11.x. Schedule a forwarding interruption and have console access. If a legacy profile uses `linux-htb` or `linux-htb-ef`, rename the map or meet the [new scheduler requirements](../configuration/advanced.md#qos) before upgrading.
2. After backup, install arca-router. If still on VPP 24.10, upgrade VPP to 26.10 in the same step.
    - Debian: follow the [package upgrade instructions](../compatibility.md) to switch from `fdio/2410` to `fdio/2610` and keep `startup.conf`.
3. Restart VPP and arca-routerd. Compare `arca show lcp`, `arca show routes`, neighbor state and end-to-end connectivity with the baseline.
4. If package compatibility blocks startup, restore the previous matched package set and settings. Check datastore schema compatibility before starting an older daemon. A configuration rollback alone cannot change the VPP API version.

## Verify published packages

From the repository checkout with Python 3.11+, Git and authenticated `gh`:

```bash
git fetch origin tag v1.0.0
python3 scripts/verify-release.py v1.0.0 --pr 30
```

Use the stable tag and its merged PR number. The verifier checks the
annotated tag, merge commit and publication status. It downloads the release packages (two for v1.0, five for v0.20.0)
 and manifest temporarily, checks GitHub's sizes and digests and
requires matching SHA256 entries. Keep the output for the maintenance
record. Verify the copy you install against the same hash.

## Test Debian package scripts and systemd

Use a Linux host with KVM access, `qemu-system-x86_64`, `qemu-img` and
`genisoimage`. Verify the Debian 13 **generic** cloud image and packages
before running. Use a fresh directory with one DEB per glob:

```bash
bash scripts/package-upgrade-guest.sh "$lab/debian-13-generic-amd64.qcow2" \
  "$lab"/arca-router_1.0.0-*.deb "$lab"/arca-router_1.2.*.deb \
  "$lab"/vpp_*.deb "$lab"/vpp-plugin-core_*.deb "$lab"/libvppinfra_*.deb
```

The guest uses user-mode networking for APT. Append all additional
dependency DEBs, including FRR and `frr-pythontools`, to run without a NIC.
For direct kernel boot, set `LAB_KERNEL` and `LAB_INITRD` to absolute paths
to the kernel and matching initramfs extracted from the same image.

For v1.6.0 or v1.6.1 to a newer 1.6 patch, the report checks a schema 3
snapshot, unchanged running version, active worker and no rebuild directory.
The v1.5.2 path still requires evidence of migration from schema 2.

Set `LAB_RECOVERY=1` on the guest wrapper and add `--require-recovery` to
`scripts/package-upgrade-report.py` to require the following sequence after
the upgrade traffic measurement and reinstallation of the candidate:

1. Kill VPP and wait for a replacement. A guest-only `ExecStartPost` recreates
   the synthetic AF_PACKET links. Check restored configuration and forwarding
   after a daemon restart or a live replay.
2. Restart FRR and require a new zebra process. Check IPv4 and IPv6 connected
   routes across zebra, Linux and VPP, LCP consistency and three IPv4 replies.
3. Kill the daemon during a one-minute confirmed commit. Verify that systemd
   restarts it, the pending ID and deadline survive, and the original configuration
   returns with a rollback entry 59–80 seconds after the CLI request.

The durations include the probes. The uninterrupted traffic result covers only
the earlier upgrade and rollback window. The lab does not measure BGP convergence.

Use `--require-vpp-phases` to require the recovery sequence and its timeline.
`recovery.vpp_elapsed_seconds` records cumulative seconds from the kill request
to first observing a replacement VPP PID, reading the original configuration,
verifying LCP and both connected routes, and receiving three consecutive ICMP
replies. Checks run in order, so these are observation times, not independent
service startup durations. Older logs remain readable with `--require-recovery`.

For a separate view of forwarding, pass `--require-independent`. After the
configuration is readable, the guest starts three checks in parallel:

- `direct`: query zebra, Linux and VPP for both expected connected prefixes.
- `replies`: receive three consecutive IPv4 replies between the client namespaces.
- `routes`: wait for `arca show lcp` to report consistent LCP and matching
  route-watch samples. The daemon samples at startup and every five seconds,
  with limited startup retries for unavailable destinations.

All three times use the same origin. `forwarding` is the final combined
recheck after all three succeed. Probing can populate neighbor caches; these
times include retries and do not measure the exact outage or passive convergence.

The lab derives the AF_PACKET MAC from the host veth using the same `02:fe`
prefix and last four octets as the daemon. It checks both VPP interfaces and
both clients' dynamically learned gateway addresses before and after recovery.
Changing the MAC can leave clients forwarding to the old address until ARP
refreshes, even when the routes already agree.

The wrapper boots a temporary overlay and streams the serial console.
`scripts/package-upgrade-lab.sh` is cloud-init user-data for this guest only.
It installs the first router DEB (v1.0.0 here), starts the packaged unit, commits a hostname, exports
the configuration and snapshots SQLite while the original daemon is running.
The guest needs Python 3.11+ with `sqlite3`. The wrapper includes
`backup-sqlite.py` on the seed ISO and checks its digest in the guest.
Before stopping the daemon, the lab checks that its PID stayed the same,
the snapshot mode is `0600` and its SHA256 matches the reported value.
On rollback it moves the newer database and sidecars aside, installs the
snapshot as the service user, and checks
the digest again before starting the previous daemon. After upgrading,
the guest changes the hostname and exports the new configuration. The
upgraded CLI restores the old export with `commit check` and `commit and-quit`.
The resulting export must match the original SHA256. All three exports
must have mode `0600`. An attempted overwrite must fail and leave the
second export intact. Look for `PASS configuration backup round trip and overwrite protection`
on the console. The guest commits a different hostname before restoring
the old package and database, so a skipped database restore cannot pass
by matching the hostname from the CLI restore.

At each stage it checks the installed version, the service user's running
binary against the installed inode, the boot configuration hashes and two
LCP pairs. Two client namespaces exchange ICMP through VPP during both operations.
The first reply must precede the initial service stop and the last must follow
the final commit. The lab rejects missing or reordered sequence numbers and
reports `max_reply_gap_ms` from the timestamps of consecutive replies.
Save the console output; the wrapper deletes the overlay on exit.

Check one saved console log per run. Choose `debian12` or `debian13` to match the package release suffix:

```bash
python3 scripts/package-upgrade-report.py guest.log --target debian13 \
  --require-online --require-netlink --require-diagnostics
```

`--require-diagnostics` checks the reinstalled candidate after rollback.
The guest enables route watches on the packaged service, verifies both IP
families in `arca show lcp` and Prometheus and checks local `ip6-punt`
ordering with an IPv6 output ACL. Omit it for older captures.

For an additional scale run, set `LAB_SCALE_DIR` to a **new** directory
when invoking `package-upgrade-guest.sh`. This requires 3 GiB of guest
RAM, virtio console support and guest `ethtool` and `openssh-client`
packages (include them for an offline run). After systemd raises the
ceiling, the guest starts an isolated forwarding lab under that limit
and streams its evidence over a virtio port. Extract the archive and
compare with the unpacked candidate. To run dual-stack eBGP in a fresh
namespace after the static test, also set `LAB_BGP_MAX` to `10000`,
`20000`, `25000`, `50000` or `100000` before boot. The two largest
profiles reserve 3.5 GiB and allow 30 minutes for the guest, including
evidence replay. Above 10,000, each step adds 5,000
prefixes per family. Current profiles require an unmodified 16 MiB effective
socket and live peers through withdrawal. Add `--require-bgp "$LAB_BGP_MAX"`
to the check below to enforce that profile. `--scale-dir` replays both
captures when BGP is present and compares the OS, build, effective buffer,
static timings and BGP levels to the console.

For the burst profile set `LAB_BGP_MAX=25000 LAB_BGP_FLAP=3`. This jumps
directly from 10,000 to 25,000, withdraws and restores the increment three
times and withdraws all routes. Add `--require-flap --require-bgp 25000`
on replay. Use `--flap-cycles 3` for standalone BGP replay.

For a two-vCPU placement comparison, add `LAB_BGP_SPLIT_CPU=1` to the
guest launch. This affects only the isolated BGP run: VPP inherits CPU 1,
the lab reader, FRR, routerd and probes inherit CPU 0. Each stage records
the main-thread affinity of VPP, zebra and the reader. Replay checks
these masks and marks the result `split_cpu: true`. This is a separate
profile from normal scheduling; no host CPU is reserved.

Current BGP captures spool zebra JSON to a temporary file in the evidence
directory and compress each family before collecting the next one.
`verified_ms` now includes snapshot compression. The `dump` records in
`bgp.log` include per-command wall times and, where `/proc/pressure` is
available, system-wide CPU, memory and I/O stall counter deltas in
microseconds. They do not attribute stalls to a specific process.

```bash
tar -xzf "$LAB_SCALE_DIR/scale.tar.gz" -C "$LAB_SCALE_DIR"
python3 scripts/package-upgrade-report.py guest.log --target debian13 \
  --require-online --require-netlink --require-diagnostics --require-scale \
  --scale-dir "$LAB_SCALE_DIR" --package-dir "$lab/dev"
```

Add `--require-upgrade-trace` to the combined replay for new Debian
captures. The guest checks that the VPP systemd invocation ID stays the
same through rollback. Replay checks `upgrade.ping` against the console
SHA256, reply sequence, measurement window and maximum gap. The two
`gap_phases` identify the replies bounding that gap, not its cause.

`--require-netlink` verifies two VPP restarts in the disposable guest
after the traffic and rollback checks. The guest reinstalls the candidate,
creates an LCP pair and checks the route socket itself. A 212,992-byte
ceiling must rise to 8 MiB, a 16 MiB ceiling must remain unchanged, and
the effective receive buffer must be at least 16 MiB in both cases.
Add `--legacy-netlink` only for older 4 MiB floor captures. Omit
`--require-netlink` for captures without startup checks.

`--require-online` requires schema 2, a snapshot commit ID matching the
short ID of the pre-upgrade commit, and matching SHA256 records before
upgrade and after restore. Omit it for older stopped-daemon copies;
those report `online_snapshot_sha256: null`.

The report accepts both local Debian names (`-1~debian13`) and published
asset names (`-1.debian13`). Keep the package version and architecture intact.

The report checks the package names, CLI builds, service and LCP checks,
backup and restore order, stage probes and final packet summaries. It
requires five distinct commits with versions 2, 3, 4, 5 and 3: the last
commit starts from the restored version 2 database. The guest calculates
the maximum reply gap; the console does not contain individual timestamps.

In the 2,304 MiB guest, the default VPP installer reserved 959 two-MiB
hugepages, and the kernel killed APT. The lab sets `VPP_INSTALL_SKIP_SYSCTL=1`
for installation and starts VPP with 4 KiB buffers. This skips the package's
immediate sysctl reload only; it does not change its settings for future boots.

Debian 13 with FRR 10.3 and VPP `26.10.0-27~g69027bb09` passed the
offline upgrade from v0.20.0 to `1.0.0~dev-1.debian13` (`d52c2bb`) and
rollback. After neighbor warm-up all 1,500 ICMP requests at 20 ms intervals
received replies across both changes. The three stage checks each received
3/3 replies. A fixed count lets the final request complete before scoring.

Debian 12 (kernel `6.1.0-58-amd64`, FRR 8.4.4, same VPP build) also
received 1,500/1,500 replies with a maximum reply gap of 59.26 ms.
Use `debian-12-generic-amd64.qcow2`, the `debian12` packages and matching
Bookworm dependencies. Both runs verified new commits before upgrade,
after upgrade and after restoring the previous database.

Repeating the tests with the same systemd journal capture used on EL10
gave 1,500/1,500 replies on each Debian guest. Maximum gaps were 40.11 ms
on Debian 12 and 34.41 ms on Debian 13.

With `d38d4c0`, both Debian guests also passed the configuration export,
restore and overwrite checks. Each received 1,500/1,500 replies; maximum
gaps were 45.60 ms on Debian 12 and 31.96 ms on Debian 13.

## Rehearse a binary upgrade under traffic

Run the Python labs with assertions enabled. Remove `-O` or `-OO` and
unset `PYTHONOPTIMIZE` before launching a lab or its Go test wrapper.
The core and RPKI labs rely on assertions for forwarding and isolation checks.

Use a disposable Debian 13 VM with VPP 26.10 (AF_PACKET, Linux CP and Linux Netlink), FRR 10.3, Python 3.13, OpenSSH, iproute2, iputils-ping, ethtool and util-linux. Debian 12 uses Python 3.11, FRR 8.4.4 and `debian12` DEBs. From the source tree, extract both verified DEBs outside `/tmp` and `/run`. Run one lab at a time.

```bash
lab=$(mktemp -d /var/tmp/arca-test.XXXXXXXX)
sudo mkdir -p /var/lib/arca-router  # mount point for private lab state
dpkg-deb -x arca-router_0.19.0-1.debian13_amd64.deb "$lab/old"
dpkg-deb -x arca-router_0.20.0-1.debian13_amd64.deb "$lab/new"
sudo unshare -nm --propagation private -pf --kill-child --mount-proc \
  python3 -u scripts/readiness-lab.py "$lab/old" --upgrade "$lab/new"
sudo unshare -nm --propagation private -pf --kill-child --mount-proc \
  python3 -u scripts/readiness-lab.py "$lab/new" --seconds 300
```

The first run keeps VPP and FRR running, checks the rollback archive, stops the daemon, copies its SQLite database and switches binaries. It then restores the previous database and binaries and verifies a fresh commit. `ready_ms` ends at the first successful configuration read, not the first forwarded packet. This tests binary and datastore compatibility; package scripts and systemd are outside the lab.

The second run sends 1,200-byte ICMP payloads every 20 ms between two namespaces and changes an interface description every five seconds. Each cycle checks CLI, telemetry, NETCONF, Web/NMS and metrics, then reports daemon RSS, descriptors and sockets. Compare samples after warm-up. A short run cannot establish 24-hour stability. With v0.19 and v0.20, OpenSSH can exit 255 after `close-session`; the lab reports this separately and still requires all three NETCONF messages including the final OK.

Telemetry probes require JSON `snapshot` events for `/system`, `/interfaces`
and `/config/running`, with the expected path and schema. An `error` event
fails the check even if the CLI exits successfully. The lab checks the
hostname and both managed ports. Each churn commit must return the same
configuration version as running telemetry, Web status, NMS status and
Prometheus. Only the version numbers from these checks are added to the
scrape record. With `--evidence-dir`, `churn-report.py` reports how many
cycles it cross-checked as `verified_management_cycles`. Older archives
without paired versions report zero.

The NETCONF check parses the server hello and the replies to `get-config`
and `close-session` in order, including their message IDs. A constant
hostname alone cannot detect stale data, so the description on `ge-0/0/0`
must match the current commit (`cycle-0` for the first commit). The
scrape records only this marker from the XML. `--require-netconf` rejects
older archives, which otherwise report `verified_netconf_cycles: 0`.

After at least 12 cycles,
the final `resources` record reports the peak and the medians of the second
and last quarters for each counter. Compare those windows to distinguish a
temporary connection from persistent growth. `churn_seconds` excludes the
time spent waiting for the last ICMP probes. For an optional 24-hour check, use
`--seconds 86400` and allow extra time for the probes to finish.

`sqlite_bytes` sums the logical lengths of the configuration database,
WAL and shared-memory file. Commit history occupies storage, and a
checkpoint can change this total independently of daemon RSS. `commit_ms`
measures a Web commit through the version reply; `management_ms` measures
the subsequent CLI, telemetry, NETCONF, Web/NMS and Prometheus checks
together. Both timings exclude the five-second pacing delay. The report
uses nearest-rank p50, p95, p99 and p100 (maximum) over all cycles.

For builds exposing Go metrics, compare RSS with `arca_routerd_go_heap_live_bytes`
and `arca_routerd_go_goroutines`. Compare live heap samples only after
`arca_routerd_go_gc_cycles_total` advances: scraping does not force a collection.

Save the unfiltered output of one run using `--seconds` (at least 12 cycles)
and a build with Go metrics. Run `python3 scripts/churn-report.py churn.log`
to compare four equal time intervals. Each heap median includes only samples
where the GC counter advanced since the previous poll. `null` means no fresh
sample. The report requires consecutive cycles, a lossless traffic summary
and the final PASS. For an ongoing run add `--partial`; `complete: false`
means the result is provisional. Check the duration and trends separately:
completion alone does not establish 24-hour stability.

For a completed four-hour run, add `--min-seconds 14400`. For a full day
use `--min-seconds 86400`. Both the churn duration (`seconds`) and
the elapsed time reported by ping (`ping_elapsed_ms`) must cover the
minimum. A longer ping cannot extend the churn duration. The report
also requires a sample in the final five seconds and at least
`50 × (minimum seconds + 2)` probes. This is a count, not a guarantee
of 50 replies in each second. Older logs without a ping time can still
be summarized without `--min-seconds`. The minimum cannot be combined with
`--partial`. Review the resource trends separately. The report rejects
duplicate ICMP replies and errors, extracts the ping RTT summary in ms,
and recomputes commit and management percentiles when timings are present.
They must match the lab's final report.

With `--min-seconds`, the RTT summary is required and the longest gap
between samples, including the start and end boundaries, must not exceed
ten seconds (two sampling intervals). `peaks` and the lab's count-based
quarter medians are recomputed from the log. The separate `quarters`
comparison uses elapsed time and excludes stale heap readings.

With `--evidence-dir`, replay also compares the Prometheus daemon uptime
with the lab's elapsed time on every churn cycle, excluding setup and
planned restarts. `daemon_uptime.offset_range_ms` is the range (maximum
minus minimum) of uptime minus elapsed time. A constant startup offset
is normal. Replay rejects non-increasing uptime, duplicate or partially
missing readings, and a range over one second. A long delay between
scraping and recording a cycle can also cause a timing mismatch.
`--require-uptime` rejects older evidence with no uptime readings at all.

On Debian 13, a 30-minute run of `97cc416` completed 360 commits with
`/interfaces` telemetry and 90,100/90,100 ICMP replies (mean RTT 17.799 ms,
maximum 24.354 ms). Median descriptors and sockets were 20 and 5 in every
quarter. Median RSS rose from 43,496 KiB in the second quarter to 59,192 KiB
in the last, with a peak of 119,416 KiB. This run does not establish a
long-term memory plateau.

#### Four-hour configuration churn

Each run completed 2,880 commits in 14,400 seconds and
received all 720,100 ICMP replies. Arrows compare second-hour and
last-hour medians. Heap counts include only samples after a new GC.

| Measurement | Debian 12 | Debian 13 | AlmaLinux 10.3 (SELinux enforcing) |
| --- | ---: | ---: | ---: |
| Build | `4be93d7` | `d52c2bb` | `4be93d7` |
| Mean / maximum RTT (ms) | 17.020 / 25.233 | 17.526 / 25.659 | 4.112 / 7.083 |
| Longest sample gap (s) | 5.052 | 5.079 | 5.070 |
| Peak RSS (KiB) | 120,612 | 121,848 | 123,676 |
| RSS (KiB) | 67,960 → 68,252 | 64,538 → 64,756 | 64,376 → 64,816 |
| Live heap (bytes) | 3,009,704 → 3,015,896 | 3,028,276 → 3,044,848 | 3,045,720 → 3,054,132 |
| Fresh heap samples (second / last hour) | 210 / 207 | 218 / 218 | 212 / 216 |
| File descriptors | 22 → 20 | 22 → 20 | 20 → 20 |
| Sockets / goroutines (both hours) | 5 / 46 | 5 / 46 | 5 / 46 |

Debian 13 recorded 2,880 matching Prometheus scrapes. The archive predates
per-API version records (`verified_management_cycles: 0`). Median logical
SQLite size including WAL and shared memory rose from 7,053,464 to
10,772,728 bytes. Web commit p50 / p95 / p99 / maximum was
2.434 / 5.157 / 7.098 / 13.694 ms. The subsequent management checks
took 130.323 / 141.592 / 148.020 / 197.206 ms.

Before the AlmaLinux churn window, separate routerd, FRR and VPP restarts
took 288, 177 and 1,312 ms to become ready. The first two lost no probes.
VPP lost 60 between replies, with a maximum gap of 1,279.92 ms. These
console results predate raw restart traces and per-cycle management
version records.

### Measure recovery

Recovery objectives for these isolated virtual links are checked on each
run. For all three restarts the readiness check must pass within five
seconds. Routerd and FRR restarts must lose no probes. For VPP the maximum
reply gap is five seconds, allowing for the three-second reconciliation
interval. These are lab acceptance limits, not service-level guarantees.

Enable the VPP Linux Netlink plugin and install iperf3 for the TCP test. Use `--throughput` for two sequential ten-second single-stream tests, one per direction. `--restarts` measures the longest gap between consecutive ICMP replies during each independent restart.

Before killing `arca-routerd`, the lab holds a NETCONF candidate lock and
edits the hostname without committing. A read-only SQLite connection checks
that the lock and edit belong to the same session. After restart, the test
requires an empty lock and candidate store, one new successful `startup_cleanup`
audit record reporting removal of one lock and one candidate, unchanged
running configuration and commit history, and a
valid rollback archive. It also commits a fresh change after all restarts.

When `--restarts` and `--evidence-dir` are combined, the lab keeps the
timestamped `*.ping` traces and `*.timing.json` files for routerd, FRR and
VPP. Save the console log separately. Replay the checks from the checkout:

```bash
python3 scripts/restart-report.py restart.log --evidence-dir "$lab/run-01"
```

For the v1.1 targets add `--require-vpp-500ms --require-cleanup` to the
restart replay and `--require-one-second` to the VRRP `ha-report.py`
replay. These compare raw timestamps before rounding. VPP measures the
largest gap between replies; VRRP measures failure to the first packet
via the surviving router. A five-second recovery check alone does not
establish either target. The VRRP option does not apply to `--quorum`.

Use `--restarts --router-links --evidence-dir DIR` for a separate test of
routerd creating the AF_PACKET ports, rather than adopting ports created
by `vppctl`. The private mount namespace maps two synthetic PCI names to
veth devices. No physical NIC is tested. `--crash-vpp` simulates abrupt
process loss (SIGKILL) instead of the normal graceful stop. Report these
profiles separately; both include startup and address replay in the gap.
Runs marked `exit_wait: pidfd` use Linux child-exit notification instead
of Python's timed wait loop. The measured gap still includes the entire
stop. This change affects the lab supervisor, not routerd.

To compare an isolated startup profile, add `--lean-plugins` to
`--restarts --router-links`. Both starts use the same explicit plugin
list. Replay checks the saved startup files and reports `lean_plugins`.
Keep these results separate from the default lab profile. On Python 3.11+
add `--package-dir "$lab/dev"` to `restart-report.py` to verify the CLI
and routerd SHA256 hashes against the extracted candidate.

The report compares monotonic readiness times, reply counts, missing
sequences and maximum gaps with the console results. It requires at least
10 replies before each restart and 20 after readiness. Duplicate or
reversed sequences and backwards ping timestamps invalidate the trace.
Loss counts only holes between replies because stopping ping can leave
an outstanding request. The live lab compares SQLite rows before and after
the restart. `cleanup.json` stores counts, SHA256 fingerprints of the running
configuration and commit history, and the new cleanup audit result without
exporting the configuration text. Replay checks the file digest against the
console, then verifies the counts, fingerprints and audit ID. Add
`--require-cleanup` to reject older runs that only logged cleanup success.

On Debian 12 (`5bdc578`), strict replay confirmed removal of one lock and
one candidate, with unchanged running configuration and two history rows.
Routerd, FRR and VPP became ready in 523, 79 and 1,281 ms, with maximum
reply gaps of 31.92, 35.97 and 1,263.96 ms. Only VPP lost probes (52).
After recovery all 12 management cycles matched and all 3,100 probes
received replies.

The same strict replay passed on AlmaLinux 10.3 (`5bdc578`). Readiness
times were 232, 176 and 1,307 ms and maximum gaps were 24.01, 23.93 and
1,277.94 ms respectively. Only VPP lost probes (60). All 12 subsequent
management cycles matched and all 3,100 probes received replies.

On Debian 13 (`5bdc578`), strict replay confirmed the same cleanup,
12 matching management cycles and 3,100/3,100 replies after recovery.
Routerd, FRR and VPP were ready in 339, 178 and 1,181 ms. Maximum
reply gaps were 39.92, 31.94 and 1,220.00 ms; only VPP lost probes (50).

To retain evidence after namespace teardown, add `--evidence-dir "$lab/run-01"`
and redirect stdout and stderr to a separate file. Choose a new directory
under a persistent parent outside the isolated mount points. The lab creates
it with mode `0700`. `environment.json` records OS, kernel, FRR, VPP,
arguments and the version and SHA256 of each CLI and daemon. `router.log`
spans restarts. `metrics.jsonl.gz` contains one JSON record per successful
Prometheus scrape, with Unix time, package path and full metrics text.
Review the files for sensitive data before sharing them.

After the churn run, cross-check the saved records:

```bash
python3 scripts/churn-report.py churn.log --evidence-dir "$lab/run-01"
```

After accounting for setup, upgrade and restart checks, the report requires
one scrape per cycle. It compares the running configuration version with the
Web commit reply and checks the GC counter, live heap and goroutine count
against each log entry. Missing, extra or inconsistent samples fail the check.
It also checks the requested duration and packet count for completed runs.
`daemon_sha256` comes from `environment.json`; compare it with the binary
extracted from the verified package. For `--partial`, use a snapshot ending
at the same cycle in both files.

For a full-day run, use Python 3.11+ and the independently verified
package extracted on the analysis host. `--package-dir` checks both
`usr/bin/arca` and `usr/sbin/arca-routerd` against the recorded SHA256
values and requires the per-cycle management versions. It rejects older
Prometheus-only archives. Check for `verified_package_binaries: true`
and review the resource trends before signing off.

```bash
python3 scripts/churn-report.py churn.log --min-seconds 86400 --require-netconf \
  --evidence-dir "$lab/run-01" --package-dir "$lab/dev" --require-uptime \
  --require-resource-windows
```

```bash
sudo unshare -nm --propagation private -pf --kill-child --mount-proc \
  python3 -u scripts/readiness-lab.py "$lab/new" --throughput --restarts
```

The readiness checks differ: after `SIGKILL` of arca-routerd, read the previously committed setting; after restarting FRR, find the connected prefix in zebra; after restarting VPP, find the replayed egress address. The lab recreates the two tagged AF_PACKET ports for VPP, while the daemon restores the IP configuration. The test uses directly connected networks. The maximum reply gap includes probe spacing and scheduling delay; it is not a routing-protocol convergence guarantee.

### Compare live route prefixes

Start `arca-routerd` with `--route-watch=192.0.2.5,2001:db8::5` (replace
these with up to eight distinct unicast destinations with expected routes).
The optional check compares the selected zebra prefix, Linux `ip route get
fibmatch` in the main table and VPP table 0 every five seconds. Each
destination has a one-second budget. This does not compare next hops,
VRFs or reachability. An absent or unreadable match is `unavailable`.

After the initial sample, the daemon retries only destinations still marked
`unavailable`, waiting one second between rounds. It runs at most three extra
rounds and skips a retry if its one-second query budget would overlap the
first scheduled check. A valid comparison ends retries for that destination,
including a `pending` difference. Skipped destinations keep their timestamps
and state. Later failures follow the regular five-second schedule.

VPP can install a host entry after neighbor discovery. When zebra and
Linux agree, the watch reports the connected prefix only if VPP confirms
an `adjacency` host entry and an `interface` route for that exact prefix,
both with one path on the same interface. Explicit CLI and API host
routes remain visible as more-specific routes.

`arca show lcp` reports `pending` on the first difference and `mismatch`
on the second consecutive difference, retaining the first sample time.
Only a successful three-way match records recovery. In Prometheus use
`arca_router_route_watch_state{state="mismatch"} == 1` and check
`state="unavailable"` separately. The `arca_router_route_watch_` gauges
`checked_timestamp_seconds`, `last_mismatch_timestamp_seconds` and
`last_recovery_timestamp_seconds` use Unix seconds (zero means never
since daemon start). These samples are independent of Netlink counters.

With `--route-watch`, check `arca_router_route_watch_prefix_available`
by `destination` and `source` (`zebra`, `linux`, `vpp`). Zero includes
missing routes and failed queries. `arca_router_route_watch_prefix_equal`
reports `zebra_linux`, `zebra_vpp` and `linux_vpp` pairs only when both
prefixes are available. These are individual observations; use `state`
for confirmed mismatches. If only zebra is unavailable, check its selected
route and peer next-hop tracking even when Linux and VPP agree.

Once per second the same option enables a separate read of the zebra PID
file and procfs. Check `arca_router_zebra_checked_timestamp_seconds` for
freshness. `arca_router_zebra_process_observed == 0` can also indicate
unreadable files. `increase(arca_router_zebra_process_changes_total[5m])`
counts observed changes of PID or start time. Check FRR logs for the cause.

`arca_router_zebra_netlink_candidate_available` requires a visible zebra
process and exactly one NETLINK_ROUTE socket with the observed Debian
FRR subscription mask (`800405f5` or `800404ec`). Ownership is unverified.
The `socket_drops` gauge under the same candidate prefix disappears on
ambiguity or loss of visibility. `observed_drops_total` starts at zero,
counts increases and includes the initial count on replacement sockets.
Short-lived drops may be missed. Correlate with `recvmsg overrun` logs;
never trigger a restart solely from these metrics.

To exercise detection and recovery, run the isolated readiness lab with
`--check-route-watch --evidence-dir "$lab/watch-01"`. It inserts and
removes a more specific VPP-only route and saves CLI and metrics snapshots.

Use `--check-netlink-loss --evidence-dir "$lab/loss-01"` in a separate
run. It pauses only the disposable VPP, fills its small receive queue
with updates in table 4242 and compares the kernel drop counter with
the CLI and Prometheus after VPP replaces the socket. It checks forwarding
after recovery. The daemon reads the previous inode before asking VPP for
the current one. A drop followed by replacement between one-second samples
can still be missed; inspect the independent replacement count too.

Save the two console logs separately. Replay compares both package
binaries, CLI and Prometheus incident times, and the fault evidence.
The watch check requires a second, unaffected neighbor in the capture.

For a management soak after recovery, combine `--check-route-watch`
with `--seconds 5400` in a fresh run without restarts or upgrades.
Run both `churn-report.py` and `route-monitor-report.py` against the
same log and evidence. The latter verifies each cycle's Prometheus
sample: both watches must stay `ok`, the incident times must persist,
and no socket changes or drops may occur. `monitoring.max_age_seconds`
reports the oldest observed samples (limits: 10 s for routes, 4 s for
Netlink). This tests freshness at scrape time, not between scrapes.

```bash
sudo python3 scripts/route-monitor-report.py "$lab/watch-01.log" \
  --evidence-dir "$lab/watch-01" --package-dir "$lab/dev"
sudo python3 scripts/route-monitor-report.py "$lab/loss-01.log" \
  --evidence-dir "$lab/loss-01" --package-dir "$lab/dev"
```

### Test dual-stack BGP route scale

Use the same isolated Debian host, extracted package and prerequisites
as the static route lab. The test starts private FRR, VPP and arca-routerd
processes and two eBGP sessions on a synthetic CE. Each family alternates
host routes between two next-hop addresses on that CE (one MAC, no ECMP).

```bash
sudo timeout 300 unshare -nm --propagation private -pf --kill-child --mount-proc \
  python3 -u scripts/bgp-scale-lab.py "$lab/dev" --levels 100 1000 10000 \
  --evidence-dir "$lab/bgp-01" >"$lab/bgp-01.log" 2>&1
sudo python3 scripts/bgp-scale-lab.py "$lab/dev" --replay --require-sessions \
  --evidence-dir "$lab/bgp-01"
```

`--require-sessions` requires both peers to remain Established at each
checkpoint, with the expected prefix count, including zero after withdrawal.
Each peer must report exactly one establishment and zero drops. A reconnect
followed by full route recovery still fails this check.
Older captures without bgpd summaries can be replayed without this flag;
they report `verified_sessions: false`.

To repeat a burst on the same sessions, run with
`--levels 100 1000 10000 25000 --flap-cycles 3`. After the first rise to
25,000 per family, withdraw and restore the last 15,000 three times, then
withdraw all prefixes. Pass `--flap-cycles 3` on replay too. Each step has
its own `step-N/` directory. Replay requires one establishment and zero
drops per peer, including after final withdrawal. Use a new evidence
directory and allow time for repeated full table dumps.

If the tables still disagree after 45 seconds, inspect `failure.json`
and `failed-COUNT-vFAMILY.json.gz` for the failing stage. Completed
stage timings in `partial-stages.json` are diagnostic only. Replay rejects
partial runs even if the preceding stages matched.

Levels are cumulative **per family**. Both sessions withdraw everything at
the end. Replay checks the two binary hashes, selected zebra routes, Linux
BGP routes and VPP rewrites for every test prefix, representative forwarded
pings, Netlink drops and socket identity. Continuous pings to the existing
CE addresses must span all changes with no missing sequence numbers between
replies. One unanswered final request per family is allowed at shutdown.
`verified_ms` includes UPDATE transmission, polling and reading and checking
all three tables; it bounds convergence from above. RSS is a snapshot in
KiB, not peak memory. The default observes the actual startup buffer.
The lab accepts up to 250,000 prefixes per family. Check withdrawals as
well as additions: a complete final FIB can hide a socket replacement.
`--netlink-buffer` with `4m`, `8m`, `16m`, `32m` or `64m` forces a request
on the private socket only (Linux reports twice the requested size);
record these comparisons separately and use a fresh directory each time.

#### BGP burst results

On 2026-12-20 JST we tested the released v1.5.2 amd64 packages on isolated
Debian VMs (4 vCPUs, 8 GiB each, 3,400 MiB lab memory limit). We used
`--netlink-buffer 8m --check-bgp-metrics` (16 MiB effective, private socket)
and the default BGP advertisement timers. Each row is one run. Staged
levels were `100 25000 50000 75000 100000`; `--levels 100000` sends one
burst per family starting from zero. Both sessions stayed up, all paths
matched and we observed no Netlink drops, socket changes or gaps in reply
sequence numbers. One ping per family may still be in flight at shutdown.

| OS | Profile | Last addition / full withdrawal verified (s) | Maximum CE reply gap IPv4 / IPv6 (ms) |
|---|---|---:|---:|
| Debian 12 | Staged | 17.834 / 5.766 | 362.318 / 354.426 |
| Debian 13 | Staged | 14.443 / 4.158 | 345.643 / 345.593 |
| Debian 12 | Burst | 16.325 / 6.477 | 351.786 / 351.735 |
| Debian 13 | Burst | 12.836 / 4.308 | 298.508 / 300.640 |

The burst runs used the revised collector. It checks both bgpd counts
before requesting full tables. `received_ms` includes UPDATE transmission
and polling (null if the preliminary wait expires). Counts reached 100,000
in 1.743 / 1.072 s on Debian 12 / 13. This does not establish forwarding
readiness. `verified_ms` includes sequential dumps, checks and compression.
The runs use different increments and collectors, so their difference
cannot quantify a speedup.

| Burst RSS (KiB), VPP / routerd / zebra / bgpd | Before | After addition | After withdrawal |
|---|---|---|---|
| Debian 12 | 311604 / 101356 / 13464 / 18300 | 575592 / 103720 / 411480 / 158624 | 575592 / 105768 / 325352 / 100844 |
| Debian 13 | 468684 / 101780 / 13620 / 17356 | 586648 / 106656 / 131216 / 171448 | 586672 / 106916 / 125960 / 132284 |

RSS remained above baseline. These snapshots include the impact of table
collection and cannot establish a leak. Before attempting a million routes,
budget for FRR dumps, VPP memory, kernel routes, queue pressure and the
collector. The lab currently stops at 250,000 prefixes per family.

For a separate reconnect test use `--levels 100000 --reconnect` with the
same buffer and metrics flags. Replay with `--replay --reconnect` in place
of `--replay --require-sessions`. Do not combine with `--flap-cycles`.
After verifying 100,000 per family, terminate both speakers. An immediate
connection attempt was reset on Debian 12. The lab now waits until both
peers report Active or Connect, then reconnects without advertising routes.
It checks zero paths, reannounces all routes and finally withdraws them.
Each peer must show exactly two establishments and one drop after reconnect.

On Debian 12 / 13, disconnect through empty-table verification took
6.985 / 4.669 s, then reannouncement through verification took
18.079 / 13.592 s. Maximum CE reply gaps across families were 364.999 /
377.339 ms. Continuous probes target connected addresses; learned paths
are probed at populated checkpoints only. Across staged, burst and reconnect
runs, peak sampled Netlink receive memory was 7,517,440 / 5,760,000 bytes.
All six replays passed, including BGP metrics and socket continuity.

#### Memory after repeated BGP withdrawals

Use one level and `--full-cycles N` (2–20). The same two sessions must
survive every burst and full withdrawal. Each `step-N` directory holds a
separate checkpoint. Use a new evidence directory, outside the private
mounts. The following example limits memory for the disposable lab scope.

```bash
sudo systemd-run --scope -p MemoryMax=3400M timeout 750 \
  unshare -nm --propagation private -pf --kill-child --mount-proc \
  python3 -u scripts/bgp-scale-lab.py "$lab/dev" --levels 100000 \
  --full-cycles 6 --netlink-buffer 8m --check-bgp-metrics \
  --evidence-dir "$lab/full-01" >"$lab/full-01.log" 2>&1
sudo python3 scripts/bgp-scale-lab.py "$lab/dev" --replay --full-cycles 6 \
  --check-bgp-metrics --evidence-dir "$lab/full-01"
```

Compare `before_rss_kib` before the UPDATEs, `before_dump_rss_kib`
after the preliminary bgpd check, and `rss_kib` after table verification.
Each withdrawal also records `idle_rss_kib` after ten seconds without new
updates following verification and the optional metrics scrape. Probes
continue. Replay reports the first-to-last idle change separately from
the initial allocation. `memory.observed_collections` uses the last completed
Go GC at each scrape and skips repeated readings of the same GC. Scrapes
precede the idle period and can miss intermediate collections. No GC is forced.

For a longer run, use `timeout 1800`, `--full-cycles 20` and a fresh
directory in the capture above. Keep `--check-bgp-metrics`. Replay with:

```bash
sudo python3 scripts/bgp-scale-lab.py "$lab/dev" --replay --full-cycles 20 \
  --require-sessions --check-bgp-metrics --memory-windows \
  --evidence-dir "$lab/full-20"
```

Use `"$lab/full-20"` as the capture directory too. `--memory-windows`
requires 8–20 cycles. `memory.routerd_windows` divides complete cycles
into four consecutive groups (five cycles each for 20). Compare the
median and maximum RSS after ten seconds idle with the median goroutine
count scraped just after withdrawal. The heap median uses only new GC
observations at addition or withdrawal after the first scrape. A skipped
GC number contributes no inferred sample. A group with no new observation
has `fresh_heap_samples: 0` and a null median. Compare later groups for
growth after warm-up; RSS also includes memory outside the live Go heap.

The v1.5.2 packages passed six cycles of 100,000 prefixes per family per OS
on 2026-12-20 JST. All three tables, BGP metrics and the original sessions
passed replay. Netlink recorded zero drops and no socket replacement.
Maximum connected CE reply gaps were 677.357 ms on Debian 12 and 380.839 ms
on Debian 13. One IPv4 probe was outstanding at shutdown on Debian 13.

| RSS after withdrawal and ten seconds idle (KiB) | 1 | 2 | 3 | 4 | 5 | 6 |
|---|---:|---:|---:|---:|---:|---:|
| Debian 12 routerd | 107960 | 112296 | 118440 | 39880 | 39540 | 42292 |
| Debian 12 VPP | 583192 | 583192 | 585240 | 585240 | 585240 | 585240 |
| Debian 12 zebra | 333628 | 395008 | 403940 | 362888 | 362884 | 361064 |
| Debian 12 bgpd | 132320 | 131828 | 147648 | 152240 | 154900 | 154900 |
| Debian 13 routerd | 107008 | 113252 | 119600 | 123796 | 38212 | 38204 |
| Debian 13 VPP | 578388 | 582496 | 584552 | 584556 | 584556 | 584556 |
| Debian 13 zebra | 125200 | 126300 | 126300 | 126564 | 122656 | 126384 |
| Debian 13 bgpd | 108900 | 160476 | 172088 | 172892 | 172892 | 172892 |

From the first addition to the final withdrawal, routerd's last-GC live
heap fell from 69,342,552 to 2,625,408 bytes on Debian 12 and from
69,348,152 to 2,573,944 on Debian 13. No process showed sustained idle
growth throughout the run. Debian 12 zebra RSS **after addition and table
verification** rose each time (337724 → 523140 KiB), while idle RSS peaked
in cycle 3. Installation and table collection overlap; their individual
costs remain unclear. Six cycles cannot rule out slower leaks.

#### Debian 12: memory cost of zebra JSON

On 2026-12-20 JST we compared two fresh FRR 8.4.4 processes on the same
Debian 12 VM with the v1.5.2 package. Each ran three dual-stack bursts of
100,000 routes per family and three full withdrawals. The script checks
the original sessions, all Linux paths and VPP rewrites before starting
a 15-second window. Only `json` reads and verifies the full IPv4 and IPv6
zebra BGP tables in sequence during that window. Both profiles wait ten
seconds after verifying withdrawal. Neither observed Netlink drops or a
socket replacement. This diagnostic omits continuous traffic probes;
use `bgp-scale-lab.py` for acceptance testing.

```bash
for profile in control json; do
  sudo systemd-run --scope -p MemoryMax=3400M timeout 350 \
    unshare -nm --propagation private -pf --kill-child --mount-proc \
    python3 -u scripts/zebra-memory-lab.py "$lab/dev" --profile "$profile" \
    --evidence-dir "$lab/zebra-$profile" || break
done
```

| zebra, KiB | Control | JSON |
|---|---:|---:|
| First install, before observation (RSS) | 132940 | 134396 |
| Process high-water mark (`VmHWM`) | 148112 | 917860 |
| Idle RSS after withdrawal 1 / 2 / 3 | 131220 / 134252 / 134124 | 140472 / 148656 / 134540 |

The JSON process's lifetime high-water mark rose from 144424 to 907104 KiB
during the first IPv4 read. The two runs differed by **751.71 MiB at peak**
and **0.41 MiB after the last withdrawal**. The full reads account for a
large transient cost. This test did not reproduce the earlier steady rise
in post-addition RSS. Repeat the comparison with `--profile paged` to
measure smaller JSON reads under the same conditions.

In the three-cycle Debian 12 comparison at 100,000 routes per family,
paged reads reduced zebra's peak RSS from 917860 to 251772 KiB
(896.35 to 245.87 MiB, **72.6% lower**). Idle RSS after the last
withdrawal was 150920 KiB with paging versus 134540 KiB with full reads.
The reduction applies to the peak, not to all memory measurements.

#### BGP scale with smaller zebra reads

For `bgp-scale-lab.py` runs reaching 50,000 routes per family, every
stage, including full withdrawal, uses `longer-prefixes` queries. Each
IPv4 `/18` or IPv6 `/114` contains at most 16,384 test host routes. Replay
checks all 16 ranges per family, including empty ones, and the global BGP
RIB and FIB counts. The reads are sequential. Older single-dump evidence
is still supported. This bounds the size of each zebra response; the
collector retains zebra responses and reads the full Linux BGP table.
The measurements below used full VPP dumps until the bounded lookup trial.

Only in the isolated lab, IPv4 host routes start at `198.18.0.1` and
continue at `172.30.0.1` after `198.19.255.255`. The added private
addresses must remain isolated from production networks. IPv6 uses
`2001:db8:100::/110`. Keep the test peers in the disposable namespaces.

```bash
sudo systemd-run --scope -p MemoryMax=3400M timeout 600 \
  unshare -nm --propagation private -pf --kill-child --mount-proc \
  python3 -u scripts/bgp-scale-lab.py "$lab/dev" \
  --levels 100000 150000 200000 250000 --netlink-buffer 8m \
  --check-bgp-metrics --evidence-dir "$lab/p250" >"$lab/p250.log" 2>&1
sudo python3 scripts/bgp-scale-lab.py "$lab/dev" --replay \
  --require-sessions --check-bgp-metrics --evidence-dir "$lab/p250"
```

Both v1.5.2 amd64 release packages passed the staged trial and replay on
2026-12-20 JST (4 vCPUs, 8 GiB per isolated VM, default BGP timers).
The final collector waits for matching zebra summary counts before
reading ranges. Times include transmission, polling, table reads,
verification and compression. Each row is measured from that step's start.

| Per family | Debian 12 (s) | Debian 13 (s) |
|---|---:|---:|
| 0 → 100,000 | 16.041 | 13.579 |
| 100,000 → 150,000 | 22.426 | 17.912 |
| 150,000 → 200,000 | 31.267 | 22.511 |
| 200,000 → 250,000 | 38.555 | 30.677 |
| 250,000 → 0 | 9.041 | 6.590 |

Both sessions stayed established. All paths and BGP metrics matched.
Neither socket changed or recorded drops. Peak sampled receive memory
was 9,189,120 / 6,149,760 bytes on Debian 12 / 13 with 16 MiB effective;
sampling gaps reached 602 / 427 ms, so higher usage between samples is
possible. Zebra peak RSS was 410692 / 312224 KiB. Maximum connected CE
reply gaps were 795.486 / 849.022 ms with no sequence gaps. Debian 12
had one request outstanding per family at shutdown. This covers staged
growth to 500,000 total routes and a single full withdrawal.

#### 500,000-route bursts, reconnect and repeated withdrawals

On 2026-12-20 JST we repeated the isolated v1.5.2 amd64 test with
`--levels 250000` (one burst per family from zero). Use a fresh directory
for each profile. Keep `--netlink-buffer 8m --check-bgp-metrics` on capture,
`--check-bgp-metrics` on replay and the default BGP timers.

| Profile | Additional capture flags | Replay flags |
|---|---|---|
| Burst and full withdrawal | None | `--replay --require-sessions` |
| Terminate both peers, reconnect empty, reannounce, withdraw | `--reconnect` | `--replay --reconnect` |
| Three complete cycles on the original sessions | `--full-cycles 3` | `--replay --full-cycles 3` |

All six captures passed replay. Every checkpoint matched across zebra,
Linux, VPP and BGP metrics. Neither peer reset unexpectedly. We observed
no Netlink drops, socket replacements or missing reply sequence numbers.
Debian 13 had one outstanding request per family at the end of the
reconnect run. The continuous probes target connected CE addresses.

| Measurement | Debian 12 | Debian 13 |
|---|---:|---:|
| Burst: both bgpd counts reached target (s) | 2.368 | 2.559 |
| Burst: addition / withdrawal verified (s) | 46.366 / 9.989 | 35.419 / 7.300 |
| Reconnect: peer termination to empty tables verified (s) | 10.117 | 6.215 |
| Reconnect: reannouncement to full verification (s) | 48.136 | 35.813 |
| Three cycles: addition verification range (s) | 46.153–49.681 | 35.401–35.929 |
| Three cycles: withdrawal verification range (s) | 9.658–9.862 | 6.477–7.564 |
| Maximum CE gap: burst / reconnect / cycles (ms) | 954.089 / 955.615 / 932.040 | 831.013 / 911.263 / 886.755 |
| Peak sampled Netlink memory: burst / reconnect / cycles (% of 16 MiB) | 39.5 / 54.9 / 73.0 | 26.5 / 85.3 / 65.6 |

Verification includes table reads and compression. The largest gap in
each of the 12 ping traces overlapped `show ip6 fib` by 766–914 ms
(compare the two bounding `ping -D` timestamps with `dump: vpp`,
`family: 6` in the capture log). This correlation does not establish the
cause or the outage duration. Netlink sampling gaps reached 792 ms, so
the observed peaks cannot guarantee spare capacity.

After withdrawals 1 → 3 and ten seconds idle, routerd RSS fell from
112040 to 38300 KiB on Debian 12 and 112996 to 39804 KiB on Debian 13.
Debian 12 zebra rose 328928 → 334916 → 343592 KiB. Debian 13 VPP rose
763208 → 841044 → 841044 KiB. Three cycles cannot establish a leak or
long-term stability.

**Sizing estimate only.** For 1,000,000 IPv4 plus 250,000 IPv6 routes,
apply `before + 2.5 × (after − before)` to the summed VPP, routerd, zebra
and bgpd RSS before and after the first burst. This gives 3.20 GiB on
Debian 12 and 2.84 GiB on Debian 13. The model assumes equal per-route
costs and linear growth, ignores shared pages and excludes kernel routes,
other services, collector memory and transient peaks. Start with a
dedicated 16 GiB lab VM as a planning allowance. Before scaling, extend
the address pools, bound VPP table reads and verify VPP heap and Netlink
capacity. Neither that workload nor physical NICs have been tested.

#### Bounded VPP lookups

At stages with at least 50,000 routes per family, `bgp-scale-lab.py`
now queries up to 512 destinations per `vppctl` call. It rejects
less-specific matches and saves the forwarding chains for replay of
every next hop and MAC. In this single-VRF lab, prefix-length counts
before and after each family must equal the pre-advertisement counts
plus the expected host routes. Reads are sequential, not atomic.
Small stages and withdrawals still use complete dumps.

```bash
sudo systemd-run --scope -p MemoryMax=3400M timeout 450 \
  unshare -nm --propagation private -pf --kill-child --mount-proc \
  python3 -u scripts/fib-read-lab.py "$lab/dev" --count 250000 \
  --evidence-dir "$lab/fib" >"$lab/fib.log" 2>&1
```

On 2026-12-20 JST, with 250,000 routes per family held steady on
v1.5.2, we probed one learned destination per family every 50 ms.
Order: no read (5 s), `show ip6 fib`, bounded IPv6, then reverse.
The table gives maxima across both passes and probe families. Times
include CLI output and, for batches, extraction of forwarding chains.

| Read | Debian 12 max gap (ms) | Debian 13 max gap (ms) | Read time across VMs (s) |
|---|---:|---:|---:|
| None | 64.083 | 64.094 | — |
| Full IPv6 | 850.565 | 1000.714 | 3.571–3.823 |
| Bounded IPv6 | 92.945 | 85.445 | 9.213–10.281 |

The Debian 13 comparison **failed** the one-second target on its second
full dump. The script records each profile and fails if any probe fails.
An earlier unsorted dual-stack dump (`--profile pool`) exceeded 1.3 s
on both VMs. In a separate Debian 13 setup the effective 16 MiB Netlink
socket was replaced before measurement. We rejected that run and used
`--netlink-buffer 16m` (32 MiB effective, isolated socket only) for the
comparison above and all six trials below. Keep the previous burst
and replay flags, changing only the buffer argument on capture.

| Dual-stack bounded lookups, 500,000 total | Debian 12 | Debian 13 |
|---|---:|---:|
| Burst addition / withdrawal verified (s) | 56.278 / 9.193 | 44.622 / 6.616 |
| Max connected CE gap: burst / reconnect / three cycles (ms) | 100.812 / 124.755 / 108.633 | 201.143 / 116.766 / 118.518 |
| Highest sampled Netlink usage (bytes) | 10,885,120 | 19,724,160 |

All six replays passed route, session and metrics checks with no reply
sequence gaps, socket replacements or drops. Sampling gaps reached
682 ms; actual peaks may be higher. The earlier burst results used
a different buffer size. These changes affect the lab collector only.

#### Netlink capacity and VPP main heap at 500,000 routes

On 2026-12-20 JST we repeated the v1.5.2 burst and full withdrawal with
bounded lookups, default BGP timers and a fresh isolated VPP per run.
Use `--levels 250000 --check-bgp-metrics --vpp-diagnostics` with the
capture command above, a new evidence directory each time and
`--netlink-buffer` values `8m 16m 16m 8m 8m 16m` in order. Replay with
`--replay --require-sessions --check-bgp-metrics`. The request affects
only the existing lab socket. Linux doubles it to 16 or 32 MiB.

| Effective size | Debian 12 passed | Debian 13 passed | Largest CE reply gap, Debian 12 / 13 (ms) |
|---|---:|---:|---:|
| 16 MiB | 2/3 | 3/3 | 1001.876 / 160.120 |
| 32 MiB | 3/3 | 3/3 | 169.362 / 128.206 |

In the failed Debian 12 run, the original socket had 16,776,960 bytes
allocated out of 16,777,216 at the first observed loss (457 drops).
VPP logged a polling error, closed the socket and waited two seconds
before resynchronizing, consistent with the
[VPP 26.10 Linux CP error path](https://github.com/FDio/vpp/blob/69027bb09/src/plugins/linux-cp/lcp_nl.c#L574-L601).
We saw two replacements during addition and four during withdrawal,
with at least 27,074 drops across sockets. The last socket had zero
drops and only 425,984 bytes of capacity. The forced size does not
survive replacement. Final route agreement cannot establish lossless
delivery. This reproduces an overflow mechanism; the earlier Debian 13
replacement lacks equivalent evidence.

Use `16m` (32 MiB effective) for this lab. All six runs passed route,
session, metrics and traffic checks without drops or replacements.
The highest sampled allocation was 12,167,040 bytes in these six runs;
another 32 MiB trial above reached 19,724,160. Sampling gaps reached
640 ms here. This is a tested setting, not a minimum or a host tuning
recommendation.

`--vpp-diagnostics` saves `show memory` and `show logging` as
`{initial,250000,0}-{memory,logging}.txt` outside the timed checks.
Compare the `main heap` section across the three snapshots. At 32 MiB,
the 1 GiB heap used 229.81–230.07 MiB before advertisement, 389.26–402.65
MiB after installation and 344.34–357.44 MiB after withdrawal. These
are point samples, not peaks or total VM memory. Before increasing to
1,000,000 IPv4 plus 250,000 IPv6 routes, support unequal family counts
and larger IPv4 pools, and budget separately for transient allocations,
kernel routes and evidence collection on a dedicated VM.

#### v1.6.3 dual-stack BGP baseline

We tested the published amd64 DEBs on Debian 12.15 (FRR 8.4.4) and
13.8 (FRR 10.3), VPP `26.10.0-27~g69027bb09`, four vCPUs, 8 GiB RAM.
Each profile used fresh private network, PID and mount namespaces with
`MemoryMax=3400M`. Counts below are **per family**. Run once per profile
and OS with a new evidence directory and `--check-bgp-metrics`. Use
`--netlink-buffer 8m` (16 MiB effective), except `16m` (32 MiB effective)
for 250,000. This changes only the isolated socket.

| Profile | Capture arguments | Debian 12 (s) | Debian 13 (s) |
|---|---|---:|---:|
| Staged, last increment / withdrawal | `--levels 100 10000 50000 100000` | 19.980 / 4.211 | 16.034 / 3.147 |
| Burst / withdrawal | `--levels 100000` | 21.705 / 5.266 | 17.485 / 3.042 |
| Disconnect to empty / readvertise | `--levels 100000 --reconnect` | 4.917 / 21.167 | 2.968 / 18.489 |
| Three bursts, addition range | `--levels 100000 --full-cycles 3` | 21.693–23.702 | 18.149–18.708 |
| Large burst / withdrawal | `--levels 250000` | 56.284 / 9.625 | 44.349 / 6.554 |

These are `verified_ms` converted to seconds. The reconnect trial reopens
empty sessions before readvertising. Both peers reached 100,000 in
1.017 / 1.171 s in the single burst and 250,000 in 2.881 / 2.674 s in the
large burst. Neither the bgpd counts nor completion of the sequential audit
identifies when individual learned routes began forwarding.

All ten replays passed path, session, metrics and traffic checks. No
Netlink drops, socket changes or gaps between ICMP sequence numbers were
observed. One reply was outstanding at stop for both families in Debian 12
reconnect, IPv6 in Debian 12 large and IPv4 in Debian 13 large. Maximum
directly connected CE reply gaps were 122.433 / 118.324 ms. Maximum sampled
Netlink allocations were 10,090,240 / 9,263,040 bytes; sampling gaps reached
630.785 / 421.964 ms. Ten seconds after each full withdrawal, routerd RSS
was 108024 → 114600 → 122792 KiB and 109504 → 115852 → 122208 KiB.
The GC counter did not advance between scrapes; three cycles cannot establish a leak.

Save the original unbuffered capture output (`> "$lab/burst.log" 2>&1`).
For example, replay the burst against the unpacked package:

```bash
sudo python3 scripts/bgp-scale-lab.py "$lab/dev" --replay --require-sessions \
  --check-bgp-metrics --evidence-dir "$lab/burst" --timing-log "$lab/burst.log"
```

For reconnect replace `--require-sessions` with `--reconnect`; for repeated
bursts add `--full-cycles 3`. `collection_timings` follows stage order.
`retries` counts extra table reads across both families. `operation_ms` sums
elapsed times including retries, excluding gaps such as sleeps and initial
bgpd polling. During the large addition, zebra reads took 17.971 / 8.494 s,
VPP batched queries 17.697 / 16.437 s, Linux reads 1.318 / 1.008 s,
verification 10.622 / 9.942 s and compression 2.074 / 2.008 s.
For latency comparisons, probe learned destinations during UPDATE delivery
separately from the full audit. Continuous CE probes use connected addresses.

#### Observe forwarding during BGP announcements

Add `--probe-forwarding` to the capture and replay commands above. For example:

```bash
sudo systemd-run --scope -p MemoryMax=3400M timeout 540 \
  unshare -nm --propagation private -pf --kill-child --mount-proc \
  python3 -u scripts/bgp-scale-lab.py "$lab/dev" --levels 100000 \
  --netlink-buffer 8m --check-bgp-metrics --probe-forwarding \
  --evidence-dir "$lab/onset" > "$lab/onset.log" 2>&1
sudo python3 scripts/bgp-scale-lab.py "$lab/dev" --replay --require-sessions \
  --check-bgp-metrics --probe-forwarding --evidence-dir "$lab/onset" \
  --timing-log "$lab/onset.log"
```

For each addition, including readvertisement, the client starts 50 ms ICMP
probes 250 ms before the stage. Each family targets the first and last new
prefix in speaker order (even indices then odd; one probe for a single new
prefix). Replay checks the recorded `onset-v*.ping` files automatically.
The flag on replay also rejects captures that lack this measurement.

`forwarding_onset` lists zero-based stage indices and probes in IPv4 then
IPv6 order. `first_ms` and `third_consecutive_ms` run from stage start,
just before instructing the speakers, to the first reply and the third
reply in the first unbroken sequence of three. A pre-stage unanswered
request is required; any earlier reply invalidates the sample. Times include
UPDATE generation, polling granularity and return traffic. The probes run
alongside the audit and add load. They cannot establish when every route
was installed or the duration of an outage during peer disconnect.

#### Compare zebra selection, Linux and VPP on a single BGP burst

Use the forwarding example above with `--probe-paths` in place of
`--probe-forwarding` for capture and replay. Specify one `--levels` value
on capture. This mode includes the ICMP probes and requires a fresh
directory for each trial. It excludes reconnect, flap and repeated cycles.

Six independent workers query the last advertised host prefix in each
family, waiting 100 ms after each miss. They look for the selected BGP
route with the active next hop in zebra (without waiting for `installed`),
the matching Linux BGP route via `ip route get fibmatch`, and the VPP
forwarding chain with the expected interface and MAC rewrite. The full
audit starts after these checks and the preliminary bgpd count check.
This changes the scheduling of `verified_ms` compared with an unprobed run.

Replay reads `paths.json.gz` and recomputes `path_observations` from the
query results. Times are relative to stage start, before speaker dispatch.
`match_ms` ends at completion of the first matching command;
`last_miss_start_ms` starts the preceding unsuccessful lookup (null on
first-query success). Overlapping intervals cannot establish order.
The queries add load, and an ICMP reply may precede a matching CLI result.
These observations cover two representative prefixes.

`window_ms` covers stage start through completion of the parallel probes
and preliminary bgpd check. `cpu_percent` uses process user and system
ticks over that window (100% = one logical CPU); it excludes the collector.
`peak_netlink_bytes` is sampled VPP route socket receive memory within the
same window. Check `max_sample_gap_ms` for sampling gaps. The peak may be
higher between observations. The regular Netlink checks still cover the
entire run through withdrawal.

#### Compare VPP CPU placement and Linux-CP notification batches

In a disposable four-vCPU VM (allowed CPUs 0–3), use the forwarding
example with `--levels 250000 --netlink-buffer 16m` and replace
`--probe-forwarding` with `--probe-paths --path-profile shared` on capture
and replay. Use a new directory and log for each profile and repetition.
Replay verifies the profile against the original arguments, the VPP
startup file (`path-startup.conf`) and the reader, zebra and VPP main
thread affinity recorded after addition and withdrawal.

| `--path-profile` | VPP CPU | FRR and reader CPUs | `nl-batch-size` | `nl-batch-delay-ms` |
|---|---|---|---:|---:|
| `shared` | 3 | 0–3 | omitted | omitted |
| `pinned` | 3 | 0–2 | omitted | omitted |
| `2048-50` | 3 | 0–3 | 2048 | 50 |
| `2048-1` | 3 | 0–3 | 2048 | 1 |
| `256-1` | 3 | 0–3 | 256 | 1 |

CPU 3 is not reserved on the host. These profiles apply only to lab
processes. The [tested VPP revision](https://github.com/FDio/vpp/blob/69027bb0929940ae153b3267b9c5c195c0c5a543/src/plugins/linux-cp/lcp_nl.c#L550-L591)
defaults to 2,048 messages and 50 ms. The timeout applies while queued
notifications remain; another read can wake the process sooner. Socket
errors trigger a separate resynchronization. The lab's 32 MiB effective
buffer applies only to the original socket. Reject a socket change even
if the final tables agree. Always check connected CE traffic throughout
the run as well as learned-route response times.

#### Measure VPP main-thread contention on four vCPUs

For the same single burst, run `--probe-paths --path-profile auto` and
repeat with `cpu0`, `cpu1`, `cpu2` and `cpu3`. Use the same profile on
replay. `auto` lets VPP choose a CPU from 0–3 and records its choice.
The fixed profiles restrict the lab VPP to the named CPU at launch.
All five leave FRR and the reader on CPUs 0–3 and omit the Linux-CP batch
overrides. Rotate trial order and use fresh evidence for every run.
Use a disposable VM: namespaces still share CPU time with other services.

`path_observations.scheduler` reports:

- `vpp_cpu`: VPP main-thread affinity, checked at both observation endpoints
  and after addition and withdrawal.
- `before_vpp` and `during`: per-vCPU `/proc/stat` deltas over one second
  before launching VPP (`core-baseline.json`) and over the path observation
  window (`paths.json.gz`). `busy_pct` excludes idle, I/O wait and steal.
  `steal_pct` is hypervisor steal time as reported by the guest. These
  counters cover the entire VM, including other workloads.
- `run_ms`, `wait_ms` and `timeslices`: deltas from the VPP main thread's
  `/proc/PID/schedstat`. Compare runnable wait with `window_ms`. A zero
  wait counter can also mean missing kernel accounting. The aggregate
  process CPU percentage includes other VPP threads.

The observation window ends before the full table audit. A busy core
before launch and high runnable wait during the burst suggest contention.
The samples cannot identify which other task ran during a particular wait.

#### Measure management reads during BGP changes

Use a fresh directory for each run. The following command uses automatic
VPP placement and the lab-only 32 MiB effective receive buffer.

```bash
sudo systemd-run --scope -p MemoryMax=3400M timeout 750 \
  unshare -nm --propagation private -pf --kill-child --mount-proc \
  python3 -u scripts/bgp-scale-lab.py "$lab/dev" --levels 250000 \
  --netlink-buffer 16m --full-cycles 3 --probe-management \
  --evidence-dir "$lab/reads" >"$lab/reads.log" 2>&1
sudo python3 scripts/bgp-scale-lab.py "$lab/dev" --replay --full-cycles 3 \
  --require-sessions --probe-management --evidence-dir "$lab/reads" \
  --timing-log "$lab/reads.log"
```

`--probe-management` enables the usual BGP metrics checks. A separate
Python process keeps the clients independent of the table reader's
interpreter lock. Each client waits 250 ms after each request. CLI time
includes launching `arca show configuration`; NETCONF includes a fresh
SSH connection, hello, running `get-config` and close. Both check the lab
hostname. The HTTP client reads `/metrics` and checks both received-prefix
counts are in range during transitions. Stage checks still require fresh,
exact counts. The lab records timings and validated hostnames or counts
in `management.json`, without saving configuration responses.

Replay groups requests by start time in `management_ms`: `add` and
`withdraw` end when bgpd counts are observed, `audit` runs until full
verification ends, `idle` covers the ten-second post-withdrawal wait,
and `other` covers intervening work. Each client must start a request
during every addition, withdrawal and idle window. Use sufficiently large
bursts for these probes. A failed read, latency over five seconds or an
inter-request pause over two seconds fails the run.

Published v1.6.3, one run per OS and scale, three cycles each. Both
100,000 prefixes per family (`8m`) and 250,000 (`16m`) passed, with 6,762
successful management reads in total. Below are median milliseconds for
250,000 per family, pooled by phase across three cycles.

| Debian | Client | Add | Withdraw | Audit | Idle |
|---|---|---:|---:|---:|---:|
| 12 | CLI | 36.129 | 40.320 | 13.230 | 10.883 |
| 12 | NETCONF | 109.500 | 110.074 | 98.368 | 97.066 |
| 12 | Metrics | 1.035 | 0.933 | 1.007 | 1.009 |
| 13 | CLI | 21.032 | 20.708 | 13.176 | 9.748 |
| 13 | NETCONF | 107.106 | 100.614 | 98.920 | 94.531 |
| 13 | Metrics | 1.003 | 1.054 | 1.153 | 1.008 |

These are local read latencies under concurrent probing. They do not
measure remote network delay, persistent sessions, writes or commit time.

#### Check commits and rollback during a BGP burst

Run from the repository with `bgp_commit.py` and `backup-sqlite.py` beside
the lab script. Use a fresh directory and only the isolated lab database.

```bash
sudo systemd-run --scope -p MemoryMax=3400M timeout 500 \
  unshare -nm --propagation private -pf --kill-child --mount-proc \
  python3 -u scripts/bgp-scale-lab.py "$lab/dev" --levels 250000 \
  --netlink-buffer 16m --probe-commits --evidence-dir "$lab/commits" \
  >"$lab/commits.log" 2>&1
sudo python3 scripts/bgp-scale-lab.py "$lab/dev" --replay --probe-commits \
  --evidence-dir "$lab/commits" --timing-log "$lab/commits.log"
```

`--probe-commits` requires one burst and checks the original sessions and
BGP metrics. When both peers have received some but not all prefixes, the
lab changes the hostname with `commit confirmed 1`. After full receipt it
probes the last learned address in each family through expiry, another
hostname commit and `rollback 1`. It then verifies all paths and withdraws
the routes. The stage includes the timeout and the receipt check waits for
the CLI, so these timings cannot be used as convergence measurements.

`commits.json` records five checkpoints. The live test checks schema 3 and
the current and pending references in a read-only transaction. Replay checks
the CLI and stored configuration hashes, revision sequence, deadline and GC
counters. With a limit of two, retained counts were 2 → 3 → 2 → 2 → 2 and
cumulative deletions were 0 → 0 → 2 → 3 → 4. Both rollbacks restored the
original configuration. This small workload does not test vacuum reclamation.

Published v1.6.3, automatic placement, one trial per OS. Times include CLI
startup. The last column measures detection after the stored deadline with
500 ms polling.

| Debian | Confirmed commit (ms) | Commit (ms) | Rollback (ms) | Detection (s) |
|---|---:|---:|---:|---:|
| 12 | 2395.858 | 309.796 | 315.105 | 0.629 |
| 13 | 2377.027 | 230.841 | 230.709 | 0.604 |

Connected probes covered the burst and withdrawal. Learned probes began
after initial reachability, so they exclude the initial confirmed change.
Neither stream had an internal sequence gap. One learned IPv4 request on
Debian 12 and one connected IPv6 request on Debian 13 were outstanding at stop.

#### Restart a component with 500,000 learned routes

Use the same disposable guest and extracted package as above. Choose
`routerd`, `vpp` or `frr` and a new directory for each run. Keep the
scripts together. The lab uses automatic CPU placement and requests a
16 MiB receive buffer on the test VPP socket (32 MiB effective).

```bash
kind=routerd
sudo systemd-run --scope -p MemoryMax=3400M timeout 600 \
  unshare -nm --propagation private -pf --kill-child --mount-proc \
  python3 -u scripts/bgp-recovery-lab.py "$lab/dev" "$kind" \
  --evidence-dir "$lab/$kind" >"$lab/$kind.log" 2>&1
sudo python3 scripts/bgp-recovery-lab.py "$lab/dev" "$kind" \
  --replay --evidence-dir "$lab/$kind"
```

The harness relaunches private processes. This does not exercise systemd
restart policy. It checks 250,000 routes per family before and after the
restart, then checks complete withdrawal. Replay verifies process changes,
SQLite checkpoints, sessions, metrics, zebra, Linux and VPP paths, and
Netlink socket identity and drops at checkpoints.

- `routerd`: send SIGKILL while a one-minute hostname change awaits
  confirmation. Require the same pending history and deadline, automatic
  rollback and retention of two revisions. The original sessions must stay
  up. The audit starts after rollback.
- `vpp`: send SIGKILL, recreate the lab AF_PACKET links and synthetic CE
  neighbours, and verify routerd logged configuration restoration for the
  new PID. Both BGP peers reconnected in the recorded trials.
- `frr`: terminate the FRR daemons in reverse order, start them and load
  the generated `/etc/frr/frr.conf` with `vtysh -f`. The test speakers
  reconnect and advertise the full tables. FRR and VPP trials include a
  two-second pause before checking the speakers and reconnecting.

Published v1.6.3, one completed trial per cell below. The first three
measurements are **maximum reply gaps** in seconds at 50 ms probe spacing.
CE is the worse directly connected target; learned targets are the last
advertised addresses. The last column is elapsed time from fault injection
through full verification, including any expiry wait and table collection.

| Debian | Restart | CE | Learned IPv4 | Learned IPv6 | Audit complete |
|---|---|---:|---:|---:|---:|
| 12 | routerd | 0.091 | 0.091 | 0.085 | 108.071 |
| 13 | routerd | 0.079 | 0.079 | 0.077 | 94.841 |
| 12 | VPP | 2.312 | 10.728 | 11.713 | 62.484 |
| 13 | VPP | 1.412 | 11.660 | 11.660 | 49.372 |
| 12 | FRR | 0.173 | 9.779 | 5.357 | 60.306 |
| 13 | FRR | 0.171 | 10.736 | 6.683 | 47.484 |

There were no internal sequence gaps for routerd or for connected traffic
during FRR restart. Up to one outstanding echo per stream at shutdown is
reported separately. The learned gaps include speaker behaviour and do
not establish a convergence bound for real peers.

#### Separate BGP reconnect time from forwarding recovery

Use the restart commands above with `kind=frr` or `kind=vpp`. Append
`--resume-delay-ms 0` to both invocations (before the capture redirection).
Repeat in a new directory with `--resume-delay-ms 2000` for the control.
Omitting the option preserves the earlier procedure. The delay starts
after peer configuration is visible. Zero skips the artificial pause;
disconnect detection, FRR cleanup, OPEN retries and re-advertisement still
take time. Failed OPEN diagnostics include Linux, zebra and peer state.

`resume` reports milliseconds since fault injection. `sessions_ms` ends
when both speakers complete the handshake. `received_ms` requires both
bgpd counts. Each last prefix is polled in zebra, Linux and VPP. The extra
`v*_vpp_confirm_ms` query starts after a Linux match. `third_ms` is the
third consecutive echo reply after re-advertisement begins. An old path
can still answer before disappearing. `stable_third_ms` also requires
the three replies to follow the last observed sequence gap. It covers
only the recorded interval.

FRR restart, published v1.6.3, 250k per family. Median seconds across
three runs per row, taking the slower family per run for each column.
All 12 runs passed the route and withdrawal checks.

| Debian | Pause (s) | Sessions | Received | Zebra | Linux | VPP confirmation | Third reply after last gap |
|---|---:|---:|---:|---:|---:|---:|---:|
| 12 | 0 | 7.276 | 9.969 | 14.638 | 14.678 | 14.793 | 14.846 |
| 12 | 2 | 7.721 | 10.187 | 14.572 | 14.517 | 14.882 | 14.913 |
| 13 | 0 | 4.662 | 7.550 | 11.492 | 11.489 | 13.637 | 13.717 |
| 13 | 2 | 5.304 | 8.167 | 12.222 | 12.240 | 14.296 | 14.430 |

Each immediate trial needed two OPEN retries; controls needed none.
In all 12 IPv6 traces the first three replies preceded a later loss.
The two third-reply timestamps differed by 5.914–9.296 seconds.

**VPP restart remains unreliable.** In the first two paired trials per
delay, Debian 12 failed IPv4 OPEN in all four; Debian 13 completed three
of four. On Debian 12, Linux could reach `10.42.2.2` via `ge0-0-1` while
zebra lacked `10.42.2.0/24` and bgpd reported `Waiting for NHT`.

For a separate VPP trial with zero delay, add `--zebra-buffer default`
to capture and replay. It compares both zebra Netlink sockets before
the fault and after peer cleanup. A new drop fails replay even if routes
recover. `16m`, `64m` and `256m` request a larger **lab-only** receive
buffer on the route socket. With the default effective 8 MiB, two runs
per OS recorded 191,758–216,323 dropped notifications. At 512 MiB
effective, both counters stayed flat in one run per OS, yet Debian 12
still failed OPEN. Drops alone do not explain the failure.

Alternatively `--restart-frr-after-vpp` restarts the private FRR daemons
after VPP replay. Three of three trials completed on Debian 13 and one
of three on Debian 12: zebra exited with status 255 before the harness
could stop it in the other two. Neither workaround is recommended for
production. The separate `frr-ha-lab.py` GR test retained a stale IPv4
route on the surviving peer during a bgpd restart on both OSes. It
does not prove local forwarding survives a VPP or full FRR restart.
The scale speakers do not negotiate Graceful Restart.

#### Diagnose zebra after VPP loss

In the disposable guest, use a new directory for every run. Keep
`bgp_zebra.py` alongside the recovery script. The harness kills its own
VPP child. It never restarts FRR in this comparison.

```bash
args=(vpp --resume-delay-ms 0 --zebra-buffer 256m --trace-zebra --wait-links
      --evidence-dir "$lab/links")
sudo systemd-run --scope -p MemoryMax=3400M timeout 500 \
  unshare -nm --propagation private -pf --kill-child --mount-proc \
  python3 -u scripts/bgp-recovery-lab.py "$lab/dev" "${args[@]}" \
  >"$lab/links.log" 2>&1
sudo python3 scripts/bgp-recovery-lab.py "$lab/dev" "${args[@]}" --replay
# Diagnostic summary also works after a failure if tracing had started.
sudo python3 scripts/bgp_zebra.py "$lab/links"
```

`--trace-zebra` records `zebra.log` and `links.jsonl` from before the
fault through peer reconnection. Each sample reads Netlink queue sizes
and drop counters, Linux addresses, zebra interfaces and connected
routes in sequence. These are separate observations, spaced by a
100 ms pause between samples. Queue peaks and drops before an exit can
be underestimated. The diagnostic summary alone cannot certify recovery.

`--wait-links` allows up to 20 seconds for zebra to forget both old
interface indices before starting VPP. Named pseudo-interfaces can
remain. After replay, it allows another 20 seconds for two consecutive
samples with matching new indices, addresses and active, installed
connected paths on both links and both families before opening BGP.
A timeout fails the trial. Omit `--wait-links` on both commands for the
immediate control. No addresses are removed to force a refresh.

Published v1.6.3, 250k routes per family, automatic placement. Linux
doubles the requested zebra route socket buffer. With `128m` (256 MiB
effective), immediate replay passed 0/3 on Debian 12 and 2/3 on Debian 13.
On Debian 12, the new Linux and zebra indices agreed but zebra had no
connected prefixes and bgpd reported `Waiting for NHT`, even without
observed drops. The Debian 13 failure lacked a connected IPv6 prefix
at the last monitored sample. With both waits, 4/5 and 5/5 passed.
The remaining Debian 12 run dropped 18,691 notifications and retained
an old index for the entire wait.

With `256m` (512 MiB effective) and both waits, all ten runs passed
through full withdrawal. Medians in seconds, five runs per OS:

| Debian | Old indices gone | Both links verified | BGP sessions | Worst connected reply gap | Learned third reply after last gap |
|---|---:|---:|---:|---:|---:|
| 12 | 5.251 | 7.919 | 8.150 | 5.952 | 16.141 |
| 13 | 0.826 | 3.678 | 4.099 | 1.640 | 17.479 |

Times start at fault injection except for the reply gap, which is an
interval. The two traffic columns use the slower family per run.
These are lab comparisons. Delaying VPP also delays directly connected
traffic, and the larger socket can consume more memory under load.
Keep production defaults.

Separately, on Debian 13 with the default 8 MiB socket, zebra logged
`netlink-listen (NS 0) recvmsg overrun: No buffer space available` and
exited with status 255. [FRR 10.3 calls exit(-1) on this error](https://github.com/FRRouting/frr/blob/frr-10.3/zebra/kernel_netlink.c#L937-L943).
The earlier Debian 12 exit had no matching log; its cause remains
unconfirmed. Missing connected routes also occurred without an exit.

#### Compare zebra receive capacity without restarting FRR

Repeat the `--wait-links` example with each request below. Keep
`--trace-zebra --resume-delay-ms 0` and the same options on replay.
The first five rows change only the private route socket before the
fault. The last row adds `--zebra-startup`, passing `-s 167772160` to
zebra at launch. FRR applies this to multiple sockets. Replay checks
the arguments and both measured capacities before and after VPP loss.
The links socket stayed at 8 MiB in the first five rows and reached
320 MiB in the last. Capacity is a limit, not resident memory.

`74887bd`, 500k routes, automatic placement, VPP effective 32 MiB.
Each cell gives Debian 12 / 13, three trials per OS and row. Peak is
the highest sampled zebra route queue across trials. Recovery is the
median time from VPP loss to stable replies on both learned destinations.

| Request | Effective MiB | Peak MiB | Recovery (s) |
|---|---:|---:|---:|
| `128m` | 256 | 170.7 / 178.2 | 14.965 / 17.724 |
| `160m` | 320 | 192.2 / 214.0 | 15.384 / 18.535 |
| `192m` | 384 | 171.0 / 179.7 | 15.286 / 19.583 |
| `224m` | 448 | 233.8 / 176.8 | 16.618 / 19.644 |
| `256m` | 512 | 155.4 / 206.4 | 15.755 / 18.604 |
| `160m --zebra-startup` | 320 | 146.2 / 180.8 | 14.920 / 17.074 |

All 36 trials reconnected both peers without OPEN retries, verified the
full tables and withdrew all routes. The startup comparison's median
worst connected reply gap was 5.292 / 1.456 s. `peak_sampled_route_pct`
uses the effective capacity. `max_sample_gap_ms` reached 1,117 ms across
the runs; bursts between observations can be larger. The earlier loss
at 256 MiB rules out treating the smallest passing size as a safe minimum.
These trials retain the lab link waits and do not change service defaults.

Separately, `LAB_RECOVERY=1` in disposable systemd guests verified the
published 1.6.3 → 1.7.0~dev (`74887bd`) upgrade and downgrade. Both kept
Schema 3 and received 1,500/1,500 probes during the upgrade window.
After reinstalling the candidate, VPP loss involved a routerd restart
on both guests. Recovery checks took 4.37 / 5.90 s for VPP and 2.19 /
2.16 s for FRR. Confirmed commit rolled back after 61.19 / 60.82 s.
This guest test uses connected routes only; systemd recovery with
500k learned routes remains unverified.

#### Measure what monitoring sees during recovery

Use the timed restart examples above with the candidate build and add
`--observe-recovery current` to capture and replay. Keep `bgp_detection.py`
beside the lab script. For comparison use `--observe-recovery baseline`
with a build predating the zebra metrics. Both builds must support
`--route-watch`. The mode selects the expected metrics, not a binary.
Record the binaries and use a fresh directory per trial.

After the first full audit the harness holds 500,000 routes for at least
15 seconds before the fault. It fetches `/metrics`, records routerd CPU
and RSS from procfs, then waits 500 ms (or `--scrape-ms 2500`) between requests through the
post-restart audit. `detection.jsonl` retains failed requests. Times in
`signals_ms` end at the first completed scrape showing a change after
fault injection. They include polling and scrape latency. Route checks
are counted once per destination and check timestamp. The two watched
peers are directly connected; neither measures learned-route reachability.
CPU is a percentage of one core. Compare the quiet interval separately
from the first 20 seconds of recovery. RSS is the sampled process peak.

For a separate positive control, add `--test-watch-route` in current mode.
After the initial audit, this adds a VPP-only route for `10.42.2.99/32`
in the private namespace. Replay requires `ok → pending → mismatch → ok`,
both VPP pairs differing, and both real peer controls remaining `ok`.
The harness removes the test route before measuring restart behavior.
`test_route` reports milliseconds from addition to each detection and
from removal to recovery. Use `sudo python3 scripts/bgp_detection.py
"$lab/links"` for a diagnostic summary after an aborted restart.
Only full replay verifies route restoration and withdrawal.

**500k-route comparison.** Source builds `adeac12` → `5c380b1`, automatic
CPU placement. Medians of three successful trials per cell. VPP trials
used both link waits and the lab-only 512 MiB effective zebra buffer.
The traffic column uses the later third reply after the final observed
gap across both learned destinations. One additional Debian 12 FRR trial
on the newer build failed socket identification at withdrawal.

| Debian | Restart | Quiet CPU % | Recovery CPU % | Peak RSS MiB | Learned traffic (s) |
|---|---|---:|---:|---:|---:|
| 12 | FRR | 1.27 → 1.09 | 1.28 → 1.13 | 137.91 → 143.83 | 14.520 → 13.809 |
| 12 | VPP | 1.17 → 1.17 | 1.25 → 1.26 | 139.91 → 146.15 | 14.936 → 15.304 |
| 13 | FRR | 1.15 → 1.15 | 1.28 → 1.23 | 136.00 → 142.48 | 12.764 → 12.553 |
| 13 | VPP | 1.06 → 1.35 | 1.26 → 1.36 | 142.28 → 150.47 | 17.084 → 19.510 |

In the 13 newer-build attempts including the withdrawal failure, all
110 pre-fault destination checks were `ok`. All six VPP exits appeared
within 0.390–0.472 s. Zebra identity changes appeared in all seven FRR
trials after 3.097–6.563 s from the start of FRR shutdown. The process
visibility gauge caught only one absence. On Debian 13 the five-second
route checks missed the brief VPP outage on both peers in two of three
runs. During zebra absence the comparison may expose an adjacency host
route because VPP normalization requires a matching zebra/Linux prefix.
Use the counters and comparison state together.

In four separate injection trials the VPP-only difference was confirmed
in 5.021–9.526 s and cleared in 5.015–5.018 s. In four immediate VPP
restarts with the default buffer, the candidate drop increments matched
the lab socket counts (188,137–229,707) in 0.895–1.515 s. All four
failed strict replay: Debian 12 failed IPv4 reconnect twice and Debian
13 lost notifications twice. These small samples cannot establish
socket ownership or explain the slower Debian 13 IPv4 recovery between
Linux and VPP. Recheck that delay before deployment.

#### Separate scrape overhead from VPP recovery time

Repeat the VPP procedure with both link waits, `--zebra-buffer 256m`
(lab only), zero resume delay and automatic CPU placement. Pass the
same mode and scrape pause to capture and replay. `resume.profile`
includes the interval between observing the last prefix in Linux and
confirming it in VPP. It includes query latency. `detection.resources`
reports the first-to-last anonymous RSS change, peak file RSS and the
last completed GC's live heap. With zero GC cycles during observation
the heap figure predates the window.

Debian 13, 500k routes, four trials per condition with order rotated.
`baseline` uses `adeac12`; `current` uses `2dcb3f2`. `pairs` uses a
lab build of `2dcb3f2` omitting only `go monitor.watchZebra(monitorCtx)`
from `management_plane.go`, retaining pair comparisons. The option
verifies the expected metrics; it does not disable a running monitor.

| Build | Pause (ms) | Median IPv4 Linux to VPP (s) | Median learned traffic (s) | Median peak RSS (MiB) |
|---|---:|---:|---:|---:|
| baseline | 500 | 4.043 | 17.488 | 141.42 |
| pairs | 500 | 3.139 | 17.146 | 146.28 |
| current | 500 | 3.983 | 17.514 | 146.89 |
| current | 2500 | 5.594 | 17.678 | 130.43 |

The earlier 2.43 s slowdown did not repeat consistently. IPv4 confirmation
varied from 0.002 to 7.128 s after Linux. No single cause was established.
Less frequent scraping lowered RSS. No GC completed in these Debian 13
windows, so these measurements cannot establish retained heap growth.

In a separate comparison at 500 ms, reserving 24 KiB for the metrics
response and writing the string directly reduced allocation from
144,953 to 31,545 bytes per request (Debian 13, median of three
`go test -run '^$' -bench BenchmarkRouteWatchScrape -benchmem ./cmd/arca-routerd`
runs with a reused recorder). Four interleaved trials per build and OS:

| Debian | Peak RSS median, before → after (MiB) | Learned traffic median, before → after (s) |
|---|---:|---:|
| 12 | 147.05 → 131.72 | 14.896 → 14.703 |
| 13 | 144.07 → 130.39 | 16.582 → 15.690 |

All 32 trials passed full replay and all 4,010 recorded scrapes succeeded.
The VPP exit counter advanced in all 32. Four traces had no observed
`unavailable` destination. The example `ArcaRouterVPPProcessExit` and
`ArcaRouterZebraProcessChange` rules warn on counter increases over five
minutes, including planned restarts. They require samples on both sides
of the event and do not establish current forwarding health.

#### Repeat VPP loss while retaining the same routerd

Use the disposable guest and extracted binaries from the restart example.
`bgp-soak-lab.py` keeps the same routerd and SQLite database. After each
full dual-stack audit it holds 250,000 routes per family and samples
routerd and BGP every five seconds. Each round kills only the private VPP,
signals the private FRR daemons without waiting between signals, waits
for them to exit, starts VPP, waits for configuration replay and starts
fresh FRR daemons. The lab then reconnects the synthetic speakers and
advertises the routes again. It withdraws all routes after the last hold.
This interrupts every private BGP session. Do not use this sequence as a
service restart policy.

```bash
args=("$lab/dev" --evidence-dir "$lab/soak" --rounds 5 --hold-seconds 300
      --vpp-buffer default)
sudo systemd-run --scope -p MemoryMax=3400M timeout 5000 \
  unshare -nm --propagation private -pf --kill-child --mount-proc \
  python3 -u scripts/bgp-soak-lab.py "${args[@]}" >"$lab/soak.log" 2>&1
sudo python3 scripts/bgp-soak-lab.py "${args[@]}" --replay
```

Use a new directory for each run. `default` leaves both sockets untouched.
On these guests `net.core.rmem_max=212992` limited the direct VPP launch
to 425,984 bytes effective. The DEB pre-start hook normally raises this
ceiling to at least 8 MiB. `--vpp-buffer 8m` requests 16 MiB effective
on each private VPP launch for comparison. It does not execute the hook
or change global sysctls. A socket reopened by VPP can lose this setting.
Zebra keeps its original receive capacity throughout.

The replay checks PID transitions, configuration replay, dual-stack route
tables, per-session counters, traffic, Schema 3 history and withdrawal.
It reports each hold's median RSS and goroutines, FD range and median
live heap only from samples with a new GC in that hold. A null heap
means no such sample. Ping covers the restart and table audit; BGP
metrics cover the hold. A completed audit with nonempty `issues` exits
nonzero. An early zebra exit 255 is recorded as a failure even if a fresh
process recovers all routes. Drop totals from the fast VPP trace sum
per-inode maxima above baseline and are lower bounds. The one-second
monitor can miss all drops on quickly replaced sockets. Check
`arca_router_vpp_netlink_replacements_total` alongside the drop counter.

Results with `ec0ddaa` binaries, automatic CPU placement and 8 MiB
effective zebra sockets. Each row is one independent run. Recovery is
the median time from VPP loss to the slower family's third consecutive
reply after re-advertisement and the last observed loss. VPP drops and
socket changes cover table updates including initial load and withdrawal.

| Debian | VPP effective | Faults × hold seconds (plus initial hold) | Recovery (s) | Minimum VPP drops / changes | Zebra exit 255 |
|---|---:|---:|---:|---:|---:|
| 12 | 416 KiB | 3 × 60 | 25.392 | 15,829 / 22 | 0 |
| 13 | 416 KiB | 3 × 60 | 22.357 | 6,938 / 15 | 0 |
| 12 | 416 KiB | 5 × 300 | 25.097 | 64,055 / 33 | 2 |
| 13 | 416 KiB | 5 × 300 | 21.333 | 24,531 / 22 | 1 |
| 12 | 16 MiB | 3 × 60 | 9.775 | 0 / 0 | 1 |
| 13 | 16 MiB | 3 × 60 | 12.130 | 0 / 0 | 0 |

All 22 faults recovered with a fresh FRR and all six withdrawals passed.
All six runs failed strict checks: each recorded zebra candidate drops.
All four early exits logged `recvmsg overrun: No buffer space available`.
The 16 MiB comparison did not prevent zebra failure. Across six five-minute
holds per OS (about 37 minutes including audits), median live heap ranged
from 2.57 to 2.65 MiB, median goroutines stayed at 49 and FD counts were
22–24. Median RSS rose from 40.3 to 61.9 MiB on Debian 12 and 41.7 to
65.2 MiB on Debian 13, leveling off in the last three holds. Replay
recorded 13 and 11 failed attempts respectively before eventual success.

**Two-hour follow-up (`74887bd`).** Use `--rounds 3 --hold-seconds 1800
--vpp-buffer 8m` and increase the outer timeout to 8,500 seconds. The
four holds total two hours per OS. This test restarts private FRR with
its default 8 MiB zebra socket and uses 16 MiB effective VPP capacity.
It does not test the larger zebra startup sizes above.

| Debian | Hold RSS medians (MiB), in order | Fresh live heap medians (MiB) | Median learned recovery (s) | Zebra candidate drops |
|---|---|---|---:|---:|
| 12 | 37.67 → 62.85 → 63.17 → 63.55 | 2.596–2.617 | 10.192 | 417,378 |
| 13 | 40.06 → 59.72 → 59.90 → 60.27 | 2.588–2.609 | 13.277 | 632,467 |

All 1,444 samples per OS showed 250k routes per family. Median goroutine
count was 48 in every hold and FD counts ranged from 19 to 24. RSS
increased by less than 1 MiB between the first and last post-fault
holds on each OS; slower growth remains possible. All six recoveries
and both withdrawals passed full route checks. Neither run passed strict
recovery checks. Candidate counters increased between holds only. On
Debian 12 the first fault logged a zebra receive overrun and exit 255
without a sampled drop increase. Neither fast VPP trace showed loss or
socket replacement during table updates.

**Proposed v1.7.0 recovery sign-off.** Require repeated full recovery
and withdrawal on both Debian releases under packaged limits, no unexpected
daemon exits, no notification loss or unexplained socket replacement,
unchanged running configuration and history, and stable resources over
successive GC windows. Also verify systemd supervision in a disposable
installed guest. The eight-second normal advertisement target is separate
from fault recovery. A short soak cannot exclude slow leaks.

#### Observe the old zebra socket during shutdown

Repeat the four 30-minute holds with `--zebra-buffer 160m` on capture
and replay. In `bgp-soak-lab.py` this passes `-s 167772160` to every
private zebra launch. Replay checks the arguments and effective 320 MiB
route receive limit in each stage. Omitting the flag retains the daemon
default. Neither choice changes the host's FRR configuration.

New captures follow the original route socket by inode in
`/proc/net/netlink`, starting just before the fault and pausing 5 ms
between reads until the socket disappears or restart completes. No
duplicate descriptor is held. `events[].retiring_zebra` reports the
sample count, maximum sample gap, peak receive allocation and observed
drop increase. Loss makes the strict check fail. A socket can disappear
between reads, so also inspect daemon exit codes and overrun logs. Older
captures do not contain this trace.

#### Exercise installed services with 500k learned routes

In a disposable offline upgrade guest, include `ethtool` in the dependency
packages and set `LAB_RECOVERY=1` and `LAB_BGP_RECOVERY_DIR` to a new
output directory on the host. Leave `LAB_SCALE_DIR` unset. The wrapper
uses 3,584 MiB and a 30-minute timeout. After the connected-route recovery
sequence, it configures two synthetic eBGP peers, audits 250k routes per
family, kills the VPP main process through systemd and waits for service
recovery. The guest recreates the fake PCI links and synthetic neighbors.
It then reconnects the peers, checks the tables again and withdraws all
routes. This test does not force FRR to restart. The time to both ping
checks includes sequential probes and setup. Compare it only within
this guest procedure.

The guest streams `recovery.tar` to the output directory, including
`capture.log` and `units.log` on failure. Extract into a fresh directory
as an unprivileged user and run `python3 scripts/package-bgp-recovery.py
--replay DIRECTORY`. Check the upgrade console separately. Replay verifies
the full zebra, Linux and VPP paths, BGP metrics, session transitions,
learned traffic and withdrawal. Socket checks at audit boundaries can
miss transient losses. Inspect the unit logs even if routes return.

**Results (`318a2b2`, VPP 26.10).** The private two-hour soak with
`--rounds 3 --hold-seconds 1800 --vpp-buffer 8m --zebra-buffer 160m`
passed strict replay on both OSes. All 2,888 hold samples showed 250k
routes per family. Across six faults the retiring sockets peaked at
277.2 / 206.7 MiB (Debian 12 / 13); maximum sampling gaps were 24.0 /
12.2 ms. No drops were observed. Median learned recovery was 11.904 /
13.915 s. Median RSS rose from 42.75 / 42.28 MiB to 70.30 / 65.67 MiB
after the first fault and ended at 70.45 / 66.13 MiB. Fresh live heap
medians were 2.60–2.62 MiB, median goroutines 48 and FDs 19–24.
Configuration replay recorded 8 / 6 failed attempts before eventual
success. This procedure deliberately restarts private FRR.

The installed guest uses Debian's `zebra_options` (`-s 90000000`,
180,000,000 bytes effective). `LAB_BGP_ZEBRA_BUFFER=160m` changes only
the guest's zebra request. `LAB_BGP_WAIT_LINKS=1` adds a temporary VPP
`ExecStartPre` check for removal of the old indices, then requires two
consistent dual-stack observations before reconnecting. `LAB_BGP_CPUS=4`
changes the guest from two to four vCPUs without pinning.
`LAB_BGP_RMEM_MAX=16777216` raises the guest ceiling for the 32 MiB VPP
comparison. These are experimental settings, not deployment instructions.

One final trial per cell; seconds until both learned ping checks passed.
**V** means VPP polling errors and socket replacement during initial
load, **Z** means zebra drops. Both fail strict replay even if all routes
return. All nine completed audits verified full withdrawal.

| vCPUs | Zebra | Link waits | VPP MiB | Debian 12 | Debian 13 |
|---:|---|---|---:|---|---|
| 2 | packaged | off | 16 | OPEN failed, V + Z | 27.128 Z |
| 2 | 320 MiB | off | 16 | 30.325 V | 26.705 pass |
| 2 | 320 MiB | on | 16 | 33.627 V | 28.932 pass |
| 4 | 320 MiB | on | 16 | 19.511 V | 20.695 V |
| 4 | 320 MiB | on | 32 | 19.391 V | 20.674 pass |

The packaged sockets lost 88,544 / 49,482 notifications. Debian 12
reported `Waiting for NHT`. A separate preliminary Debian 12 run at
320 MiB without waits also failed OPEN with no observed zebra drops
and missing connected routes. The nine completed runs replaced VPP
and routerd while zebra and bgpd retained their PIDs. Only three of
ten final trials passed strict checks. Recovery sign-off remains open.

#### Trace VPP queues and forwarding during route changes

With `LAB_BGP_RECOVERY_DIR` set, add `LAB_BGP_PACE_MS=0` for a single
burst or `500` / `1000` for 25 steps of 10,000 routes per family. Both
speakers must acknowledge each step before the pause starts. Withdrawal
uses descending targets. Leaving the variable unset disables tracing.
`sender_ms` measures speaker completion; `received_ms` includes polling
bgpd for both counts. Neither measures sustained VPP throughput.

Replay reads `queue.json.gz` and the timestamped `*.trace` files in each
stage. The watcher requests 1 ms intervals; use `max_sample_gap_ms` to
judge blind spots. `minimum_drops` sums observed increases by inode.
Times of first detected drops and replacements are relative to the first
send. Probes run every 100 ms during each audit, including table dumps,
on both connected paths and, during advertisements, the first and last
learned destinations per family. They stop between audits. `third_ms`
marks the first three consecutive replies. Missing sequence numbers
through the last reply (for learned routes, starting at first reply)
fail strict replay. A final outstanding request is allowed at shutdown.
`max_gap_ms` includes scheduling delays; compare it with `max_rtt_ms`.
The separate fault-to-reply timer still includes sequential ping checks.

In ten pacing trials (4 vCPUs, 16 MiB VPP, 320 MiB zebra, both link
waits), connected probes covered IPv4 and learned probes covered both
families. Times below are seconds. The last column starts at VPP loss.

| Pause | Initial socket changes / trials | Both BGP counts | Both tail destinations, third reply | Recovery |
|---|---:|---:|---:|---:|
| None | 4/4 | 2.848–4.220 | 10.193–40.432 | 20.409–22.435 |
| 500 ms | 2/2 | 16.691–22.184 | 31.040–42.492 | Debian 12 peer disconnect timeout; Debian 13 26.216 |
| 1000 ms | 1/4 | 25.568–34.427 | 26.198–46.094 | 35.910–41.195 |

All seven exchanges followed a queue reading of 16,776,960 bytes and
at least 2,509–20,263 dropped notifications per affected run. The same
VPP PID acquired a new socket 2.001–2.291 s after the last old sample,
consistent with [Linux-CP's error path and default 2 s wait](https://github.com/FDio/vpp/blob/69027bb09/src/plugins/linux-cp/lcp_nl.c#L577-L620).
Nine runs verified recovery and withdrawal without another observed
exchange; three passed strict replay. The longest connected reply gap
(6.577 s, peak RTT 6.072 s) occurred without an exchange. Other gaps
overlapped table dumps. No internal sequence gaps were seen. Sampling
itself paused for up to 8.980 s. Pacing alone cannot ensure recovery.

Eight more unpaced runs added the IPv6 connected probe. Each cell shows
recovery seconds and VPP socket exchanges (initial / replay / withdrawal).

| vCPUs | VPP MiB | Debian 12 | Debian 13 |
|---:|---:|---|---|
| 2 | 16 | 29.473 (3/2/0) | 27.508 (0/0/0) |
| 2 | 32 | 29.641 (1/2/0) | 27.518 (0/0/0) |
| 4 | 16 | 21.256 (0/0/0) | 20.815 (1/0/0) |
| 4 | 32 | 24.575 (0/0/0) | 21.196 (0/0/0) |

All eight recovered and withdrew every route. Five passed strict replay.
Even at 32 MiB, Debian 12 with two vCPUs reached 33,553,920 queued
bytes and lost at least 16,095 / 21,302 notifications during initial
load / replay. Debian 13 with four vCPUs and 32 MiB had a 7.728 s IPv6
connected reply gap (7.630 s peak RTT) before table dumps, without an
exchange. No internal probe sequence gaps were observed. Queue samples
were up to 9.323 s apart during initial load. Across both series, 17/18
completed and 8/18 passed strict checks. Keep recovery sign-off open.

#### Separate forwarding delays from the table audit

With `LAB_BGP_PACE_MS=0`, add `LAB_BGP_DUMP_DELAY=0` or `15` (seconds).
Both modes add a CE1 loopback ping and a separate process sampling
`/proc/PID/task/PID/{schedstat,stat}` for VPP's main thread every 20 ms
into `sched.json.gz`. The delay follows the sequential learned probes
(bgpd count confirmation for withdrawal). All table checks still run.
Replay reports the longest connected reply interval within each of
`load`, `hold` and `audit`, with crossings under `boundary`. It pairs
that interval with the longest overlapping loopback interval and the
nearest enclosing scheduler samples. Compare `span_ms` and `sample_gap_ms`
with `gap_ms`; counters cover the enclosing window. Missing brackets
produce `null`. A zero wait delta with `wait_accounted=false` is inconclusive.

Three runs per cell, 500k routes, 4 unpinned vCPUs, 32 MiB VPP, 320 MiB
zebra and both link checks. Each column shows the largest connected
reply gap in seconds during the **initial** advertisement and verification.

| Debian | Delay | Load | Hold | Audit |
|---|---:|---:|---:|---:|
| 12 | 0 | 1.642 | — | 0.858 |
| 12 | 15 | 0.423 | 2.253 | 1.084 |
| 13 | 0 | 5.267 | — | 2.340 |
| 13 | 15 | 7.418 | 0.218 | 0.559 |

All six Debian 13 loads showed 2.923–7.418 s gaps before the audit
without observed socket changes. Across the 7.431 s window enclosing
the longest gap, VPP ran for 7.352 s and waited 0.080 s for CPU; the
loopback gap was 0.285 s. The final repeat per cell added user/system
ticks. The two Debian 13 load windows recorded 2.350/2.910 and
1.180/1.740 s respectively, with no major faults. CPU starvation or
the audit alone cannot explain this. Busy polling counts as runtime;
these counters cannot identify a blocking function. During one audit
the 2.340 s gap overlapped a 2.271 s loopback gap, so guest scheduling
also matters. No internal sequence gaps were observed. Replay accepts
equal microsecond timestamps with strictly increasing sequence numbers.

All 12 recovered (21.082–23.643 s) and withdrew all routes. Strict
replay passed 11/12: one Debian 12 initial load lost at least 4,881
notifications before socket replacement. Recovery sign-off remains open.

#### Profile page faults during the initial advertisement

Use the same offline guest with `LAB_BGP_PACE_MS=0 LAB_BGP_DUMP_DELAY=15`.
Include Debian `linux-perf` and its dependencies in both test arms.
`LAB_BGP_PROFILE=1` adds 99 Hz software CPU-clock samples on VPP's main
thread, frame-pointer call chains, and guest `/proc/vmstat` counters
during the initial audit only. Leave it unset for the control. With
`LAB_KERNEL` and `LAB_INITRD`, `LAB_BGP_THP=never` sets the disposable
guest kernel's transparent huge page policy. Replay reports the observed
policy and reads `before/cpu.json.gz` and `before/sched.json.gz` without
requiring perf locally. `top` counts sampled functions, `inclusive`
counts each frame once per sample, and `clear_during_realloc` requires
page clearing, fault handling and VPP heap reallocation in one stack.
Inspect `perf.log` and `max_gap_ms`: missing frames, sampling gaps and
guest scheduling limit attribution. Sample fractions do not measure
wall time. The guest-wide VM counters also include unrelated processes.

The final 24 trials used the preceding 4-vCPU and socket settings.
Each cell is the median of three runs' longest connected reply gaps
before the initial table audit (load and hold, seconds).

| Debian | Guest THP | With profiling | Without profiling |
|---|---|---:|---:|
| 12 | always | 0.380 | 0.365 |
| 12 | never | 0.368 | 0.363 |
| 13 | always | 2.856 | 2.428 |
| 13 | never | 1.508 | 3.506 |

On Debian 13, `clear_page_rep` appeared in 603/687 samples across
the three longest load gaps with THP enabled and 365/419 with it
disabled. Of those, 374 and 240 also included `handle_mm_fault` and
`clib_mem_heap_realloc_aligned`. Stacks showed huge and ordinary
anonymous page faults respectively. None of the 12 profiled pre-audit
windows showed direct or kswapd scans or compaction stalls. First-touch
page clearing during heap growth is a likely contributor. The controls
do not support disabling THP; the two OS images also ran on different hosts.

All 24 recovered in 19.904–23.356 s and verified full withdrawal.
Strict replay passed 23/24; Debian 12 with THP disabled lost at least
2,061 notifications and changed sockets during one initial load.
Separate exploratory trials also saw socket changes; one Debian 12 run
timed out with duplicate IPv6 replies and another failed perf export.
These remain failures outside the final comparison. Keep production
settings unchanged and recovery sign-off open.

#### Compare the default heap with a reserved 1 GiB VPP heap

Use the same offline guest with `LAB_KERNEL`, `LAB_INITRD`,
`LAB_BGP_PACE_MS=0` and `LAB_BGP_DUMP_DELAY=15`. Set `LAB_BGP_HEAP=default`
for the control or `hugetlb` to reserve 512 × 2 MiB pages at guest boot
and set `memory { main-heap-size 1G main-heap-page-size 2M }` in the
guest VPP configuration. This is separate from THP. Replay requires
the full 1,048,576 KiB charged to VPP at both ends of each stage in
the reserved arm, including after restart. Do not apply these settings
to production. The reservation competes with FRR and verification for RAM.

The package lab now excludes kernel forwarding in **both directions**
for each tested address pair, independent of LCP interface indices.
In a preliminary Debian 12 failure, CE2 sent 1,802 IPv6 echo replies,
CE1 received 3,604 and the guest kernel forwarded 1,802 packets.
This implicates a second return path through Linux. Heap trials move
the loopback control outside CE1 and retain both CE counter snapshots,
kernel forwarding counts and policy rules in `heap-{start,end}.json`.
Excess replies or kernel forwarding fail strict replay. None appeared
in the 23 completed 32 MiB trials below.

Each cell below uses three **unprofiled** 500k trials with four unpinned
vCPUs, VPP 32 MiB, zebra 320 MiB, both link waits and guest THP `always`.
Values are medians. Gap is the longest connected reply interval during
load or hold. Queue is the sampled initial audit peak. Tail measures
three consecutive replies on both learned tail destinations from first
send. Recovery measures sequential ping checks from the VPP fault.

| Debian | Heap | Gap s | Queue MiB | Tail s | Recovery s | Available after initial audit MiB |
|---|---|---:|---:|---:|---:|---:|
| 12 | default | 0.347 | 15.82 | 10.423 | 23.611 | 945 |
| 12 | hugetlb | 0.288 | 6.35 | 14.418 | 22.717 | 435 |
| 13 | default | 3.094 | 28.80 | 19.068 | 23.237 | 898 |
| 13 | hugetlb | 0.836 | 2.97 | 24.549 | 22.562 | 444 |

All 12 passed strict replay. In 12 matching profiled trials, 11 passed;
one Debian 12 perf export failed before fault injection. The two
additional runs after adding a timestamp-checked leaf-only fallback
passed but did not exercise it. Debian 13 median pre-audit samples
containing `clear_page_rep` fell from 321 to 53. Both queue and gap
decreased, but initial tail replies took longer and available RAM fell.
In preliminary Debian 12 runs the guest killed the verifier twice under
memory pressure. The lab now reads one command and decodes one Linux
route at a time. On one identical local replay peak RSS fell from
1,337,180,160 to 1,032,781,824 bytes. Older compact JSON remains readable.

At VPP 16 MiB, 10/12 additional unprofiled runs recovered and withdrew
all routes; 6/12 passed strict replay. The default heap had four exchanges
(three Debian 13 initial loads and one Debian 12 readvertisement).
With HugeTLB, Debian 13 lost initial connectivity once and Debian 12
timed out waiting for the IPv6 speaker to exit once. Neither failure
is resolved. Across the two main comparisons 33/36 completed and 29/36
passed strict replay. Keep release sign-off open.

#### Separate guest link failures from BGP disconnect delays

The failed Debian 13 initial probe above had learned `02:fe:d1:35:48:70`
on CE1 before the BGP fixture installed `02:fe:00:00:01:01` permanently.
This was the only mismatch in 62 guest logs and explains why even the
connected probes failed. A preliminary Debian 12 guest also failed a
link MAC check before BGP. Recovery guests now assign both veth addresses
at creation and check host, CE, VPP and both gateway entries before each
advertisement. The cause of the earlier address change remains unconfirmed.

Repeat the 16 MiB experiment above with `LAB_BGP_HEAP=hugetlb` and
`LAB_BGP_LIVENESS=observe` or `keepalive`. Both require three consecutive
dual-stack connected replies before each advertisement, adding about
0.42 s per check. Only the latter enables TCP keepalive on the test
speakers (idle 10 s, interval 3 s, count 4). Replay checks `*-mac.json`,
`{initial,replacement}/preflight.json` and `disconnect.jsonl`. After
configuration replay, the lab samples both TCP endpoints by original
port, FRR and Linux neighbors sequentially until both speakers exit.

Three 500k runs per mode and OS recovered and withdrew all routes (12/12).
Strict replay passed 11/12: one Debian 12 keepalive run replaced the VPP
socket during readvertisement and lost at least 967 notifications.
In 8/12 runs, IPv6 still showed CE `ESTAB` with router `FIN-WAIT-1`
and FRR already out of Established. The longest span between such samples
was 1.636 s. All 24 sessions ended with EOF. Median fault-to-IPv6-EOF
times (observe → keepalive) were 8.276 → 7.999 s on Debian 12 and
4.414 → 4.446 s on Debian 13. The prior 60 s timeout did not recur;
its cause remains open. Keep TCP settings and production defaults unchanged.

#### Compare VPP receive capacity after fixing guest MAC addresses

Use the preceding guest with `LAB_BGP_HEAP=default`,
`LAB_BGP_LIVENESS=observe`, `LAB_BGP_CPUS=4`, `LAB_BGP_ZEBRA_BUFFER=160m`,
`LAB_BGP_WAIT_LINKS=1`, `LAB_BGP_PACE_MS=0` and `LAB_BGP_DUMP_DELAY=15`.
Leave `LAB_BGP_RMEM_MAX` unset for 16 MiB or set it to `16777216` for
32 MiB. This changes the guest-wide ceiling. Verify the effective socket
capacity at both ends of each stage. Five runs per OS and capacity used
500k routes, automatic CPU placement and no perf recording. Order was
reversed between OSes and successive pairs.

All 20 recovered and withdrew every route. Times below are medians in
seconds. Initial tail starts at first send. The next three columns start
at the VPP fault and end at first readvertisement, stable tail replies
and completion of the separate sequential ping checks, respectively.
Stable tail uses the later of the two third consecutive replies after
the last observed sequence gap on each learned tail destination.

| Debian | VPP MiB | Strict | Initial tail | Readvertise | Stable tail | Sequential checks |
|---|---:|---:|---:|---:|---:|---:|
| 12 | 16 | 5/5 | 8.963 | 11.159 | 20.463 | 21.878 |
| 12 | 32 | 5/5 | 9.191 | 11.062 | 20.301 | 21.603 |
| 13 | 16 | 1/5 | 23.805 | 8.714 | 19.587 | 20.520 |
| 13 | 32 | 5/5 | 13.609 | 8.538 | 20.161 | 21.117 |

All four exchanges occurred during initial load on Debian 13. The old
socket reached 16,776,960 of 16,777,216 bytes each time, with at least
39,238 drops in total. Last old to first new socket observations were
2.001–2.006 s apart. Replay reports `original_peak_pct` only for the
starting inode; an unsampled original socket yields `null`. At 32 MiB
the highest observed queue was 30.581 MiB, with no observed losses or
exchanges. Sampling gaps reached 2.947 s, so peaks are lower bounds.
No initial tail met 8 s. The larger buffer helped initial load on Debian
13 but did not consistently shorten recovery. Keep it experimental.

### Measure SQLite storage and reload time

Use a disposable machine with several GiB free on the filesystem holding
`TMPDIR`. The test creates temporary databases, writes several GiB and
deletes them after each profile. It does not connect to a running router.
Without the environment variable, CI runs only three 4 KiB commits.

```bash
ARCA_SQLITE_BASELINE=1 go test -count=1 -v -timeout=15m \
  -run '^TestSQLiteStorageBaseline$' ./internal/store/sqlite
```

On 2026-12-20 JST we ran the same Linux amd64 Go test binary on Debian
12.15 and 13.8 VMs (4 vCPUs, 8 GiB each; Go 1.26.12, SQLite 3.50.4,
schema 2, WAL). The datastore and parser at `73c2520` match v1.5.2.
Each profile used one sequential writer, a different hostname per commit
and fixed static `/32` routes. We verified that both `running_config`
and `commit_history` held identical full text for every generation.

| OS | Text × commits | Closed DB (MiB) | Max sampled WAL (MiB) | Commit p50 / p95 / p99 (ms) | Lock + save + commit p99 (ms) | Rollback (ms) |
|---|---|---:|---:|---:|---:|---:|
| 12 | 100 KiB × 1,000 | 197.27 | 4.24 | 1.896 / 6.851 / 8.362 | 12.270 | 2.931 |
| 13 | 100 KiB × 1,000 | 197.27 | 4.24 | 2.161 / 6.675 / 8.571 | 12.742 | 2.618 |
| 12 | 1 MiB × 1,000 | 2004.54 | 5.39 | 20.780 / 47.671 / 85.899 | 171.481 | 14.683 |
| 13 | 1 MiB × 1,000 | 2004.55 | 5.40 | 21.443 / 48.666 / 88.178 | 179.100 | 27.794 |
| 12 | 10 MiB × 100 | 2012.52 | 20.25 | 130.346 / 217.321 / 282.424 | 556.368 | 116.106 |
| 13 | 10 MiB × 100 | 2012.52 | 20.25 | 140.862 / 209.143 / 277.442 | 453.606 | 123.142 |

These are single instrumented runs per OS. Both VMs ran concurrently.
Percentiles use nearest ranks within each run. An earlier run gave
100 KiB commit p99 of 38.787 / 38.159 ms on Debian 12 / 13; repeat on
the same storage before using latency as a regression threshold.
`Commit` excludes locking and candidate persistence. WAL file length
was sampled after each commit; the closed DB was measured before rollback.
The test checks the ID, text, hostname, route count and version on reopen,
then rolls back one generation and reopens again. Versions advanced
1,000 → 1,001 and 100 → 101. In v1.5.2, restoring a snapshot used the
history count as its version. Since `5246729`, SQLite reads the current
`running_config.id` and text together on schema 2. On both VMs, keeping
only the third revision in a disposable database preserved version 3 on
reopen. The next commit advanced it to 4 and rollback to 5. This test
simulates pruning; the daemon still retains all revisions.

| Static routes | Reopen + cleanup + latest snapshot (ms), 12 / 13 | Parser within that time (ms), 12 / 13 | Subsequent warm GetRunning (ms), 12 / 13 |
|---:|---:|---:|---:|
| 1,561 | 10.822 / 10.684 | 5.082 / 5.772 | 0.168 / 0.117 |
| 15,789 | 359.550 / 346.601 | 326.406 / 314.463 | 0.590 / 0.924 |
| 156,429 | 111814.741 / 111876.793 | 111716.170 / 111789.195 | 8.032 / 6.163 |

The v1.5.2 parser scanned previous static routes for duplicate prefixes
on every insertion. At `131e0d8`, a temporary set of literal prefixes
replaces that scan. It uses memory proportional to the number of routes
while parsing and preserves input order and duplicate errors.

We repeated the same profiles on both VMs with schema 2 unchanged.
Each cell lists Debian 12 / 13 times in milliseconds, one run per OS.

| Static routes | Reopen + cleanup + latest snapshot | Parser within that time | Reopen + load after rollback |
|---:|---:|---:|---:|
| 1,561 | 7.443 / 8.389 | 2.510 / 3.375 | 7.110 / 7.081 |
| 15,789 | 106.890 / 99.076 | 27.518 / 30.553 | 68.540 / 62.055 |
| 156,429 | 371.883 / 371.403 | 299.640 / 297.782 | 384.678 / 365.630 |

For 156,429 routes, reload was about 301 times faster on both VMs.
All six profiles passed the same checks before and after rollback.
These times exclude VPP/FRR application, daemon startup and crash recovery.
To measure the parser separately, run
`go test -run '^$' -bench '^BenchmarkParseStaticRoutes$' -benchmem ./pkg/config`.

#### Compare experimental SQLite schema 3 with schema 2

At `577c195`, only tests can select schema 3. The daemon still creates
schema 2 and refuses schema 3. There is no upgrade or pruning in this
experiment. Use a disposable machine with several GiB free in `TMPDIR`:

```bash
ARCA_SQLITE_BASELINE=1 go test -count=3 -v -timeout=15m \
  -run '^TestSQLiteV3StorageComparison$' ./pkg/datastore
```

On the same Debian VMs, each run wrote 1,000 distinct 1 MiB revisions
sequentially to each fresh database (schema 2 first), closed it, measured
the main file and verified the latest text and version on reopen. Schema 3
stores the text once in `commit_history`, uses `seq` for ordering and
versioning, and keeps one running pointer. Foreign keys protect the current
revision and both IDs in `pending_confirmation`. All 1,000 revisions were
retained. Median file size fell **49.9%** on both systems.

| Debian | Schema | Median closed DB (MiB) | Commit p99 per run (ms) | Median p99 (ms) |
|---|---:|---:|---|---:|
| 12.15 | 2 | 2004.54 | 54.974 / 52.918 / 65.720 | 54.974 |
| 12.15 | 3 | 1004.27 | 54.618 / 79.566 / 65.007 | 65.007 |
| 13.8 | 2 | 2004.54 | 67.636 / 56.247 / 82.796 | 67.636 |
| 13.8 | 3 | 1004.27 | 49.646 / 59.202 / 75.609 | 59.202 |

Both writers used `cache_size=-64000`. Schema 3 limits the pool to four
connections and uses driver defaults for temporary storage and mmap.
`Commit()` excludes locking, candidate storage and device application.
The median of the three p99 values rose 18.3% on Debian 12 and fell 12.5%
on Debian 13. Debian 12 missed the provisional +5% limit without GC.
See the later combined workload results for the tuned build.

<a id="sqlite-startup"></a>
#### First SQLite startup with v1.6.0

1. Before installing, run `arca check upgrade`, resolve outstanding confirmations,
   and save a verified SQLite snapshot and manifest outside the data directory.
   A configuration export alone does not include the history or audit trail.
2. Stop the daemon and all other SQLite clients, including backup timers. Keep
   the database and its WAL together. Allow at least three times the source
   size free for schema 2, four times for schema 1, plus WAL headroom.
   The service account must own the database and be able to write its directory.
3. **Default retention is 100 including current.** To keep every revision,
   append `--datastore-max-configurations=0` to the daemon command before
   first start. With systemd, clear `ExecStart=` in a service override and
   repeat the full installed command with this argument. Reload systemd.
4. Start the daemon. New file databases use schema 3. Existing schema 1/2
   files are rebuilt under the process lock. Inspect `journalctl -u arca-routerd`
   for the backup path, then `arca show system database` for schema 3,
   the running version, effective limit and worker. GC starts after initial
   recovery and application. Reducing the limit can permanently remove history.
5. On rebuild failure the packaged service stops with status 78. Preserve
   all files, check `installed` and the backup path, correct the cause and
   start manually. For downgrade, stop all clients, archive the whole failed
   state, restore the verified pre-upgrade snapshot to an empty path with
   its original ownership and mode `0600`, then start the matching old version.
   Changes after the snapshot will be absent.

#### Test the offline schema 3 rebuild

The following tests use fresh temporary files:

```bash
go test -count=1 -run '^TestRebuild' ./pkg/datastore
ARCA_SQLITE_BASELINE=1 go test -count=1 -v -run '^TestRebuildStorage$' ./pkg/datastore
```

The procedure requires the database owner and an offline maintenance
window. Stop all SQLite clients, including backup tools: only cooperating
processes honor the process lock between close and rename. The rebuild
checks the embedded v1/v2 layout and history, checkpoints the WAL, and
saves a complete `0600` snapshot as `.arca-rebuild-*/backup.db` beside
the source. Only a private copy receives the v1 lock conversion. Each
attempt uses a new directory. Treat every file there as sensitive.
After an interruption, preserve the original, its sidecars and backups.
Do not restore from `backup.partial`, `upgrade.db` or `new.db`.

The rebuilt DB preserves all revisions, running IDs as sequence numbers,
audit records and the pending confirmation deadline and IDs. Ordinary
edit sessions and locks expire. The verified DB replaces the source by
rename, followed by directory sync and reopen. A failure after rename
can leave schema 3 installed; the caller must check the installed state
before recovery. There is no automatic downgrade.

With 100 revisions of 1 MiB each, a single v2 rebuild took 1.30 s on
Debian 12.15 and 1.40 s on Debian 13.8. All IDs and texts matched.
Each backup used 201.43 MiB and the new DB 100.39 MiB (301.83 MiB
combined, excluding temporary files). The free-space check estimates
three source file sizes for v2 and four for v1. Actual peak space may vary.
Both VMs passed process-exit and uncheckpointed WAL tests. An isolated
8 MiB tmpfs filled after backup caused SQLite to reject the write; the
source and backup remained readable and retry succeeded after freeing
space. Physical power loss was not tested.

#### Inspect SQLite storage

Run `arca show system database` (or `run show system database` in
configuration mode). This uses `StateService.GetDatabaseStatus` with
the `get` permission. It reports the durable version, revision count,
effective limit, pending record, file lengths, reusable space and worker
activity. Schema 2 reports unlimited retention and a stopped worker.
The command requires a daemon with this RPC and a SQLite backend.

When Prometheus is enabled, `/metrics` includes these SQLite-only series
with the prefix `arca_router_sqlite_`:

| Suffix | Meaning |
|---|---|
| `status_available` | 0 if collection failed; other SQLite series are omitted on failure |
| `schema_version`, `history_revisions`, `max_configurations`, `confirmation_pending` | Schema, retained count, effective limit (0 unlimited), confirmation record present |
| `database_bytes`, `wal_bytes`, `freelist_bytes` | Main file and WAL lengths, and logical free space inside SQLite |
| `worker_running`, `gc_deleted_total`, `vacuum_reclaimed_bytes_total` | Worker running, deleted revisions and reclaimed freelist bytes |
| `maintenance_busy_retries_total`, `maintenance_failures_total` | Lock retries and other failures |
| `checkpoint_busy`, `checkpoint_frames`, `checkpoint_copied` | Last worker checkpoint result, omitted until observed |

`_total` counters reset on restart; other values are gauges. Collection
does not initiate a checkpoint or cleanup. File lengths and worker
counters can change between reads. A large WAL may be reusable; compare
copied and total frames before investigating long-lived readers. No
configuration text, paths or commit IDs appear in these series.

#### SQLite history retention (schema 3)

The new parser accepts the following example;
older binaries cannot read this setting. Keep a compatible export before
testing a downgrade.

```text
set system configuration-database max-configurations 100
```

In schema 3, `--datastore-max-configurations` overrides the running
configuration, which overrides the default of 100. Values 1–10,000 include
the current revision; 0 disables pruning. With 100 revisions, up to 99
previous configurations remain. With 1, manual rollback becomes unavailable
after pruning. CLI warnings compare configured values; a daemon override
may change the effective limit. A rollback also restores the limit in the
selected revision. Back up before lowering the limit: raising it later
cannot recover deleted revisions. Audit records are separate.

The worker starts after startup recovery and initial apply. Commit,
rollback and confirmation signal it; it also checks every five minutes.
An outstanding or inconsistent confirmation suspends deletion, as does
an in-progress prepared rollback. The worker rechecks the running revision
and confirmation in each write transaction. A batch deletes up to ten
oldest revisions, targeting 16 MiB of text (one larger revision may run
alone). Batches are at least 100 ms apart. A busy writer defers maintenance;
failed cleanup does not undo a successful commit. The limit is eventual.
Freed pages can be reused; the database file may stay large.

```bash
ARCA_SQLITE_GC_SCALE=1 go test -count=1 -v -timeout=15m \
  -run '^TestHistoryWorkerScale$' ./pkg/datastore
```

On fresh schema 3 databases with 10,000 sequential 4 KiB commits, both
VMs retained revisions 9,901–10,000 and restored version 10,000. All
commits succeeded. One run per OS, with a 75 ms maintenance busy timeout
and a one-second cap on contention backoff:

| Debian | Lock + save + commit p99 | Busy retries | Time from last commit to 100 revisions |
|---|---:|---:|---:|
| 12.15 | 67.42 ms | 433 | 105.84 s |
| 13.8 | 68.56 ms | 438 | 105.45 s |

These timings include candidate persistence. They cannot establish the
relative `Commit()` p99 overhead without a matched GC-disabled run.

#### Incremental vacuum and WAL checkpoints (schema 3)

The schema 3 history worker checks free pages after pruning and on the
five-minute sweep. Reclamation starts at 16 MiB free **and** 20% of the
database, or at 256 MiB free regardless of percentage. It leaves 8 MiB
for reuse. A step removes at most 4 MiB from the freelist; the worker
waits at least 100 ms between steps. The 64 MiB budget resets on each
five-minute sweep, never on a commit notification. These limits describe
free pages, not device writes. The worker does not run a full `VACUUM`.

`wal_checkpoint(PASSIVE)` may complete only part of the work. With a
reader holding an old snapshot, both VMs reported `busy=0` but only 29
of 48 frames copied. The worker deferred vacuum, a new commit succeeded,
and vacuum resumed on a subsequent check after the reader closed. A
maintenance write failure also left the running revision intact. No
operator should manually delete WAL or SHM files.

```bash
ARCA_SQLITE_BASELINE=1 go test -count=3 -v -timeout=10m \
  -run '^TestVacuum' ./pkg/datastore
```

The storage test writes 100 revisions of 1 MiB, then commits a small
configuration retaining only itself. It explicitly advances two cycles
without waiting five minutes. All six runs on Debian 12.15 and 13.8
produced the same main file and freelist sizes. Sizes below are file
lengths and logical free space in MiB, measured with connections open.

| Stage | Main DB | Free inside DB | WAL (median) |
|---|---:|---:|---:|
| Before deletion | 101.39 | 1.00 | 4.43 |
| After deletion | 101.39 | 101.15 | 4.43 |
| First cycle | 37.32 | 37.15 | 4.43 |
| Second cycle | 8.13 | 8.00 | 4.43 |

The main file shrank by 92.0%. The WAL remained allocated for reuse.
Integrity and the current commit ID and version (101) were verified on
reopen. This workload keeps a very small current configuration.

The latency test starts with 80 MiB of obsolete data already deleted.
Each run times 100 individual `Commit()` calls with 4 KiB configurations
and a 15 ms pause after each commit. Pruning stays disabled in both cases.
The active worker reclaimed 64 MiB in every run. All commits succeeded.

| Debian | Worker off: p99 per run (ms) | Vacuum active: p99 per run (ms) |
|---|---|---|
| 12.15 | 2.916 / 2.343 / 2.057 | 2.228 / 2.193 / 37.083 |
| 13.8 | 2.593 / 2.342 / 2.149 | 1.981 / 3.160 / 61.616 |

The third run on both VMs showed high tail latency. These samples do
not establish a production latency bound or isolate the cause. The
combined workload is measured separately below.

#### Combined SQLite maintenance and recovery tests (before tuning)

These are datastore tests on Debian 12.15 and 13.8 amd64, without device
application. Use disposable storage:

```bash
ARCA_SQLITE_COMPARISON=1 go test -v -count=1 -timeout=45m \
  -run '^TestMaintenanceComparison$' ./pkg/datastore
ARCA_SQLITE_RUNNING_POLICY=1 go test -v -count=3 -timeout=15m \
  -run '^TestMaintenance(RunningPolicy|Crash)$' ./pkg/datastore
ARCA_SQLITE_LARGE=1 ARCA_SQLITE_LARGE_OVERRIDE=1 ARCA_SQLITE_SWEEP=1 \
  go test -v -count=1 -timeout=15m -run '^TestMaintenance(Large.*|Sweep)$' ./pkg/datastore
ARCA_SQLITE_TRACE=1 go test -tags sqlite_trace -v -count=5 \
  -run '^TestMaintenanceTrace$' ./pkg/datastore
```

Each 1 MiB run commits 1,000 revisions. After 200 seed commits, active
workers prune to 100 before the measured phase. We time the remaining
800 `Commit()` calls, pausing 15 ms after each. The first three profiles
rotate order over three rounds; the default policy runs separately.
All commits succeeded. Reopen checks cover integrity, latest text, ID,
version 1,000 and, with maintenance, the final 100 sequence numbers and sizes.

| Profile | Debian 12 p99 (ms), three runs | Debian 13 p99 (ms), three runs |
|---|---|---|
| Schema 2 | 54.04 / 62.21 / 58.84 | 56.34 / 57.91 / 57.80 |
| Schema 3, worker off | 52.89 / 57.60 / 52.58 | 46.91 / 51.60 / 58.02 |
| Schema 3, startup limit 100 | 57.32 / 54.56 / 50.99 | 47.13 / 54.40 / 58.01 |
| Schema 3, default 100 | 53.42 / 52.04 / 68.81 | 52.23 / 51.65 / 71.74 |

Median p99 changes from schema 2 were −10.1% / −10.7% with the worker
off, −7.3% / −5.9% with an override and −9.2% / −9.6% with the default
(Debian 12 / 13). These medians meet the provisional +5% / +10% targets.
The third default run exceeded the active target on both systems. This
paced workload does not replace the earlier unpaced comparison.

At 100 retained revisions the median main file length was 137.62 / 157.00
MiB with an override and 713.51 / 773.66 MiB with the default. This
measurement precedes further reclamation. In a separate 10 MiB test
(200 commits, last 100 timed, one run per condition), the default worker
deleted only 2 / 1 revisions during writes and took another 11.31 / 11.37 s
to converge. The override deleted 99 / 97 and took 0.04 / 0.34 s. Without
an override, the worker parses the running configuration and defers deletion
if that revision has changed. Allow space for backlog. An override also
takes precedence over future configuration changes.

With 10 MiB writes every two seconds and a limit of five, both workers
reclaimed 64 MiB before the real five-minute tick and another 64 MiB after
it. Both reopened at version 173. This covers one budget renewal.

Tracing the 4 KiB vacuum test showed two sources of delay. Some calls
spent about 18 ms in `BEGIN IMMEDIATE`. In the fifth active run, p99
was 91.00 / 86.78 ms, including 90.57 / 86.22 ms in SQL `COMMIT` and
under 0.02 ms acquiring the writer. The underlying I/O cause remains
unconfirmed. Traced timings are diagnostic only.

On each VM, three repetitions of abrupt child exit after pending expiry
was staged, pruning or vacuum preserved the last committed state despite
an uncommitted pointer deletion. Expiry restored the previous text as
revision 4. `TestMaintenanceFullFilesystem` and `TestRebuildFullFilesystem`
require `ARCA_SQLITE_FULL_TEST=1` and a private 8 MiB tmpfs as `TMPDIR`.
Commit, pruning, expiry rollback and rebuild each returned `SQLITE_FULL`
and recovered after space was released (three runs per OS). These tests
do not simulate physical power loss.

#### Retention lookup and vacuum under write load

The configuration store and NETCONF pass the retention setting with the
candidate. SQLite accepts it only on a byte-for-byte match with the stored
candidate, publishes it after commit and checks the running UUID again
before pruning. The worker keeps no configuration text between batches.
For raw set text of at least 64 KiB it can reuse a previously parsed body
by SHA256, reparsing the leading unquoted hostname and retention commands.
Changed bodies, ambiguous boundaries and other retention commands require
the normal parser. JSON uses the existing decoder.

Vacuum checks for foreground writers before checking pages and again
after the passive checkpoint. Each wait for the writer queue to clear
is bounded at 75 ms, outside SQLite transactions. After a write in the
last 100 ms the worker limits a step to 512 KiB, returning to 4 MiB when
idle. The five-minute budget and `synchronous=FULL` are unchanged.

On Debian 12.15 / 13.8, we repeated the previous default-limit tests
with the same static routes and changing hostname. Times to 100 revisions
start after the final 15 ms pause; file sizes are sampled at convergence.

| Observation | Before | After |
|---|---|---|
| 10 MiB × 200, revisions deleted during writes | 2 / 1 | 96 / 98 |
| 10 MiB, time to 100 revisions | 11.31 / 11.37 s | 0.43 / 0.24 s |
| 10 MiB, main file (MiB) | 1994.95 / 2004.98 | 1052.70 / 1052.66 |
| 1 MiB × 1,000, median time to 100 revisions | 6.70 / 7.25 s | 0.032 / 0.166 s |
| 1 MiB, median main file (MiB) | 713.51 / 773.66 | 137.62 / 143.97 |
| 1 MiB, median `Commit()` p99 | 53.42 / 52.23 ms | 59.31 / 62.73 ms |

The 10 MiB test ran once per OS, the 1 MiB test three times. In this
comparison pruning caught up faster while median p99 increased. A separate
three-round alternating comparison on the same VMs gave these p99s (ms):

| Debian | Schema 2 | Tuned schema 3, default 100 | Median change |
|---|---|---|---:|
| 12.15 | 69.54 / 80.58 / 89.87 | 67.91 / 53.66 / 66.89 | −17.0% |
| 13.8 | 70.78 / 88.79 / 62.17 | 65.47 / 54.98 / 62.04 | −12.3% |

All six active runs reclaimed 64 MiB during writes. In five further
4 KiB trace runs on each OS, the active worker reclaimed 13.5–14.5 MiB
during each 100-commit window. With the worker **off**, separate system
call traces showed `fsync` lasting 84.61 / 121.42 ms within SQL `COMMIT`
intervals of 86.17 / 122.98 ms. Tracing adds overhead; the storage-layer
cause and production latency bound remain unknown.

```bash
ARCA_SQLITE_VALIDATED=1 ARCA_SQLITE_REPEATED_SWEEPS=1 \
  go test -count=1 -v -timeout=16m \
  -run '^TestMaintenance(Validated|RepeatedSweeps)$' ./pkg/datastore
```

The validated-candidate test changes a route on each of 300 commits
(1 MiB), verifies the policy UUID, and checks version 300 on reopen.
It reached 100 revisions in 154 / 52 ms after the last commit. In the
two-renewal test, 30 seed revisions followed by 10 MiB writes every
two seconds with a limit of five produced cumulative reclamation of
64, 128 and 192 MiB. Both VMs reopened at version 332 after about 604 s.

#### Offline upgrade and daemon recovery lab

Use a disposable Debian amd64 VM with the readiness lab dependencies
(including VPP, FRR and OpenSSH), a trusted checkout with the v1.5.2 tag,
and a private build directory outside `/tmp` and `/run`. The namespace
mounts temporary filesystems over the runtime and routing service directories.
The normal candidate daemon automatically rebuilds `/run/lab/router.db`.

```bash
set -e
work=$(mktemp -d "$HOME/arca-sqlite.XXXXXXXX")
mkdir "$work/source"
git archive v1.5.2 | tar -xf - -C "$work/source"
go -C "$work/source" build -o "$work/old/usr/sbin/arca-routerd" ./cmd/arca-routerd
go -C "$work/source" build -o "$work/old/usr/bin/arca" ./cmd/arca
go build -o "$work/v3/usr/sbin/arca-routerd" ./cmd/arca-routerd
go build -o "$work/v3/usr/bin/arca" ./cmd/arca
sudo unshare --net --mount --propagation private --pid --fork --kill-child --mount-proc \
  python3 -u scripts/sqlite-upgrade-lab.py "$work/old" "$work/v3"
```

The lab compares every revision number, UUID and configuration before and
after migration with a pending confirmation. It exercises CLI/gRPC and
NETCONF commits, retention, rollback, FRR, the Linux routing table and
VPP's IPv4 FIB. It restores a live schema 3 snapshot to an empty path
while the daemon is stopped. For downgrade, it restores the **pre-upgrade
schema 2 backup**, including its original confirmation deadline. Changes
made after the backup are absent. Package installation is tested separately.

Debian 12.15 and 13.8 (amd64, VPP 26.10, FRR 8.4.4 and 10.3 respectively)
passed. Both v1.5.2 daemons refused a direct schema 3 open. With a pending
route deletion and a temporary limit of one, all four revisions survived
restart. The one-minute timeout was observed at 60.69 / 60.77 seconds
from CLI launch. The route returned and GC resumed at the restored limit
of three. A NETCONF-only commit reduced retention from three to two.

#### Debian package upgrade and recovery

We built the v1.5.2 tag (`bb595f5`) and `1.6.0~dev` (`0f6f197`) for
amd64. `scripts/package-upgrade-guest.sh` ran one isolated KVM guest
per OS with VPP 26.10. Both passed `scripts/package-upgrade-report.py`
with `--require-online --require-netlink --require-diagnostics`.

| Guest | Replies during upgrade and rollback | Maximum reply gap | Development package SHA256 |
|---|---:|---:|---|
| Debian 12 | 1,500/1,500 | 52.00 ms | `2b0d0a3761336562d8610d7305b4ea9b2d8b9173375c0ede236eddd0a7809fa4` |
| Debian 13 | 1,500/1,500 | 33.07 ms | `fa5cc56ac139357d96630d4a94ae13b924a0d70d76f9fc1f6509e378b9c8fb2e` |

VPP kept the same systemd invocation during each traffic window. The
automatic backup matched the original schema and current commit ID.
The new service reported schema 3, version 2 and an active worker.
Rollback restored the online schema 2 snapshot and its SHA256 before
starting the old binary. After the traffic test, adding an unexpected
table to a disposable copy caused exit 78 with zero restarts and an
unchanged file digest. These small-database measurements do not bound
management downtime for a large archive.

### Test static route scale

For large updates, allow more than 90 seconds for the HTTP client and
any intermediate proxy. `POST /api/config/commit` sets a 90-second write
deadline immediately before applying an authorized edit. This is a
response deadline, not a rollback timer. If the connection closes without
a response, check `/api/config/history` and `/api/config` before submitting
another change. Use `expected_base_version` to reject stale edits.

Use `--routes 1000` instead of `--throughput --restarts` to add and withdraw a batch of IPv4 host routes through a single next hop. The lab compares all prefixes in zebra, Linux and VPP, then probes the first, middle and last addresses before and after withdrawal. `converged_ms` includes the commit and table reads.

`--require-kernel-routes` on replay requires both snapshots from
`ip -j -4 route show table main` in the isolated namespace. Linux must
retain both connected networks, plus exactly the requested static routes
via `10.42.2.2` on `ge0-0-1` until withdrawal. Older runs report
`verified_kernel_routes: false` and omit this extra table read from their
timings. The three tables are read in sequence, not atomically.

FRR's static route protocol (`RTPROT_ZSTATIC`, 196) appeared as `static`
on Debian 12 and `196` on AlmaLinux 10.3. Replay accepts both. In four
Debian 12 runs with 10,000 routes, all three tables agreed after each
change. With the default socket buffer, polling errors and socket
replacement occurred during the dynamic ARP add and the pinned withdrawal.
With an effective 8 MiB, both runs passed `--require-clean-netlink`.
Matching final tables alone does not rule out a Netlink resync.

For a staged comparison use `--routes 10000 --route-steps 2` and replay
with `--expect-route-steps 2`. Each direction uses 1 (default), 2, 5 or
10 separate commits. The total must divide evenly into groups of at
least three. With two steps the targets are 5,000 → 10,000 → 5,000 → 0.
Each step verifies zebra, Linux and VPP before probing the same three
addresses against the prefixes still installed. `--require-clean-netlink`
checks one socket across **all** steps, including between commits.
Replay defaults to one step so a staged run cannot pass as a single
burst. `converged_ms` is per step and excludes the probes between steps.
Intermediate configurations are visible and there is no single atomic
rollback across these commits.

On Debian 12, three rotations of the following 10,000-route tests used
pinned neighbors and the default 425,984-byte receive buffer. All 48
intermediate and final table and probe checks passed. Times below are
the median of each run's summed `converged_ms` per direction.

| Commits per direction | Clean runs | Socket replacements | Observed drops (lower bound) | Add / withdraw (ms) |
|---:|---:|---:|---:|---:|
| 1 | 1/3 | 2 | 196 | 9,438 / 3,747 |
| 2 | 2/3 | 2 | 616 | 11,149 / 5,458 |
| 5 | 3/3 | 0 | 0 | 16,979 / 10,412 |

Five steps reduced peak sampled receive allocation to 128,000 bytes
in this series but took longer in both directions. The pauses for
verification between commits are part of this workload. Three clean
runs do not establish a safe production batch size.

With dynamic ARP and the same default buffer, six alternating pairs
passed the table and forwarding checks at all 72 stages. The clean
Netlink gate passed 1/6 single bursts and 5/6 five-step runs. The five
single-burst failures had at least 542 Netlink drops in total and lost
10 ICMP warm-up probes. In the failed five-step run, the last addition
(8,000 → 10,000 routes) replaced the socket, with 56 observed Netlink
drops and two lost warm-up probes. Median summed add / withdrawal times
were 9,926 / 3,609 ms for one step and 16,650 / 10,608 ms for five.
Splitting updates did not eliminate the failure.

To monitor an existing path throughout the run, add `--route-traffic`
with `--evidence-dir`. This sends ICMP every 20 ms from CE1 to CE2
(`10.42.2.2`), including between stages. The destination is directly
connected to the router, not one of the changing `/32` routes. Continuous
probes can trigger ARP learning, so compare like workloads.

Replay checks `route-traffic.ping` and `route-traffic.timing.json` against
the console and requires the measurement to span all route changes.
The final record's `traffic_in_run` reports the maximum reply interval
and missing sequence numbers between replies across the whole run.
`transmitted` includes requests outstanding at shutdown (`unanswered_tail`).
`--require-lossless-traffic` rejects missing evidence, any internal sequence
gap or more than one unanswered request at shutdown. This is independent
of `--require-clean-netlink` and the per-stage destination checks.

For each add and withdrawal, `route_marks` records the number of replies
visible in the ping log at `start`, `committed` and `converged`. Replay
lists each internal gap under `traffic_in_run.gap_recoveries`: `missing`
counts skipped sequence numbers, `resumed_seq` is the first reply after
the gap, and `next_mark` is the first checkpoint that includes that reply
(`null` after the last checkpoint). This locates the observed recovery,
not the exact loss time or its cause. Older traces without checkpoints
omit `gap_recoveries`.

On Debian 12, six alternating pairs of single-burst 10,000-route runs
with the default buffer passed all post-convergence checks. All 12 runs
failed the clean Netlink check with polling errors. Pinned neighbors
preserved the continuous CE reply sequence despite nine socket replacements.
With dynamic ARP, every run lost replies between the first and last response.

| Neighbors | Socket replacements | Netlink drops (lower bound) | ICMP received / sent | Internal gaps (packets) | Unanswered tail | Max reply interval |
|---|---:|---:|---:|---:|---:|---:|
| Pinned | 9 | 1,045 | 5,759 / 5,764 | 0 | 5 | 63.84 ms |
| Dynamic | 11 | 3,296 | 5,821 / 5,847 | 22 | 4 | 92.55 ms |

Six additional dynamic ARP runs with checkpoints received 5,353/5,375
replies. Four requests were outstanding at shutdown. Each of the nine
stages with a socket replacement had one two-packet gap. In all six adds,
the first reply after the gap was visible by the commit response. In
three withdrawals, it appeared after the commit response but by the
convergence check. The other three withdrawals had neither a replacement
nor a gap. All six runs logged polling errors and passed the three-table
checks. Sampling captured at least 1,389 Netlink drops, but zero in three
stages with replacements. This association does not establish causality.

Repeating the six pairs with `--netlink-buffer 4m` (8 MiB effective on
the disposable VPP socket) passed both `--require-clean-netlink` and
`--require-lossless-traffic` in all 12 runs. No socket replacements or
Netlink drops were observed. All ten unanswered requests were at shutdown,
at most one per run.

| Neighbors | ICMP received / sent | Internal gaps (packets) | Unanswered tail | Max reply interval | Peak sampled receive allocation (bytes) |
|---|---:|---:|---:|---:|---:|
| Pinned | 5,418 / 5,422 | 0 | 4 | 88.03 ms | 2,954,240 |
| Dynamic | 5,398 / 5,404 | 0 | 6 | 90.10 ms | 2,583,040 |

This was a per-socket override, not a VPP startup setting. These runs do
not establish a minimum safe buffer size or persistence across a resync.

The current check requires every `/32` to be selected and installed by
zebra with one active forwarding next hop, `10.42.2.2`. Each VPP entry must
resolve through that address on `host-link2` with one load-balancing bucket.
For every prefix, the lab and offline replay check the zebra entry against
its `/32` key, VRF 0, table 254 and Linux egress `ge0-0-1`. The VPP
adjacency must rewrite the Ethernet header with CE2 destination
`02:00:00:00:00:02`, link2 source `02:00:00:00:01:02` and IPv4 EtherType
`0x0800`. These addresses belong to the isolated topology.
After withdrawal the connected `10.42.2.0/24` must still be present, with
no remaining test prefixes. The three probes per destination must all
succeed after installation and receive no replies after withdrawal.

To replay the checks, add `--evidence-dir "$lab/scale-01"` and save the
console output in `scale.log`. The directory retains compressed table
snapshots, monotonic times and the six ping logs. Snapshot compression
and traffic probes are outside the reported convergence interval.

By default the scale lab pins both CE neighbors in VPP and on the Linux LCP
interfaces. Replay checks both CE addresses, MACs, ports and static flags in
`routes-{add,withdraw}-neighbors.txt`. Add `--require-pinned-baseline` to
require the same mappings in `routes-{add,withdraw}-before.txt`. Older
pinned runs only saved final tables (`verified_pinned_baseline: false`).
On Debian 12 with VPP-only static neighbors, a Netlink socket error
coincided with all 10,000 VPP routes pointing to unresolved ARP despite
complete zebra installation. The lab rejected that run. With matching
Linux neighbors, `5bdc578` converged in 9,969 ms on addition and 3,946 ms
on withdrawal. A repeat with another Netlink error also passed
(9,964 / 4,004 ms). This measures route installation with known neighbors;
it does not establish dynamic ARP recovery after Netlink errors.

On AlmaLinux 10.3 (FRR 10.6.1, VPP 26.10, `5bdc578`) with both
neighbors pinned, 10,000 routes converged in 13,115 ms on addition
and 4,782 ms on withdrawal. Commit times were 12,790 and 4,769 ms.
The saved tables and all six probe logs passed replay.

Add `--dynamic-arp` to `--routes 10000` to let the router learn both
CE MACs. The CEs still know their gateway MACs. After each commit, the
lab probes `10.42.2.2` until it receives a reply and checks both dynamic
VPP neighbors before accepting the tables. `converged_ms` includes this
warm-up. Replay checks the before/commit/final neighbor snapshots and
reports `warmup_sent` and `warmup_lost` separately from the route probes.
Capture stderr with stdout. A successful replay can still report
`netlink_error_in_run: true` when VPP logged `Error polling netlink socket`
or `Error reading netlink socket`. `netlink_error_types_in_run` lists the
distinct operations (`polling`, `reading`) seen in the console.
This flag applies to the entire run, not to each action independently:
the callback can log the same error again. Inspect the saved neighbor
tables and warm-up losses before interpreting convergence times.

On Debian 12 (`5bdc578`), a Netlink error during the 10,000-route
addition coincided with both dynamic entries disappearing at commit.
Two warm-up packets were lost; the third received a reply and both
entries returned. Addition took 9,655 ms and withdrawal 3,456 ms.
All nine route probes succeeded after convergence and none succeeded
after withdrawal. On AlmaLinux 10.3 both entries remained present at
commit (14,713 / 4,801 ms). These runs include initial ARP learning
losses (one of three initial probes returned on each OS).

Debian 13 (`5bdc578`) passed the 10,000-route checks in both modes:
14,228 / 4,666 ms with pinned neighbors and 13,479 / 4,604 ms with
dynamic ARP. One of three initial probes returned during learning.
Both dynamic entries remained present at each commit; the first
post-commit warm-up probe succeeded each time.

```bash
python3 scripts/route-scale-report.py scale.log --evidence-dir "$lab/scale-01" \
  --package-dir "$lab/dev"
```

With Python 3.11+, `--package-dir` uses the first management sample to
identify the build used for the route changes. It checks the CLI version
in the console and both binary hashes against the extracted package.
Both actions must report `verified_package_binaries: true`.

#### Compare Netlink receive buffers

Use `--routes 10000 --dynamic-arp` and a new evidence directory for each
run. Start with `--netlink-buffer default` to measure the unmodified
socket. For comparison, pass `512k`, `1m`, `2m`, `4m` or `8m` instead
of `default`. These are requests in KiB or MiB. Linux reports twice
the requested size including bookkeeping: 1, 2, 4, 8 or 16 MiB respectively.
Replay each run with `--expect-netlink-buffer` and the same mode.

All modes require Linux `pidfd_getfd` (glibc 2.36+) and permission to
inspect the lab child. The five sizes above use `SO_RCVBUFFORCE` with
`CAP_NET_ADMIN` on the disposable VPP route socket before each commit.
No host sysctl is changed.

To compare notification processing with the same receive buffer, use
`--netlink-buffer default --sample-netlink --netlink-batch-size 2048`
and repeat with `256`. Omit `--dynamic-arp` for pinned neighbors.
This sets `linux-nl { nl-batch-size N }` in the disposable VPP. It limits
messages processed per batch, not socket capacity. Replay with
`--expect-netlink-buffer default --expect-netlink-batch-size N` to check
the recorded arguments and `route-startup.conf`. Evaluate socket drops
and route convergence separately.

To vary only the notification delay, keep the batch size at 2,048 and
add `--netlink-batch-delay-ms 50` or `--netlink-batch-delay-ms 1`.
VPP uses `nl-batch-delay-ms` as a wake-up timeout when notifications
remain queued after a batch. A read event can wake the process sooner.
This is not the resynchronization delay or a pause between commits.
Replay with `--expect-netlink-batch-delay-ms 50` or `1` to require an
explicit match in both the arguments and the saved startup file. An
omitted delay does not count as an explicitly tested 50 ms setting.

On Debian 12, six alternating pairs used dynamic ARP, continuous CE
traffic, 10,000 routes, a 425,984-byte receive buffer and 2,048 messages
per batch. All 12 runs passed the three-table and post-convergence probe
checks, but every run failed both `--require-clean-netlink` and
`--require-lossless-traffic`. Shortening the delay did not prevent loss.

| Delay | Socket replacements | Netlink drops (lower bound) | Missing ICMP replies between responses | Max reply interval | Median add / withdraw (ms) |
|---:|---:|---:|---:|---:|---:|
| 50 ms | 12 | 1,231 | 26 | 115.37 ms | 9,313 / 5,603.5 |
| 1 ms | 10 | 1,797 | 20 | 135.96 ms | 9,652 / 5,565.5 |

The ICMP counts exclude six outstanding requests at shutdown for 50 ms
and three for 1 ms. All runs logged polling errors; one 50 ms run also
logged a read error.

On Debian 12, six pairs of 10,000-route runs with pinned neighbors
alternated which batch size ran first. The effective receive buffer was
425,984 bytes throughout the comparison. All 12 runs forwarded after
convergence, but reducing the batch size did not prevent Netlink loss.

| Messages per batch | Clean runs | Socket replacements | Observed drops (lower bound) | Median add / withdraw (ms) |
|---:|---:|---:|---:|---:|
| 2,048 | 4/6 | 2 | 224 | 9,358.5 / 3,681 |
| 256 | 1/6 | 6 | 2,062 | 9,143 / 3,580.5 |

`--require-clean-netlink` grades the whole run. Replacements count
both phases, so a run can contribute twice. The slightly lower median
times at 256 include runs with socket errors.

To test VPP startup settings instead, use `--netlink-buffer vpp-64k`,
`vpp-2m`, `vpp-4m` or `vpp-8m`. The lab writes `linux-nl { nl-rx-buffer-size N }`
in bytes and does not override the socket. Replay checks the saved
`route-startup.conf` against the requested mode. `below_requested_size`
means the effective size before the commit was less than twice
`startup_request_bytes`. A clean run does not guarantee the requested
capacity was granted.

On Debian 12 with `net.core.rmem_max` at 212,992 bytes, a 65,536-byte
startup request yielded 131,072 bytes. Requests for 2 MiB and 8 MiB
both yielded 425,984 bytes, the same as the default. The effective
4 MiB comparison below used `2m`, **not** `vpp-2m`.

For regression checks, add `--require-clean-netlink` to the replay
command. It requires buffer evidence, the same socket inode and zero
drop counters at all four checkpoints (before and after both changes),
and no logged polling or read errors. It catches a replacement between
commits even when both individual deltas are zero. Save stdout and
stderr together. Omit this flag to inspect a failed run. This check
does not cover ARP warm-up loss or events after the final checkpoint.

Compare `netlink.before_bytes` and `after_bytes` with the ARP warm-up
losses. If VPP reopens its socket, `socket_replaced` is true and
`drop_delta` is null: the new counter cannot measure the old socket's
losses. A replacement can also discard the temporary buffer setting.
Older runs lack the `netlink` object; omit `--expect-netlink-buffer` for them.

To observe route sockets during a commit, add `--sample-netlink`
to the selected buffer mode and `--require-netlink-samples` to replay. The lab
reads `/proc/net/netlink` by inode, waiting 1 ms between reads until
the FRR and VPP route checks pass. If the inode disappears, sampling resumes when exactly
one subscribed route socket belongs to the lab VPP. The sampler neither
holds the old socket open nor sets the new buffer size. Sampling adds overhead;
compare runs with the same sampling options.

`netlink.trace.peak_rmem_bytes` is the largest sampled receive allocation.
`sampled_replacements` counts observed inode changes during the commit.
Older logs tracked only the original socket and report `null` here.
`observed_drops` sums the increase from the initial counter and the last
observed count on each new socket. It remains a lower bound even if
`drop_delta` is null. Zero observed drops cannot rule out
loss between reads. Check `max_sample_gap_ms` and `unsampled_tail_ms`
(last sample to commit return). These kernel counts are separate from
lost ICMP probes during ARP recovery.

`netlink.trace` stops at the commit response for comparison with older
runs. `netlink.through_convergence` covers the same start through route
verification. It includes the commit samples, so do not add the two
drop counts. Its `unsampled_tail_ms` ends at route verification.
Use `--require-netlink-followup` to require at least one sample after
each commit as well as samples during the commit. A replacement first
observed after the response may have started before it.

For each sampled inode change, `replacement_windows` records the last
observation of `old_inode` and the first of `new_inode`. `last_old_ms` and
`first_new_ms` are relative to the commit response (negative before,
positive after). If the first sample already sees a new socket, the old
timestamp is `null`. No window is emitted for a change seen only in the
final snapshot. These intervals do not measure forwarding downtime.

Replay of 45 continuous-traffic runs (42 Debian 12, three Debian 13)
found 51 sampled replacements, all on Debian 12. In all 29 additions,
the new socket was visible before the commit response. In all 22
withdrawals, the last old sample preceded the response and the first
new sample followed it. Stopping at the response would miss those 22
transitions. In the six checkpoint runs, the three affected withdrawals
last saw the old socket 237–255 ms before the response and first saw
the new one 1,747–1,773 ms after it (rounded to milliseconds).

Six further pairs of pinned Debian 12 runs collected 3,000 post-commit
samples across 24 changes (24–250 per change). All 12 runs forwarded
after convergence. The clean gate passed 2/6 with the default buffer and
6/6 with an effective 4 MiB. Four default-buffer additions showed a
socket replacement before the response and a polling error in the log.
Only one showed a nonzero drop count (533). Sampling through convergence
found no additional replacements or drops in this series.

In four additional pairs of pinned Debian 12 runs (10,000 routes),
all eight forwarded after convergence. The clean gate passed 2/4 with
the default buffer and 4/4 with an effective 4 MiB. During one default
add, the sampler saw 49 drops on the old socket and resumed on the new
inode after a 2,000.799 ms observation gap. During another run's
withdrawal, the last sample preceded the commit response by 274.335 ms.
It showed zero drops and no replacement, but the post-convergence inode
differed and the log recorded a polling error. Check `socket_replaced`
and the log even when `sampled_replacements` is zero. Observation gaps
do not measure forwarding downtime.

#### Debian 12 buffer comparison

On Debian 12 (`73daaf8`, FRR 8.4.4, VPP 26.10), 12 runs alternated
between the two modes, starting with the default. Each added and withdrew
10,000 routes with dynamic ARP. All 12 passed the post-convergence probes.

| Effective receive buffer | Runs with Netlink errors | Socket replacements | Warm-up probes lost | Median add / withdraw (ms) |
| --- | ---: | ---: | ---: | ---: |
| 425,984 bytes | 2/6 | 2 | 4 | 9,389.5 / 3,559.5 |
| 16 MiB | 0/6 | 0 | 0 | 9,069.5 / 3,651 |

Both replacements occurred during addition. In each case the two dynamic
neighbors were not both present at commit and the third warm-up probe
succeeded. This suggests receive-buffer pressure, but the old sockets'
drop counts were unavailable. The larger buffer is a lab comparison,
not a persistent fix.

On AlmaLinux 10.3 (`73daaf8`, 10,000 routes, dynamic ARP), one run
per mode converged in 14,736 / 5,458 ms (add / withdraw) at 425,984 bytes
and 14,502 / 5,297 ms at 16 MiB. Neither run showed a socket replacement,
an increase in reported drops or a lost post-commit warm-up probe.

#### Sampling during commits

A separate series repeated the 12 alternating Debian 12 runs with
`--sample-netlink`. Each run included addition and withdrawal. All
post-convergence forwarding and withdrawal checks passed.

| Effective buffer | Runs with errors | Socket replacements | Peak sampled allocation (bytes) | Observed Netlink drops | ICMP warm-up losses |
| --- | ---: | ---: | ---: | ---: | ---: |
| 425,984 bytes | 3/6 | 4 | 424,960 | ≥243 | 8 |
| 16 MiB | 0/6 | 0 | 2,209,280 | 0 | 0 |

Three original sockets reached 424,960 bytes and recorded 2, 192 and
49 drops before replacement. The fourth replacement had no observed
drops; the last sample preceded the commit response by 187.813 ms.
The larger buffer accommodated a burst exceeding the default capacity.
This supports receive-buffer pressure as a cause of resynchronization,
but does not establish a minimum buffer size for production.

#### Six-size comparison

In a further 36 sampled Debian 12 runs, each buffer size occupied each
position once across six rounds. Each run added and withdrew 10,000
routes with dynamic ARP on `73daaf8`. All passed the post-convergence
probes. Errors count runs; replacements and losses cover both actions.

| Effective buffer | Runs with errors | Replacements | Observed Netlink drops | ICMP warm-up losses | Median add / withdraw (ms) |
| --- | ---: | ---: | ---: | ---: | ---: |
| 425,984 bytes | 4/6 | 4 | ≥251 | 8 | 9,715 / 3,630 |
| 1 MiB | 2/6 | 2 | ≥156 | 4 | 9,386 / 3,735 |
| 2 MiB | 1/6 | 1 | ≥1,744 | 2 | 9,481 / 3,740 |
| 4 MiB | 0/6 | 0 | 0 | 0 | 9,316.5 / 3,663 |
| 8 MiB | 0/6 | 0 | 0 | 0 | 9,400 / 3,611 |
| 16 MiB | 0/6 | 0 | 0 | 0 | 9,350.5 / 3,619 |

At 1 MiB, two separate runs replaced the socket, one during addition and
one during withdrawal. One logged only a read error. All 1,744 observed
drops at 2 MiB came from a single addition.
The smallest size without errors in this series was 4 MiB effective
(`--netlink-buffer 2m`). Burst sizes varied between runs.

A separate 12 pairs of runs alternated which size ran first. At 2 MiB,
one addition logged `Error reading netlink socket` without a polling
error. VPP replaced the socket and the effective size returned to
425,984 bytes. The first two warm-up probes were lost. The last sample
preceded the commit response by 4.248 seconds, so the original socket's
final drop count is unknown. At 4 MiB, all 12 runs completed without
socket replacement, logged Netlink errors or warm-up loss.

**4 MiB did not prevent every error.** In a later dynamic ARP run with
10,000 routes, the add logged `Error reading netlink socket (fd 20): Out
of memory (-5)`. VPP replaced the socket and the effective buffer fell
from 4,194,304 to 425,984 bytes. The sampled peak was 3,545,600 bytes;
zero sampled drops cannot rule out loss across the 2,001.657 ms gap.
Two of three ARP warm-up probes were lost. The lab reapplied the buffer
before withdrawal. Both phases passed route, Ethernet rewrite and
post-convergence probe checks, but the run failed `--require-clean-netlink`.
The paired pinned run passed that gate.

In 12 subsequent dynamic ARP pairs, alternating which size ran first,
both sizes passed the clean gate in every run. There were no socket
replacements, observed drops or lost warm-up probes. Both sampled peaks
were below the 3,545,600 bytes seen in the failed run above. This series
does not establish a safe minimum buffer size.

| Effective buffer | Clean runs | Peak receive allocation (bytes) | Median add / withdraw (ms) |
|---|---:|---:|---:|
| 4 MiB | 12/12 | 1,967,360 | 9,270.5 / 3,644.5 |
| 8 MiB | 12/12 | 2,278,400 | 9,182 / 3,651 |

#### Debian 12 with pinned neighbors

Six more pairs alternated the order of the default and effective 4 MiB
settings, this time with pinned Linux and VPP neighbors. All 12 runs
passed `--require-pinned-baseline`, the package hash checks and the
post-convergence probes for 10,000 routes. The stricter
`--require-clean-netlink` result differed:

| Effective buffer | Clean runs | Socket replacements | Observed drops | Median add / withdraw (ms) |
| --- | ---: | ---: | ---: | ---: |
| 425,984 bytes | 3/6 | 3 | ≥2,253 | 11,903.5 / 4,645 |
| 4 MiB | 6/6 | 0 | 0 | 11,132.5 / 4,757 |

All three replacements occurred during addition. Two runs logged polling
errors and one logged a read error. Pinning neighbors did not prevent
Netlink loss. The 4 MiB result applies to this lab workload only.

#### AlmaLinux 10.3 with dynamic ARP

On AlmaLinux 10.3 (`73daaf8`, 10,000 routes, dynamic ARP), all six
sampled runs passed without Netlink errors, socket replacements, counter
increases or warm-up losses. Each size was tested once. The peaks below
are the larger of the sampled add and withdrawal allocations in each run;
they do not establish a recommended buffer size.

| Effective buffer | Add / withdraw (ms) | Peak sampled allocation (bytes) |
| --- | ---: | ---: |
| 425,984 bytes | 14,815 / 5,634 | 297,600 |
| 1 MiB | 15,543 / 6,247 | 192,960 |
| 2 MiB | 16,123 / 5,354 | 706,560 |
| 4 MiB | 15,930 / 5,758 | 308,160 |
| 8 MiB | 14,250 / 5,908 | 802,560 |
| 16 MiB | 15,515 / 5,632 | 316,800 |

#### Earlier scale and throughput results

On a four-vCPU Debian 13 VM (FRR 10.3, VPP 26.10, development build `97cc416`), the following single runs passed:

| Routes | Add to both tables | Withdraw from both tables |
| ---: | ---: | ---: |
| 100 | 275 ms | 197 ms |
| 1,000 | 1,347 ms | 561 ms |
| 10,000 | 12,319 ms | 4,219 ms |

10,000 is the largest batch tested. In a separate run, iperf3 measured 2,950.05 and 2,547.36 Mbit/s across virtual links. The largest reply gaps during daemon, FRR and VPP restarts were 32.02, 35.93 and 1,420.03 ms respectively. Only the VPP restart lost probes (58). After recovery, 12 configuration changes completed with 3,100/3,100 replies, 20 descriptors and five sockets at each sample. These figures describe the VM, not physical port capacity.

On Debian 12 with FRR 8.4.4, the same development build added and withdrew 1,000 routes in 1,049 and 566 ms. TCP measured 3,352.74 and 2,779.57 Mbit/s. The maximum reply gaps were 35.96, 35.95 and 1,316.09 ms respectively, with 54 probes lost during VPP restart. After recovery all 3,100 probes succeeded across 12 configuration changes.

On AlmaLinux 10.3 (FRR 10.6.1, VPP 26.10, SELinux enforcing), `97cc416`
added and withdrew 1,000 routes in 1,494 and 644 ms. TCP measured 3,148.55
and 2,964.14 Mbit/s without retransmits. The reply gaps were 25.34, 26.99
and 1,093 ms; only the VPP restart lost probes (51). All 3,100 probes
succeeded across 12 subsequent changes. Use `--iperf-root` for an extracted
iperf3 RPM tree with dependencies under `usr/lib64`.

In a separate run, the switch from the extracted v0.20.0 EL10 RPM to
`97cc416` and restoration took 324 and 377 ms respectively (400/400 replies).

On Debian 12, switching from the extracted v0.20.0 DEB to the `0b65851`
daemon and restoring the old release took 716 and 652 ms (400/400 replies).

### Test etcd partitions with bidirectional traffic

Run the following on an isolated Debian test host with the same prerequisites
as the IPv4 gateway lab. Use an extracted etcd binary outside `/tmp` and
a fresh evidence directory. No external cluster is contacted.

```bash
sudo unshare -nm --propagation private -pf --kill-child --mount-proc \
  python3 -u scripts/ha-lab.py "$lab/dev" --quorum --etcd "$lab/usr/bin/etcd" \
  --evidence-dir "$lab/quorum-01" >"$lab/quorum.log" 2>&1
sudo python3 scripts/ha-report.py "$lab/quorum-01" --quorum --package-dir "$lab/dev"
```

Three etcd members run in distinct network namespaces. The test blocks
peer replication on TCP 2380 while keeping client connections available.
It waits for stable member health before writing. Both routers must
observe version 2 with one member isolated. Without a majority the commit
must fail; after healing, the same running revision must remain and a new
commit must produce version 3. The two ICMP streams use the VRRP VIP
outbound and the original master's real address on the return side.
The master must stay put. This tests datastore partitions separately from
router failure.

### Test IPv4 gateway failover

Use the development build, `vrrpd`, `tc`, `bridge` and an etcd executable
outside the isolated mount points. The example observes **each** phase for
ten minutes. The default of five seconds is a smoke test.

For the one-second forwarding target, add `--interval-ms 200` to
`ha-lab.py` and `--require-one-second` to `ha-report.py`. Check the
running advertisement interval on both routers and the rejoined node.
From `8729d56`, when any group explicitly advertises at less than one
second, routerd reads FRR VRRP status every 500 ms rather than every
five seconds. This changes how soon a role is displayed, not the VRRP
election. `status_ms` also includes the lab's 500 ms polling interval.

```bash
sudo unshare -nm --propagation private -pf --kill-child --mount-proc \
  python3 -u scripts/ha-lab.py "$lab/dev" --etcd /usr/bin/etcd --hold 600 \
  --evidence-dir "$lab/ha-01" >"$lab/ha-01.log" 2>&1
sudo python3 scripts/ha-report.py "$lab/ha-01" --min-hold 600 \
  --log "$lab/ha-01.log" --package-dir "$lab/dev"
```

Choose a new directory outside the private mounts and save the console
output separately. The optional `--evidence-dir` stores the etcd version
and log, `events.json` and `udp.csv.gz` (monotonic seconds, sequence and
forwarding node). Each node has its own build metadata, daemon log and
compressed Prometheus scrapes paired with Web status. The returning node
uses a separate `-rejoin` directory. The files are private to root; the
offline report can also run on a copy readable by the operator.

With Python 3.11+, `--package-dir` compares the CLI and daemon SHA256
from both routers and the returning router against the supplied build.
It checks the node and phase directories and the package path in each
scrape. Look for `verified_package_binaries: true`.

`--min-hold 600` requires at least ten minutes in each phase. `--log`
compares the two recovery times and the `PASS HA` packet counts with the
saved evidence. The report recalculates the takeover gap,
rejects pauses of one second or more outside takeover and checks both
observation windows for role, sync, configuration version and matching
Prometheus values. Each sample must show one observed VRRP group and two
consistent LCP pairs. Missing or duplicate required metrics, repeated
timestamps and polling gaps over ten seconds fail the report.
`status_samples` counts the checks by node and phase.
The etcd watch may catch up just after the takeover commit; the
survivor's final revision must match both nodes after rejoin.

Replay requires matching configuration versions and revisions on the
master and backup within one second before failure. The survivor's first
healthy master sample must be within one second before the recorded
recovery event and retain the previous configuration version. The next
commit must advance both `previous_version` and `previous_revision`.
After rejoin, each Web revision must match the corresponding Prometheus
sample. All three `5bdc578` runs advanced from version 2, revision 10
to version 3, revision 14 and passed the binary checks.

The lab creates two isolated FRR/VPP routers with separate real addresses
and a single disposable etcd member. It verifies a replicated commit, kills
the master namespace, commits on the surviving router, then rejoins the
failed node with empty local state. It checks roles, shared revisions, LCP,
fresh ARP resolution and removal of the virtual MAC and ARP filters.

`failover_ms` measures the time until the first numbered UDP packet from
the surviving router reaches the external LAN. Probes are sent every 50 ms.
The targets are five seconds for forwarding and fifteen seconds for
`status_ms` (observed master and healthy synchronization). During both
observation windows, each status sample must pass and every probe after the
first recovered packet must arrive in order without gaps or duplicates.
The bridge suppresses unknown unicast flooding towards the routers so the
standby cannot receive flooded frames before it advertises the virtual MAC.
Both ports accept that MAC in VPP; the test relies on switch MAC learning.
It does not cover an etcd quorum failure, network partition or return traffic.

On Debian 12 with FRR 8.4.4, VPP 26.10 and etcd 3.4.23, `5bdc578`
restored forwarding in 2,805 ms and reported a healthy master in 3,013 ms.
The replay counted 24,041 received probes and 55 missing only at takeover.
It verified 121 samples on the survivor during the outage and 121 per
node after rejoin, each phase lasting ten minutes. Both routers finished
at revision 14 and configuration version 3. The daemon installed and
removed the virtual MAC and ARP filters automatically.

On AlmaLinux 10.3 with FRR 10.6.1, VPP 26.10 and etcd 3.4.23, the
`0b65851` daemon restored forwarding in 2,812 ms. With ten minutes each
for the outage and rejoin, 24,067 probes arrived and 55 were missing.
Both nodes reported revision 14, configuration version 3, healthy sync and
two consistent LCP pairs after rejoin. Both removed the virtual MAC and
ARP filters. This run predates the separate `status_ms` measurement.

Repeating on AlmaLinux 10.3 with `5bdc578` gave 2,999 ms to forwarding
and 3,523 ms to healthy master status. Replay verified 24,076 received
probes, 59 missing only at takeover, 121 status checks during the outage
and 121 on each node after rejoin. Both ten-minute windows ended at
revision 14 and configuration version 3.

On Debian 13 with FRR 10.3, VPP 26.10 and etcd 3.5.16, `0b65851`
restored forwarding in 3,664 ms and reported a healthy master in 8,021 ms.
Over both ten-minute windows, 24,143 probes arrived. The only sequence
gap was at takeover (73 missing). Both nodes finished on revision 14,
configuration version 3, with healthy sync. Filter and MAC removal passed.

Repeating on Debian 13 with `5bdc578` gave 3,120 ms to forwarding and
3,519 ms to healthy master status. Replay verified 24,055 received probes
and 62 missing only at takeover. Each ten-minute window contained 121
samples per active router: 121 during the outage and 242 after rejoin.
