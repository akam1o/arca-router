# Change, recover and upgrade a router

English | [日本語](maintenance.ja.md)

## Which configuration wins?

The packaged service reads `/etc/arca-router/hardware.yaml` for port mapping. Its default SQLite datastore is `/var/lib/arca-router/config.db`. If a running configuration exists, startup reapplies it to VPP and FRR. Only an empty datastore bootstraps from `/etc/arca-router/arca-router.conf`. Editing the generated `/etc/frr/frr.conf` is not persistent.

## Review a change

Run `arca` from the shell, then enter these commands interactively. Stop if the diff includes unexpected changes or validation fails.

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

## Restore a file or a revision

Start `arca` in the backup directory. Restore replaces the entire candidate, including pending edits. To use history instead, inspect `arca show configuration rollback 1` from the shell and substitute `restore configuration rollback 1` for the file restore below.

```text
configure
restore configuration before.conf
show | compare
commit check
commit comment "Restore known good configuration" and-quit
```

## Upgrade to v0.18.x

1. Direct upgrades support v0.10.x through v0.17.x. For older versions, first upgrade to v0.11.x. Schedule a forwarding interruption and have console access. If a legacy profile uses `linux-htb` or `linux-htb-ef`, rename the map or meet the [new scheduler requirements](../configuration/advanced.md#qos) before upgrading.
2. After backup, install arca-router. If still on VPP 24.10, upgrade VPP to 26.10 in the same step.
    - Debian: follow the [package upgrade instructions](../compatibility.md) to switch from `fdio/2410` to `fdio/2610` and keep `startup.conf`.
    - EL10: prepare the [patched RPMs](../setup-rhel10.md).
3. Restart VPP and arca-routerd. Compare `arca show lcp`, `arca show routes`, neighbor state and end-to-end connectivity with the baseline.
4. If package compatibility blocks startup, restore the previous matched package set and settings. Check datastore schema compatibility before starting an older daemon. A configuration rollback alone cannot change the VPP API version.
