# Configuration backups and certificates

English | [日本語](backup-certificates.ja.md)

## Running configuration generations

Use a dedicated local directory per router, owned by the CLI user. Backups
contain **plaintext secrets**. Restrict access to the directory and its
parents. Keep a separate off-host copy and a [SQLite snapshot](maintenance.md)
for history and database recovery. The configuration export excludes external
files such as keys and hardware mappings.

```sh
install -d -m 0700 "$HOME/router-backups"
arca backup configuration managed "$HOME/router-backups" retain 30
arca show system configuration backups "$HOME/router-backups"
arca show system configuration backups "$HOME/router-backups" verify <id>
arca show system configuration backups "$HOME/router-backups" diff <id>
```

Replace `<id>` with the complete filename from the newest-first list. The
CLI always saves running configuration, even in configuration mode. Files
are `0600`. Verification checks the SHA256 in the name and validates the
configuration. This detects accidental damage; anyone with write access
could also replace the checksum. A new generation must pass verification
before pruning. If an older file fails verification, pruning stops and the
command reports an error. List and verify work offline. Diff shows changes
from running to backup; redaction can hide changes to secret values.

In an interactive `arca` session, use an absolute directory path:

```text
configure
restore configuration managed <dir> <id>
run show configuration
compare
commit check
```

Restore replaces the entire candidate, including pending edits. Check management
reachability and arrange console access before applying it.
Use `discard-changes` to abandon the candidate before applying it.
`arca show configuration` displays the running configuration;
in configuration mode, use `run show configuration` to see the running
configuration and `show` or `show configuration` to see the candidate.

### Apply with a deadline (confirmed commit)

With persistent SQLite and the current configuration in commit history, run
these commands after `commit check`:

```text
commit confirmed 5
show system commit
run show interfaces
run show route
run show configuration | match bgp | count
```

Verify management access from another terminal. To keep the change, enter
`commit` alone in configuration mode before the deadline. Check `show system commit`
again to verify confirmation. The timeout is 1–65535 minutes (default 10).
`commit check` leaves the timer active. Confirmation requires the lock and a
clean candidate. Further commits and manual rollback are blocked while pending.
etcd and NETCONF confirmed-commit are unsupported.

The daemon retains the UTC deadline across CLI disconnects and daemon restarts.
If the deadline passes during downtime, startup restores the previous configuration.
A stale session lock after an abrupt disconnect does not block automatic rollback.
After rollback, save any candidate edits separately before using `discard-changes`
to resync. If confirmation remains pending past the deadline, check daemon logs;
the daemon retries failed apply or persistence operations. Wait for confirmation
or rollback before downgrading: older versions cannot preserve the timer.

In the interactive CLI, `show configuration | display set | except description`
omits description lines. `match` and `except` accept Go regular expressions;
double-quote expressions containing spaces or `|`. Put `display set` first and
`count` last. Use `show | compare` for the diff. Running output masks secrets;
the candidate may contain sensitive values.

In configuration mode, `run show` accepts every operational show command, such
as `run show bgp summary`. `run ping 192.0.2.1` and `run traceroute 192.0.2.1` execute
on the CLI host (Debian `iputils-ping` and `traceroute`, 35-second limit).
Substitute a real destination IP. `ping` and `traceroute` also work directly in
operational mode. Use Tab for completion, or type `?` after `run` or `commit` to
list what may follow.

### Stage a previous revision

`rollback 1` replaces the entire candidate with the previous revision and
leaves the running configuration unchanged until `commit`. Save any outstanding
edits first. **Up to v1.7, `rollback 1` applied immediately;** `rollback load 1`
from those versions is still accepted and does the same as `rollback 1`.
History offsets start at 0 for the current revision and go up to 999.

```text
configure
show system commit
rollback 1
show | compare
commit check
```

Use `rollback 0` to discard edits and reload the running configuration. It
leaves any confirmation timer active. To apply the candidate, follow the
deadline procedure above. For a changed candidate, `commit check` checks the
latest rollback archive and warns about risks such as address changes,
disabling an interface or removing a static route. Verify access independently
from the management host.

With both CLI and daemon at v1.5.2 or later, the daemon discards interactive
candidates and releases their locks when it detects the end of the associated
gRPC connection. A broken SSH path can leave the CLI process running. Pending
confirmations survive disconnects. Check `show system commit` and the running
configuration on reconnect. The CLI does not automatically repeat failed commands.

#### Management recovery test

On a disposable Debian lab VM with the readiness test dependencies, extract
the matching development DEB into `pkg`. Run from the source tree:

```bash
sudo timeout 250 unshare -nm --propagation private -pf --kill-child --mount-proc \
  python3 -u scripts/management-recovery-lab.py pkg
```

The test uses private VPP and FRR processes and an isolated NETCONF listener.
It removes the return route to the SSH client using `commit confirmed 1`,
checks the loss of access, restarts VPP during the confirmation window and
holds FRR offline until the first rollback attempt fails. After restarting
FRR, verify a new NETCONF `get-config` and compare the test route in running
configuration, SQLite, zebra, Linux and VPP. A recorded rollback alone cannot
establish reachability. The probe includes SSH negotiation and retries.

The second test adds a temporary IPv4 address and holds VPP offline through
the deadline. Confirmation stays pending after the first failure. After VPP
restarts, the temporary address must disappear from running configuration,
Linux and VPP, and management access must recover.

Both tests passed on the `1.5.2~dev-1` amd64 packages on 2026-12-20 JST.
Times below are observations from the final run on each OS, measured from
the start of the FRR restart. They do not establish a recovery time guarantee.

| OS | Pending state cleared | NETCONF and route verification complete |
|---|---:|---:|
| Debian 12 | 1.24 s | 10.88 s |
| Debian 13 | 1.00 s | 2.23 s |

An earlier Debian 12 SSH attempt immediately after rollback timed out.
The lock test killed
the CLI process. It did not measure release time when SSH traffic stops but
the CLI process stays alive.

#### Follow-up with the v1.5.2 release packages

The lab mistook leftover `.vty` files for live listeners and started staticd
before zebra was ready. With regular commits, `show zebra client` first
showed staticd 10.02–10.06 s after FRR launch on Debian 12 and 1.05–1.10 s
on Debian 13 (two runs each). This matches the first reconnect delays in
[FRR 8.4.4](https://github.com/FRRouting/frr/blob/frr-8.4.4/lib/zclient.c)
and [10.3](https://github.com/FRRouting/frr/blob/frr-10.3/lib/zclient.c).

The lab now waits for live VTY listeners and a reply from zebra. Append
`--route-cycles 5` to the command above to substitute five withdrawal,
restart and regular commit cycles for the expiry tests. Each timestamp
reports milliseconds from FRR launch to observation. The NETCONF probe
starts after route and adjacency checks, so it cannot pinpoint the earliest
return of connectivity.

Using unchanged v1.5.2 release packages, NETCONF verification took
582.7–593.7 ms on Debian 12 and 457.5–501.5 ms on Debian 13 (five runs each).
Only the lab startup sequence changed. Recovery under production systemd
supervision remains unmeasured.

In one repeat of the original expiry test per OS, pending confirmation
cleared 1.26 / 1.23 s after FRR launch on Debian 12 / 13. NETCONF and route
verification finished at 1.47 / 1.42 s. Both systems also completed rollback
and recovered management access after VPP was offline at expiry.

In the same isolated setup we ran `recovery-load-lab.py` with
`--cycles 5 --period 10 --receive-buffer 4194304 --check-recovery-metrics`
and one separate `readiness-lab.py --restarts --router-links` run per OS.

| Maximum observed (ms) | Debian 12 | Debian 13 | Target ceiling |
|---|---:|---:|---:|
| API stall detection | 71.88 | 50.86 | 100 |
| Kill request to exit log for the matching PID | 14.62 | 18.84 | 100 |
| Before API socket replacement to replay confirmation | 259.73 | 233.71 | 500 |
| UDP receive gap under load | 685.65 | 626.62 | 1,000 |
| Ping reply gap during planned VPP restart | 668.01 | 603.35 | 1,000 |

Detection and replay times are upper bounds including observation overhead.
`--replay --require-targets` checks `exit_detection_upper_ms` for new captures.
Older captures lack this measurement. Normal windows had zero UDP losses;
including fault windows, 30,770 / 28,339 datagrams were missing. Planned
VPP restarts lost 27 / 24 ping replies. FRR and routerd restarts lost none.

### Optional daily schedule

The package provides examples for the default Unix socket. Inspect the
units before enabling them. The service runs as `arca-router` and retains
30 generations in `/var/lib/arca-router-backups`. Use the same account to
inspect or restore them. For TCP/mTLS, provide the appropriate CLI connection
flags and adjust the service's network restrictions first.

```sh
sudo install -m 0644 /usr/share/arca-router/examples/arca-backup.service /usr/share/arca-router/examples/arca-backup.timer /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl start arca-backup.service
sudo systemctl enable --now arca-backup.timer
sudo journalctl -u arca-backup.service
```

## Rotate a gRPC server certificate

`show security certificates` lists certificates in a **local file**. Import
checks key permissions (`0600`), key match, validity, chain, server usage and
DNS name or IP. Run as the daemon account in a private directory. Use the
actual server name and server trust roots. Import creates a new `0600` file
and refuses to overwrite it.

```sh
arca show security certificates chain.pem detail
arca request security certificate import chain.pem key.pem server-ca.pem router.example.org next.pem
arca show security certificates next.pem detail
```

For initial setup, move `next.pem` to `active.pem`. Add these options to
the existing mTLS listener and restart once, retaining the existing
`--grpc-listen`, `--grpc-client-ca` and `--grpc-client-role` settings:

```text
--grpc-tls-cert=/etc/arca-router/tls/active.pem
--grpc-tls-key=/etc/arca-router/tls/active.pem
--grpc-server-ca=/etc/arca-router/tls/server-ca.pem
--grpc-server-name=router.example.org
```

For renewal, stage another `next.pem` and keep a private copy of the last
working bundle. Run `mv -T next.pem active.pem` within the same directory.
The daemon checks for replacement every 10 seconds. New handshakes use the
verified identity. Existing connections stay open. Invalid replacements leave
the last good identity in memory. Restore the working file before restarting:
startup rejects invalid bundles. Check a fresh client connection after rotation.
Client CA and etcd credentials still require a restart.

With Prometheus enabled, `arca_router_grpc_certificate_not_after_seconds`
reports active leaf expiry in Unix seconds for TCP listeners.
`arca_router_grpc_certificate_reload_failed` is present only with rotation
enabled. The optional rules warn at 30 days remaining (including expired
certificates) and report a failed reload as critical after one minute.

## Validation

On Debian 12 and 13 amd64 with VPP 26.10, `scripts/backup-certificate-lab.py`
tested development DEBs in private namespaces. Three exports retained two
generations. Verification, diff, candidate restore and `commit check` passed.
Fresh mTLS connections saw the original certificate after a malformed update
and the new certificate after a valid replacement. The daemon stayed up.
`promtool` tested both new rules and `systemd-analyze verify` checked the
example units. The daily schedule was not activated.
