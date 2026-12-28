# arca-router Security Model

English | [日本語](security-model.ja.md)

## Overview

This document defines the execution privileges, Linux capabilities, file permissions, and security boundaries of arca-router. The goal is to grant only the minimum privileges needed for VPP and FRR integration while keeping the attack surface small.

Key security controls include:

- Dedicated unprivileged service user (`arca-router`) with systemd sandboxing and minimal Linux capabilities
- NETCONF/SSH authentication (Argon2id password hashing and SSH public keys)
- Role-based access control (`admin`, `operator`, `read-only`) across NETCONF, remote gRPC, and Web API
- Remote gRPC transport security (TLS, optional mTLS client certificate identity and role mapping)
- Per-IP and per-user rate limiting and structured audit logging

## 1. Execution Privilege Model

### 1.1 Service User (`arca-routerd`)

`arca-routerd` runs as a dedicated system user rather than `root`:

| Setting | Value | Purpose |
|---|---|---|
| Service user | `arca-router` | Avoid running the daemon as `root` |
| Primary group | `arca-router` | Own state files, runtime socket, and configuration access |
| Supplementary groups | `vpp`, `frrvty`, `frr` | Access VPP Binary API, FRR `vtysh`, and `/etc/frr/frr.conf` |
| Home / state directory | `/var/lib/arca-router` | Datastore and persistent state |

The Debian package `postinstall` script creates the `arca-router` user, adds it to `vpp`, `frrvty`, and `frr`, configures `/etc/frr` (`0770 frr:frr`) and `/etc/frr/frr.conf` (`0660 frr:frr`), and disables VPP's `vrrp_plugin.so` in `/etc/vpp/startup.conf` so FRR `vrrpd` receives VRRP advertisements.

### 1.2 Privileged Operations and Linux Capabilities

Instead of running as `root`, the packaged systemd unit ([build/systemd/arca-routerd.service](../../build/systemd/arca-routerd.service)) grants only the required capabilities via `AmbientCapabilities` and `CapabilityBoundingSet`:

| Operation | Required privilege | Reason |
|---|---|---|
| VPP API socket (`/run/vpp/api.sock`) | `vpp` group | Connect to VPP Binary API |
| FRR apply (`frr-reload.py` / `vtysh`) | `frrvty` group | Validate and reload FRR configuration |
| FRR config write (`/etc/frr/frr.conf`) | `frr` group + `/etc/frr` write | Atomic write of generated FRR configuration |
| LCP / VRRP macvlan / kernel route operations | `CAP_NET_ADMIN` | Netlink, TAP, macvlan, and kernel routing table management |
| NETCONF (830/TCP) and optional SNMP (161/UDP) | `CAP_NET_BIND_SERVICE` | Bind privileged ports |

Systemd hardening enabled in the unit file:

- `NoNewPrivileges=true`
- `PrivateTmp=true`
- `ProtectSystem=strict`
- `ProtectHome=true`
- `ReadWritePaths=/var/lib/arca-router /run/arca-router /var/log/arca-router /etc/frr`

## 2. File and Socket Permissions

### 2.1 Configuration and VPP/FRR Resources

| Path | Owner:Group | Mode | Purpose |
|---|---|---|---|
| `/etc/arca-router/arca-router.conf` | `root:arca-router` | `0640` | Bootstrap configuration (may contain secrets) |
| `/etc/arca-router/hardware.yaml` | `root:arca-router` | `0640` | Port and NIC mapping |
| `/etc/frr/` | `frr:frr` | `0770` | Directory for atomic FRR config replacement |
| `/etc/frr/frr.conf` | `frr:frr` | `0660` | Generated FRR configuration |
| `/run/vpp/api.sock` | `root:vpp` | `0660` | VPP Binary API socket (`unix { api-segment { gid vpp } }`) |

### 2.2 Runtime Directories and Management Sockets

| Path | Owner:Group | Mode | Purpose |
|---|---|---|---|
| `/var/lib/arca-router` | `arca-router:arca-router` | `0750` | Datastore and persistent state |
| `/run/arca-router` | `arca-router:arca-router` | `0750` | Runtime directory |
| `/run/arca-router/routerd.sock` | `arca-router:arca-router` | `0660` | Local Unix socket for `arca` CLI (add operators to `arca-router` group) |
| `/var/log/arca-router` | `arca-router:arca-router` | `0750` | Log directory |

For remote gRPC access (`--grpc-listen` with `--grpc-tls-cert` and `--grpc-tls-key`), the server TLS private key must have mode `0600` or daemon startup fails. Add `--grpc-client-ca` to enforce mTLS, `--grpc-client-identity` to restrict accepted client certificate identities (URI, CN, DNS SAN, or email SAN), and `--grpc-client-role` to map identities to `read-only`, `operator`, or `admin`.

## 3. Trust Boundaries and Mitigations

| Attack surface | Risk | Mitigation |
|---|---|---|
| Configuration files | Unauthorized routing changes or secret exposure | Restricted ownership/permissions (`0640`), strict config validation |
| VPP API socket | Unauthorized dataplane modification | Restricted to `vpp` group (`0660`) |
| FRR configuration | Route hijacking | Write access limited to `frr` group, atomic writes, `vtysh --dryrun` validation |
| `arca-routerd` process | Privilege escalation | Unprivileged user, bounded capabilities, systemd sandboxing |
| NETCONF / remote APIs | Brute force, unauthorized changes, DoS | Argon2id / SSH keys, mTLS / bearer token hashing, RBAC, rate limiting, audit logging |

## 4. Management Authentication, RBAC, Rate Limiting, and Audit

- **NETCONF authentication**: Supports Argon2id password hashes (16-byte random salt) and OpenSSH public keys (RSA, ECDSA, Ed25519). See [SSH Host Key Management](key-management.md).
- **RBAC**: Enforces `read-only` (`get`, `get-config`), `operator` (configuration edits, `lock`/`unlock`, `commit`), and `admin` (all operations including `kill-session` and audit export). See [RBAC Guide](rbac-guide.md).
- **Rate limiting**: Applies token-bucket limits per IP (default 10 req/s via `set security rate-limit per-ip`) and per user (default 20 req/s via `set security rate-limit per-user`).
- **Audit logging**: Records authentication successes/failures, RBAC denials, lock operations, and configuration commits via structured logging (`slog`) and datastore-backed audit records.

## 5. Security Audit and Troubleshooting

Run the repository audit script on an installed router or lab host to verify the systemd unit, daemon user, capabilities, configuration permissions, VPP socket, and FRR backend permissions:

```bash
make security-audit
```

The script lives at [`scripts/security-audit.sh`](../../scripts/security-audit.sh) and accepts overrides via `ARCA_SECURITY_UNIT`, `ARCA_SECURITY_USER`, and `ARCA_VPP_SOCKET`.

Common permission issues:

- **`VPP socket permission denied`**: Ensure `arca-router` is in the `vpp` group and `/etc/vpp/startup.conf` sets `unix { api-segment { gid vpp } }`, then restart VPP.
- **`vtysh` permission denied / `FRR config not writable`**: Ensure `arca-router` is in `frrvty` and `frr`, `/etc/frr` is `0770 frr:frr`, `frr-pythontools` is installed, and required daemons (`bgpd`, `ospfd`, `ospf6d`, `vrrpd`, `bfdd`) are enabled in `/etc/frr/daemons`. Reinstalling the DEB reapplies group membership and stat overrides.
- **`operation not permitted` on LCP creation**: Verify `AmbientCapabilities=CAP_NET_ADMIN` in `systemctl show arca-routerd | grep Capabilities`.

## References

- [RBAC Guide](rbac-guide.md)
- [SSH Host Key Management](key-management.md)
- [Management access and monitoring](access.md)
- [Policy Options Guide](../configuration/policy-options-guide.md)
- [RFC 6241 - NETCONF Protocol](https://datatracker.ietf.org/doc/html/rfc6241)
