# arca-router

[![Build and Test](https://github.com/akam1o/arca-router/actions/workflows/build.yml/badge.svg?branch=main)](https://github.com/akam1o/arca-router/actions/workflows/build.yml)
[![Release](https://github.com/akam1o/arca-router/actions/workflows/release.yml/badge.svg)](https://github.com/akam1o/arca-router/actions/workflows/release.yml)

English | [日本語](README.ja.md)

**High-Performance Software Router with Junos-like Configuration**

arca-router is a software router with Junos-compatible configuration syntax, powered by VPP (Vector Packet Processing) and FRR (Free Range Routing) for dynamic routing protocols.

---

## Status

arca-router v0.12.x moves the dataplane to the VPP 26.10 release series, following v0.11.x, the first release line validated on real Debian 12 and Debian 13 hosts. This README
describes the current unified daemon path; detailed release history is kept in
[`CHANGELOG.md`](CHANGELOG.md), and future scope is tracked in
[`ROADMAP.md`](ROADMAP.md).

Current capabilities:

- Unified `arca-routerd` process for VPP, FRR, NETCONF, and gRPC
- Junos-like `set` configuration syntax with a thin `arca` client
- Struct-first configuration model with diff-based 2-phase commit and rollback
- FRR apply through a generated `/etc/frr/frr.conf` and `frr-reload.py`, with BGP soft refresh after BGP/policy changes
- Persisted configuration re-applied to VPP and FRR at daemon startup, so VPP restarts and reboots recover interfaces, addresses, LCP pairs, and routes
- Management services (NETCONF, Prometheus metrics, Web UI, SNMP) follow `system services` / `security netconf` on every commit without a daemon restart
- `avf`, `rdma`, and `af_packet` interface drivers (`avf` uses VPP's `iavf` device driver)
- VPP 26.10 support with Go binapi generated from the VPP 26.10 API files
- v0.11 lab validation on Debian 12 (FRR 8.4.4) and Debian 13 (FRR 10.3): eBGP v4/v6 with policy, OSPFv2/OSPFv3, BFD, VRRP, VRF, MPLS, restart recovery, NETCONF, gRPC mTLS, Web/API RBAC, SNMP, and Prometheus
- v0.6-v0.8 config and observability foundations for clustering, VRRP, MPLS, routing instances, QoS, IPv6 parity, BFD, EVPN/VXLAN, streaming telemetry, and NMS APIs
- Prometheus, health, SNMP, Web UI, Grafana observability, and authenticated Web config workflow
- SQLite or etcd-backed candidate/running datastore with commit history and etcd config sync
- v0.10 compatibility preflight, schema migration guardrails, support matrix reporting, gRPC TLS/mTLS, Web API token auth, and admin-only audit export
- v0.10 release readiness/sign-off checklists, NETCONF client evidence gates, and installed-host security audit

---

## Prerequisites

### System Requirements

- **OS**:
  - Debian 12 (Bookworm) or Debian 13 (Trixie), amd64
  - RHEL 10 family (AlmaLinux 10, Rocky Linux 10, RHEL 10), x86_64
  - Packages are also published for Ubuntu 24.04 (DEB) and the RHEL 9 family (el9 RPM)
- **CPU**: x86_64 with multi-core support (2+ cores recommended)
- **Memory**: 4GB+ RAM (VPP requires hugepages)
- **NIC**: Intel (AVF) or Mellanox (RDMA) compatible NICs, or any kernel netdev (for example virtio in VMs) through `af_packet`

### Required Software

- **VPP 26.10 release series**: Vector Packet Processing framework
  - arca-routerd checks the VPP version at connect and refuses other release series
  - See [VPP Setup Guide (Debian)](docs/vpp-setup-debian.md)
  - On the RHEL 10 family, build the VPP 26.10 RPMs from source; see [Setup Guide for RHEL 10 Family](docs/setup-rhel10.md)

- **FRR 8.4+ with `frr-pythontools`**: Free Range Routing for dynamic routing protocols
  - See [FRR Setup Guide (Debian)](docs/frr-setup-debian.md)
  - On the RHEL 10 family, FRR comes from AppStream and `frr-reload.py` ships in the `frr` package; there is no separate `frr-pythontools` package
  - Enable `bgpd`, `ospfd`, `ospf6d`, `vrrpd`, and `bfdd` in `/etc/frr/daemons` (`zebra` and `staticd` always run; `mgmtd` is not required)

- **Go 1.25+**: For building from source (optional)

---

## Quick Start

Requires the VPP 26.10 release series and FRR 8.4+ with `frr-pythontools` and the standard arca-router FRR daemon set enabled.

### 1. Install Prerequisites

**Debian 12 / Debian 13**:
```bash
# Install VPP 26.10 (FD.io publishes bookworm packages; Debian 13 uses them too)
curl -fsSL https://packagecloud.io/fdio/2610/gpgkey \
  | sudo gpg --dearmor -o /usr/share/keyrings/fdio_2610-archive-keyring.gpg
echo "deb [signed-by=/usr/share/keyrings/fdio_2610-archive-keyring.gpg] https://packagecloud.io/fdio/2610/debian/ bookworm main" \
  | sudo tee /etc/apt/sources.list.d/fdio_2610.list
sudo apt-get update
VPP_VERSION=26.10.0-27~g69027bb09
sudo apt-get install -y vpp=${VPP_VERSION} vpp-plugin-core=${VPP_VERSION} \
  libvppinfra=${VPP_VERSION} vpp-drivers=${VPP_VERSION}

# Install FRR
sudo apt-get install -y frr frr-pythontools

# See detailed setup guides:
# - docs/vpp-setup-debian.md
# - docs/frr-setup-debian.md
```

Enable `linux_cp_plugin.so` and `linux_nl_plugin.so` in `/etc/vpp/startup.conf`
and the required daemons in `/etc/frr/daemons` as described in the setup guides.
Use the `fdio/2610` repository rather than `fdio/release`: Debian 13's apt
rejects the `fdio/release` signing key.

> RHEL note: VPP 26.10 is not packaged for EL10 by FD.io, AlmaLinux, or EPEL, so build the VPP RPMs from source first. See [Setup Guide for RHEL 10 Family](docs/setup-rhel10.md) for the VPP build, FRR, NetworkManager, and SELinux steps.

**RHEL 10 family (x86_64)**:
```bash
# Build VPP 26.10 RPMs from source (docs/setup-rhel10.md), then install VPP + FRR
sudo dnf install -y ./vpp-26.10.0-*.rpm ./vpp-lib-26.10.0-*.rpm \
  ./vpp-plugins-26.10.0-*.rpm ./vpp-selinux-policy-26.10.0-*.rpm frr
```

### 2. Install arca-router

**Debian 12 / Debian 13**:
```bash
# Install DEB package (install VPP and FRR first)
sudo apt-get install -y ./arca-router_*.deb

# Restart VPP so the startup.conf change made by the package takes effect
sudo systemctl restart vpp

# Verify installation
/usr/sbin/arca-routerd --version
arca --version
```

**RHEL 10 family (x86_64)**:
```bash
# Install RPM package (install VPP and FRR first)
sudo dnf install -y ./arca-router-*.el10.x86_64.rpm

# Restart VPP so the startup.conf change made by the package takes effect
sudo systemctl restart vpp

# Verify installation
/usr/sbin/arca-routerd --version
arca --version
```

The package configures FRR and VPP access automatically: the systemd unit runs
with `SupplementaryGroups=vpp frrvty frr` and write access to `/etc/frr`, the
post-install script adds `arca-router` to those groups and opens `/etc/frr` to
the `frr` group (`dpkg-statoverride ... 0770`), and it disables VPP's
`vrrp_plugin.so` in `/etc/vpp/startup.conf` so FRR `vrrpd` receives VRRP
adverts. No manual drop-in or permission changes are needed.

On the RHEL 10 family, the RPM also loads the SELinux modules
`arca-router-vpp` and `arca-router-frr` and installs
`/etc/NetworkManager/conf.d/90-arca-router.conf` for the devices arca-routerd
creates. Mark the dataplane NICs unmanaged in NetworkManager yourself, as
described in [docs/setup-rhel10.md](docs/setup-rhel10.md).

To use `arca` as a non-root operator, add that login user to the
`arca-router` group and start a new login session:

```bash
sudo usermod -aG arca-router $USER
```

**Upgrading from v0.11**: v0.12 requires VPP 26.10, so upgrade VPP and
arca-router in one step. On Debian, switch the apt source from `fdio/2410` to
`fdio/2610` (as in step 1), then install both and keep the existing
`/etc/vpp/startup.conf`:

```bash
VPP_VERSION=26.10.0-27~g69027bb09
sudo apt-get update
sudo apt-get install -o Dpkg::Options::=--force-confold \
  vpp=${VPP_VERSION} vpp-plugin-core=${VPP_VERSION} \
  libvppinfra=${VPP_VERSION} vpp-drivers=${VPP_VERSION} \
  ./arca-router_0.12.0-*.deb
sudo systemctl restart vpp arca-routerd
```

Direct upgrades are supported from v0.10.x and v0.11.x; upgrade v0.9.x and
older to v0.11.x first.

### 3. Configure Hardware Mapping

Copy and edit the example configuration:

```bash
# Copy example configs
sudo cp /etc/arca-router/hardware.yaml.example /etc/arca-router/hardware.yaml
sudo cp /etc/arca-router/arca-router.conf.example /etc/arca-router/arca-router.conf
```

Edit `/etc/arca-router/hardware.yaml`:

```yaml
interfaces:
  - name: "ge-0/0/0"
    pci: "0000:03:00.0"
    driver: "avf"
    description: "WAN Uplink"
  - name: "ge-0/0/1"
    pci: "0000:03:00.1"
    driver: "avf"
    description: "LAN Interface"
```

Supported drivers are `avf`, `rdma`, and `af_packet`. `avf` attaches an Intel
SR-IOV VF bound to `vfio-pci` through VPP's device infrastructure and the
`iavf` driver, which ships in the `vpp-drivers` package on Debian (VPP 26.10
removed the old `avf` plugin). `af_packet` attaches VPP
to the kernel netdev of the NIC at the given PCI address (for example virtio
NICs in VMs); arca-routerd sets the VPP MTU from the host netdev, uses a stable
MAC `02:fe:<last 4 bytes of the host MAC>`, and disables ARP and IPv6 address
generation on the host netdev, so dedicate that NIC to VPP and do not use the
management NIC.

Find your NIC PCI addresses:

```bash
lspci | grep Ethernet
```

### 4. Configure Interfaces and Routing

Edit `/etc/arca-router/arca-router.conf` to configure interfaces and routing protocols:

```
# System configuration
set system host-name arca-router-01

# Interface configuration
set interfaces ge-0/0/0 description "WAN Uplink"
set interfaces ge-0/0/0 unit 0 family inet address 198.51.100.1/30
set interfaces ge-0/0/1 description "LAN Interface"
set interfaces ge-0/0/1 unit 0 family inet address 192.168.1.1/24

# Routing options
set routing-options autonomous-system 65000
set routing-options router-id 198.51.100.1

# BGP configuration
set protocols bgp group external type external
set protocols bgp group external neighbor 198.51.100.2 peer-as 65001
set protocols bgp group external neighbor 198.51.100.2 description "ISP Router"

# OSPF configuration
set protocols ospf area 0.0.0.0 interface ge-0/0/1
set protocols ospf router-id 198.51.100.1

# Static routes
set routing-options static route 0.0.0.0/0 next-hop 198.51.100.2
```

See [`examples/arca-router.conf`](examples/arca-router.conf) for a complete configuration example.

### 5. Start arca-router

```bash
# Start the service
sudo systemctl start arca-routerd

# Enable at boot
sudo systemctl enable arca-routerd

# Check status
sudo systemctl status arca-routerd

# View logs
sudo journalctl -u arca-routerd -f
```

### 6. (Optional) Configure NETCONF and Security

**Enable NETCONF Server**:

Edit `/etc/arca-router/arca-router.conf` to enable NETCONF and create users:

```
# Enable NETCONF on loopback port 830
set security netconf ssh enabled true
set security netconf ssh port 830

# Create admin user
set security users user admin password YourSecurePassword123
set security users user admin role admin

# Create operator user for automation
set security users user operator password OperatorPass456
set security users user operator role operator

# Rate limiting
set security rate-limit per-ip 10
set security rate-limit per-user 20
```

> NETCONF is built into `arca-routerd`; no separate NETCONF daemon is needed. When `--netconf-listen` is omitted, NETCONF remains disabled until `security netconf ssh enabled true` or a configured NETCONF SSH listen address/port is present. Enabled NETCONF binds to `127.0.0.1:830` by default unless `listen-address` or `port` is configured.

> NETCONF, Prometheus metrics, the Web UI, and SNMP follow `system services` / `security netconf` on every commit; no daemon restart is needed. NETCONF users come from `set security users user ...` and are synced into the NETCONF user database (users created with `tools/netconf-userdb` are kept). `system services web-ui listen-address` must be a loopback address because the Web UI serves plaintext HTTP; put a TLS reverse proxy in front for remote access.

Standard NETCONF `:xpath` capability advertisement is enabled by default. Use
`arca-routerd --netconf-standard-xpath=false` only for compatibility testing
against clients that cannot handle advertised XPath filters. The NETCONF
`startup` datastore is intentionally unsupported and is not advertised.

For automation against the Web/NMS API, provide a `0600` token file with one `name:role:token` or `name:role:sha256:<hex>[:not-after=<RFC3339>]` entry per line and start the daemon with `--web-api-token-file=/etc/arca-router/web-api-tokens`. Plain token values must be at least 32 characters, must not contain whitespace, and should be generated from random bytes, for example `openssl rand -base64 32`. Prefer storing `sha256:<hex>` token hashes in the file, with `not-after` for bounded rotation windows; clients still present the original token through `Authorization: Bearer <token>` or `X-API-Key: <token>` and reuse the `read-only`, `operator`, and `admin` RBAC roles. During request authentication the daemon checks token file metadata and reloads the file when it changes, so atomic file replacement can rotate or revoke tokens without restarting the daemon.

**Test NETCONF connection**:

```bash
# Connect via NETCONF (requires netconf-console or similar client)
netconf-console --host localhost --port 830 --user admin --password YourSecurePassword123
```

### 7. Verify Configuration

```bash
# Check daemon logs
sudo journalctl -u arca-routerd -n 50

# View running configuration with arca
arca show configuration
arca show configuration rollback 1

# Save configuration backups before maintenance
arca check upgrade
arca check upgrade backup /var/backups/arca-router/running.conf
arca backup configuration /var/backups/arca-router/running.conf
arca backup configuration rollback 1 /var/backups/arca-router/rollback-1.conf

# Restore a backup into candidate configuration for review before commit
arca
configure
restore configuration /var/backups/arca-router/running.conf
show | compare
commit check
commit comment "Restore configuration backup"

# Check managed interface state, counters, QoS profile, queue placement, and QoS capabilities through arca-routerd
arca show interfaces
arca show routing-instances
arca show routes
arca show routes protocol bgp
arca show route
arca show route inet6
arca show bgp neighbors
arca show bgp summary
arca show ospf neighbor
arca show ospf3 neighbor
arca show vrrp
arca show bfd status
arca show bfd
arca show bfd counters
arca show evpn
arca show lcp
arca show ha
arca show class-of-service
arca show telemetry paths
arca show telemetry paths live
arca show telemetry paths cardinality per-route
arca show telemetry paths live payload-schema arca.telemetry.routes.v1
arca show telemetry path /system path /interfaces path /overlays/evpn

# Query the schema-versioned NMS status API when the Web API is enabled
curl -u monitor:ReadOnly789 http://127.0.0.1:8080/api/nms/v1/status
curl -u monitor:ReadOnly789 http://127.0.0.1:8080/api/nms/v1/telemetry/paths
curl -u monitor:ReadOnly789 'http://127.0.0.1:8080/api/nms/v1/telemetry/paths?cardinality=per-route&payload_schema=arca.telemetry.routes.v1'
curl -u monitor:ReadOnly789 'http://127.0.0.1:8080/api/nms/v1/telemetry/paths?path=system,evpn&encoding=json'
curl -u monitor:ReadOnly789 'http://127.0.0.1:8080/api/nms/v1/telemetry/schemas?path=/evpn'
curl -u monitor:ReadOnly789 'http://127.0.0.1:8080/api/nms/v1/telemetry/snapshot?path=/system&path=/interfaces&path=/overlays/evpn&timeout=5s&max_payload_bytes=8388608&max_events=64'
curl -u monitor:ReadOnly789 'http://127.0.0.1:8080/api/nms/v1/telemetry/snapshot?cardinality=per-route&payload_schema=arca.telemetry.routes.v1&max_events=1'

# Check VPP/FRR directly (optional)
sudo vppctl show interface
sudo vppctl show lcp
sudo vtysh -c 'show running-config'
sudo vtysh -c 'show ip route'
```

---

## Configuration Reference

The full configuration syntax and supported `set` hierarchy is documented in [`SPEC.md`](SPEC.md).

Top-level stanzas:

- `system`
- `interfaces`
- `routing-options`
- `protocols`
- `policy-options`
- `security`

### Interface Naming Convention

- `ge-X/Y/Z`: Gigabit Ethernet (1GbE)
- `xe-X/Y/Z`: 10 Gigabit Ethernet (10GbE)
- `et-X/Y/Z`: 100 Gigabit Ethernet (100GbE)

---

## Building from Source

### Prerequisites

- Go 1.25+
- NFPM 2.35.0+ (for DEB/RPM packaging)

### Build Steps

```bash
# Clone repository
git clone https://github.com/akam1o/arca-router.git
cd arca-router

# Build binaries
make build

# Run tests
make test

# Build DEB package (nfpm config: build/package/nfpm.yaml)
make deb

# Build RPM package
make rpm

# Packages will be in dist/ directory
ls -lh dist/
```

### Makefile Targets

```bash
make help             # Show all available targets
make version          # Display version information
make build            # Build v0.5.x unified daemon + CLI
make build-cli        # Build only current arca CLI
make generate-proto   # Generate typed gRPC bindings
make test             # Run unit tests
make integration-test # Run integration tests
make package-lint     # Validate package metadata and service expectations
make fmt              # Format code
make vet              # Run go vet
make check            # Run all checks (fmt, vet, test)
make clean            # Clean build artifacts
make install-nfpm     # Install NFPM tool
make deb              # Build DEB package
make deb-test         # Test DEB package metadata
make deb-verify       # Verify DEB package reproducibility
make rpm              # Build RPM package
make rpm-test         # Test RPM package metadata
make rpm-verify       # Verify reproducible build
make packages         # Build both RPM and DEB packages
```

---

## Project Structure

```
arca-router/
├── api/
│   └── v1/
│       └── router.proto        # gRPC API definitions (Config/Session/State/Telemetry)
├── cmd/
│   ├── arca-routerd/           # Unified daemon
│   │   └── main.go             # Single process: VPP + FRR + NETCONF + gRPC
│   └── arca/                   # Thin gRPC CLI client
│       └── main.go             # Communicates via Unix socket
├── internal/                   # v0.6.x-v0.8.x core packages
│   ├── model/                  # Canonical config & state types
│   │   ├── config.go           # RouterConfig (struct-first model)
│   │   ├── state.go            # OperationalState
│   │   ├── validate.go         # Validation logic
│   │   └── convert.go          # Text config ↔ canonical model conversion
│   ├── engine/                 # Config engine
│   │   ├── engine.go           # 2-phase commit, atomic apply
│   │   ├── diff.go             # Minimal diff computation
│   │   └── plugin.go           # Southbound plugin interface
│   ├── southbound/
│   │   ├── vpp/plugin.go       # VPP plugin (govpp)
│   │   └── frr/plugin.go       # FRR plugin (frr.conf + frr-reload.py apply)
│   ├── northbound/
│   │   └── grpc/               # gRPC server + client
│   │       ├── server.go       # Session mgmt, config ops
│   │       └── client.go       # Thin client for CLI
│   ├── store/                  # Persistence abstraction
│   │   ├── store.go            # ConfigStore interface
│   │   └── sqlite/sqlite.go    # SQLite backend
│   └── auth/auth.go            # Auth/RBAC/audit wrapper
├── pkg/                        # Reusable packages used by daemon and CLI
│   ├── config/                 # Set-command parser
│   ├── vpp/                    # VPP client interface
│   ├── frr/                    # FRR config generator
│   ├── datastore/              # SQLite/etcd datastore
│   ├── netconf/                # NETCONF/SSH server
│   ├── cli/                    # CLI session management
│   ├── auth/                   # Password/SSH key auth
│   ├── audit/                  # Audit logging
│   ├── device/                 # Hardware abstraction
│   ├── logger/                 # Structured logging
│   └── errors/                 # Error handling
├── build/
│   ├── systemd/                # systemd unit files
│   └── package/                # nfpm config and scripts
├── docs/                       # Documentation
├── examples/                   # Sample configurations and integration examples
└── Makefile                    # Build automation
```

---

## Documentation

- [Documentation Index](docs/README.md) - All docs in one place
- [Roadmap](ROADMAP.md) - Planned feature scope
- [VPP Setup Guide for Debian](docs/vpp-setup-debian.md) - VPP installation for Debian
- [FRR Setup Guide for Debian](docs/frr-setup-debian.md) - FRR installation for Debian
- [Setup Guide for RHEL 10 Family](docs/setup-rhel10.md) - VPP, FRR, and arca-router installation for AlmaLinux 10 / Rocky Linux 10 / RHEL 10
- [Design Specification](SPEC.md) - Architecture and design decisions
- [JSON Schema Convention](docs/json-schema-convention.md) - Naming conventions
- [Changelog](CHANGELOG.md) - Release history
- [Support Policy](SUPPORT.md) - Support channels and expectations

---

## Contributing

Contributions are welcome! See [`CONTRIBUTING.md`](CONTRIBUTING.md).

---

## License

Licensed under the Apache License 2.0. See [`LICENSE`](LICENSE).

---

## Support

- **Community Support**: GitHub Issues - https://github.com/akam1o/arca-router/issues
- **Support Policy**: See [`SUPPORT.md`](SUPPORT.md)
- **Security**: See [`SECURITY.md`](SECURITY.md)

---

## Acknowledgments

- **VPP**: [FD.io Vector Packet Processing](https://fd.io/)
- **FRR**: [Free Range Routing](https://frrouting.org/)
- **NFPM**: [GoReleaser NFPM](https://nfpm.goreleaser.com/)
