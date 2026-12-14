# govpp / VPP Compatibility

**Version**: 0.3.0
**Updated**: 2026-12-12

---

## Overview

This document describes the compatibility between govpp (Go bindings for VPP) and the VPP 26.10 release series for the arca-router project.

## Target Versions

| Component | Version | Repository |
|-----------|---------|------------|
| **VPP** | 26.10 release series | https://github.com/FDio/vpp |
| **govpp** | v0.13.0 | https://github.com/FDio/govpp |
| **binapi-generator** | v0.13.0 (`go.fd.io/govpp/cmd/binapi-generator`) | https://github.com/FDio/govpp |
| **Go** | 1.26.12+ | - |

**Important**: The govpp module path is `go.fd.io/govpp`, NOT `github.com/FDio/govpp`.

---

## Compatibility Model

arca-router uses govpp for the API socket connection, channels, and message
encoding, but not govpp's bundled binapi. All Go binapi used by arca-router is
generated from the VPP 26.10 `.api.json` files and committed under
`pkg/vpp/binapi/`. The code does not import `go.fd.io/govpp/binapi/...`, so the
message names and CRCs match the API that VPP 26.10 exposes.

At connect, arca-routerd calls `ShowVersion` and checks the VPP release series
against `supportedVPPVersions` in `pkg/vpp/govpp_client.go`. Only 26.10.x
(including 26.10 release candidates and stable-branch builds) is accepted;
other release series, including 24.10, are refused.

The packages express the same range:

- DEB: `vpp` and `vpp-plugin-core` `>= 26.10, < 27.0`; Recommends `vpp-drivers (>= 26.10)`
- RPM: `vpp` and `vpp-plugins` `>= 26.10, < 27.0`

Support for another VPP release series requires regenerating binapi from that
release, adapting any changed APIs, updating `supportedVPPVersions`, and
widening the package metadata.

---

## binapi Management

### Approach: Include Generated binapi in Repository

**Rationale**:
- Reproducibility: All developers use identical binapi
- CI stability: No dynamic generation failures
- Offline builds: No VPP installation required

### Generated binapi Modules

`scripts/generate-binapi.sh` generates these APIs, plus the type modules they
import (`acl_types`, `ethernet_types`, `fib_types`, `interface_types`, `ip_types`,
`mfib_types`, `vpe_types`):

- `vpe` - VPP control plane (version, CLI)
- `memclnt` - API client/session messages
- `interface` - Interface management
- `ip` - IP address and route management
- `mpls` - MPLS
- `sr`, `sr_types` - SRv6 local SIDs, encapsulation policies and prefix steering
- `sr_mpls` - SR-MPLS binding labels and prefix steering (`srmpls_plugin.so`)
- `l2` - L2 bridging
- `bond` - Ethernet aggregation and member configuration
- `lacp` - LACP actor and partner state
- `acl` - Stateless firewall rules, interface bindings and counter activation
- `af_packet` - Host netdev (`af_packet`) interfaces
- `dev` - VPP device infrastructure (`dev_attach`, `dev_create_port_if`), used for the `avf` driver through VPP's `iavf` driver
- `rdma` - Mellanox RDMA driver
- `tapv2` - TAP interface (v2 API)
- `lcp` - Linux Control Plane
- `vrrp` - VRRP
- `vxlan` - VXLAN

VPP 26.10 removed the `avf` plugin and its API. arca-router's `avf` hardware
driver now attaches the VF with the `dev` API and the `iavf` driver, which
ships in the `vpp-drivers` package on Debian and in `vpp-plugins` on the RHEL 10
family.

### Regenerating binapi

On a host with VPP 26.10 installed:

```bash
./scripts/generate-binapi.sh --api-dir /usr/share/vpp/api
```

The script installs `binapi-generator` v0.13.0 if it is missing, writes the
generated files to `pkg/vpp/binapi/`, and runs `go build ./...`. Commit the
regenerated files.

---

## Runtime Verification

Verify compatibility on a host where the VPP 26.10 release series is installed
and `/run/vpp/api.sock` is accessible by the test user:

- Connect to VPP via socket (`/run/vpp/api.sock`)
- Execute VPP control-plane API calls such as `ShowVersion`
- Confirm the returned major.minor version is 26.10
- Confirm the connection reports no incompatible messages (CRC mismatches)
- Disconnect cleanly

Use the VPP client and integration test paths that exercise `pkg/vpp` and the
daemon.

---

## API Differences from Mock

The real VPP client differs from Mock in:
1. **Error handling**: Real VPP returns API-specific error codes
2. **Timing**: Real VPP operations have network/IPC latency
3. **State persistence**: Real VPP state persists across reconnections

---

## Version Pinning in go.mod

govpp v0.13.0 is pinned in `go.mod`:

```go
require (
    go.fd.io/govpp v0.13.0
)
```

**Rationale for pinning**:
- Prevent unexpected API breakage from govpp updates
- Ensure reproducible builds across environments
- Keep the runtime library in step with the `binapi-generator` version used for `pkg/vpp/binapi/`

---

## References

- [VPP Project](https://fd.io/)
- [govpp Repository](https://github.com/FDio/govpp)
- [VPP Documentation](https://fd.io/docs/vpp/)

---

## Update History

| Date | Version | Changes |
|------|---------|---------|
| 2026-12-12 | 0.3.0 | VPP 26.10: binapi generated from VPP 26.10 for all modules, govpp bundled binapi no longer used, version guard accepts 26.10.x only, `avf` via `dev` API and `iavf` |
| 2024-12-24 | 0.2.2 | Updated to govpp v0.13.0 (latest stable) |
| 2024-12-24 | 0.2.1 | Updated with govpp v0.9.0 selection and rationale |
| 2024-12-24 | 0.2.0 | Initial version for Phase 2 Task 1.0 |
