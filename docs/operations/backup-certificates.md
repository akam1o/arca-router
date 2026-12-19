# Configuration backups and certificates (v1.5 development)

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

Restore replaces the entire candidate, including pending edits. Use `commit`
only after checking management reachability and arranging console access.
Use `discard-changes` to abandon the candidate. There is no automatic
rollback timer. `arca show configuration` displays the running configuration;
in configuration mode, use `run show configuration` to see the running
configuration and `show` or `show configuration` to see the candidate.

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
