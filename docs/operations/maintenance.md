# Change, recover and upgrade a router

English | [日本語](maintenance.ja.md)

## Which configuration wins?

The packaged service reads `/etc/arca-router/hardware.yaml` for port mapping. Its default SQLite datastore is `/var/lib/arca-router/config.db`. If a running configuration exists, startup reapplies it to VPP and FRR. Only an empty datastore bootstraps from `/etc/arca-router/arca-router.conf`. Editing the generated `/etc/frr/frr.conf` is not persistent.

## Collect local diagnostics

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

Resolve preflight errors first. Also save `hardware.yaml`, VPP startup settings, FRR daemon settings and the previous packages off the router. The configuration export does not include those files. For managed configuration generations and gRPC certificate rotation, see [Configuration backups and certificates](backup-certificates.md).

### Save the SQLite database

**Before upgrading from schema 1 or 2 (v1.5.x or earlier) to v1.6.0 or later**, read the [first-start procedure](#sqlite-startup).
Startup upgrades the file format to schema 3 and enables retention of 100 revisions by default.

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
The script checks the standalone snapshot's integrity, schema (1, 2 or 3)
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

To stage an independent offline copy for restore:

```bash
sudo python3 scripts/backup-sqlite.py --restore "$dest/manifest.json" "$dest/config.db" "$dest/restored.db"
```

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

<a id="sqlite-startup"></a>
### First SQLite startup with schema 3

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

### Inspect SQLite storage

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

### Configure SQLite history retention (schema 3)

In schema 3, configure retention with:

```text
set system configuration-database max-configurations 100
```

Older binaries (v1.5.x and earlier) cannot parse this setting; keep a compatible export before testing a downgrade.
Likewise, v1.7.x and earlier cannot parse a configuration committed by v1.8.0 or later, which stores the [Junos MX statement hierarchy](https://github.com/akam1o/arca-router/blob/main/SPEC.md#syntax-compatibility). Restore the pre-upgrade backup to downgrade.
`--datastore-max-configurations` overrides the running configuration, which overrides the default of 100. Values `1`–`10000` include the current revision; `0` disables pruning. Back up before lowering the limit: raising it later cannot recover deleted revisions. Audit records are separate. An outstanding confirmed commit suspends pruning.

### Check feature prerequisites

For a core router, run the target CLI's `arca check upgrade` against the
running daemon. It lists manual checks based on the current configuration:
verify `isisd=yes` for IS-IS and `ldpd=yes` for LDP in `/etc/frr/daemons`.
For MPLS, check the target VPP build records for the
[last-label withdrawal fix](compatibility.md#mpls-prerequisite).
The `26.10` version string cannot identify the backport. For SR-MPLS,
check `vppctl show plugins` for `srmpls_plugin.so` on the staged router.
The CLI does not inspect remote files or clear these warnings automatically.

For large route changes, review [Netlink buffer sizing](../getting-started/vpp-setup-debian.md#netlink-buffer-sizing).
Local preflight warns below `net.core.rmem_max=8388608`. It cannot verify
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

## Upgrade a v1.x router

v1.6.0 and later use SQLite schema 3 and VPP 26.10. Documented `set` syntax
and NETCONF configuration XML remain backward-compatible within v1.x.

1. Review [Compatibility and Upgrade Policy](compatibility.md) for supported direct upgrade sources. For v0.9.x or older, first upgrade to v0.11.x. Schedule a forwarding interruption and have console access. If a legacy profile uses `linux-htb` or `linux-htb-ef`, rename the map or meet the [scheduler requirements](../configuration/advanced.md#qos) before upgrading.
2. Back up the running configuration and SQLite database. If upgrading from v1.5.x or earlier, follow [First SQLite startup with schema 3](#sqlite-startup).
3. Install arca-router. If still on VPP 24.10, upgrade VPP to 26.10 in the same step by following the [package upgrade instructions](compatibility.md) to switch from `fdio/2410` to `fdio/2610` and keep `startup.conf`.
4. Restart VPP and `arca-routerd`. Compare `arca show lcp`, `arca show routes`, `arca show system database`, neighbor state and end-to-end connectivity with the baseline.
5. If package compatibility blocks startup, restore the previous matched package set and settings. Check datastore schema compatibility before starting an older daemon. A configuration rollback alone cannot change the VPP API version or downgrade SQLite schema 3.

## Verify published packages

From the repository checkout with Python 3.11+, Git and authenticated `gh`:

```bash
git fetch origin tag v1.8.2
python3 scripts/verify-release.py v1.8.2 --pr 49
```

Use the stable tag and its merged PR number. The verifier checks the
annotated tag, merge commit and publication status. It downloads the release
packages and `SHA256SUMS` temporarily, checks GitHub's sizes and digests and
requires matching SHA256 entries. Keep the output for the maintenance record.
Verify the copy you install against the same hash.

## Lab procedures and measurements

Repeatable lab procedures and test measurements (package upgrade guests, recovery timing, dual-stack BGP scale, SQLite storage benchmarks, static route scale, etcd partitions, and IPv4 failover) are documented separately in [Scale, recovery and upgrade labs](../development/scale-and-recovery-labs.md).
