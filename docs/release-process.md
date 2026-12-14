# Release Process Guide

This document describes the release process for arca-router, including version management, release creation, and post-release procedures.

## Table of Contents

- [Versioning](#versioning)
- [Release Schedule](#release-schedule)
- [Pre-Release Checklist](#pre-release-checklist)
- [Creating a Release](#creating-a-release)
- [Post-Release Tasks](#post-release-tasks)
- [Hotfix Releases](#hotfix-releases)
- [Release Artifacts](#release-artifacts)
- [Troubleshooting](#troubleshooting)

---

## Versioning

arca-router uses **Semantic Versioning 2.0.0** ([semver.org](https://semver.org/)).

### Version Format

```
MAJOR.MINOR.PATCH[-PRERELEASE][+BUILDMETADATA]
```

Examples:
- `0.1.0` - Initial Phase 1 release
- `0.2.0` - Phase 2 (VPP/FRR integration)
- `0.2.1` - Patch release (bug fixes)
- `0.10.0-rc1` - Release candidate
- `1.0.0` - First stable release

### Version Increment Rules

**MAJOR** (X.0.0) - Breaking changes:
- Incompatible configuration format changes
- Removed features or APIs
- Major architecture changes

**MINOR** (0.X.0) - New features (backward compatible):
- New configuration options
- New CLI commands
- Performance improvements
- New optional features

**PATCH** (0.0.X) - Bug fixes only:
- Security patches
- Bug fixes
- Documentation corrections
- No new features

### Pre-Release Versions

**Release Candidates (rc)**:
```
0.10.0-rc1  → Testing
0.10.0-rc2  → Bug fixes
0.10.0      → Stable release
```

**Alpha/Beta** (for major versions):
```
1.0.0-alpha1  → Early development
1.0.0-beta1   → Feature complete, testing
1.0.0-rc1     → Release candidate
1.0.0         → Stable
```

---

## Release Schedule

### Phase-Based Releases

arca-router follows a phase-based development model:

| Phase | Version | Features | Status |
|-------|---------|----------|--------|
| Phase 1 | v0.1.x | Hardware abstraction, basic config | ✅ Complete |
| Phase 2 | v0.2.x | VPP/FRR integration, routing | ✅ Complete |
| Phase 3 | v0.3.x | NETCONF, interactive CLI, policy | ✅ Complete |
| Phase 4 | v0.4.x | Unified daemon, struct-first config engine, gRPC CLI | ✅ Complete |
| Phase 5 | v0.5.x | Production hardening, observability | ✅ Complete |
| Phase 6 | v0.6.x | HA, MPLS/VPN, QoS/TE, Web UI | ✅ Complete |
| Phase 7 | v0.7.x | IPv6 parity, VRF/routing instances, BFD | ✅ Complete |
| Phase 8 | v0.8.x | EVPN/VXLAN, streaming telemetry, NMS integration | ✅ Complete |
| Phase 9 | v0.9.x | NETCONF/YANG maturity, operational safety | ✅ Complete |
| Phase 10 | v0.10.x | Stabilization, compatibility, upgrade readiness | ✅ Complete |
| Phase 11 | v0.11.x | Debian lab validation (Debian 12 / 13) | ✅ Complete |
| Phase 12 | v0.12.x | VPP 26.10 | ✅ Complete |
| Phase 13 | v0.13.x | Dynamic EVPN/VXLAN and VPP recovery | ✅ Complete |
| Phase 14 | v0.14.x | Ethernet, LACP and firewall filters | ✅ Complete |
| Phase 15 | v0.15.x | Traffic management and visibility | ✅ Complete |
| Phase 16 | v0.16.x | Internet Edge | ✅ Complete |
| Phase 17 | v0.17.x | Service Provider Routing | ✅ Complete |
| Phase 18 | v0.18.x | Segment Routing | ✅ Complete |
| Phase 19 | v0.19.x | EVPN Multihoming | ✅ Complete |
| Phase 20 | v0.20.x | Path Diagnostics and Optimization | 🚧 Current |

Detailed future scope is maintained in [`ROADMAP.md`](../ROADMAP.md).

### Release Cadence

- **Minor releases**: End of each phase (~2-3 months)
- **Patch releases**: As needed for critical bugs
- **Hotfixes**: Within 24-48 hours for security issues

---

## Pre-Release Checklist

### 1. Code Freeze

**Timeline: 1 week before release**

- [ ] All planned features merged to `main`
- [ ] All PR reviews complete
- [ ] No open critical bugs
- [ ] CI/CD passing on `main`

### 2. Testing

- [ ] **Unit tests**: 80%+ coverage maintained
  ```bash
  make test
  go tool cover -func=coverage.out
  ```

- [ ] **Integration tests**: All passing
  ```bash
  make integration-test
  ```

- [ ] **Package metadata lint**: current service and package metadata expectations pass
  ```bash
  make package-lint
  ```
- [ ] **Local release readiness**: v0.10 local checks pass
  ```bash
  make release-check
  ```
- [ ] **Local release evidence check**: local checks plus default and standard
  NETCONF evidence verification pass before sign-off
  ```bash
  make release-evidence-check
  ```

- [ ] **Installed-host security audit**: service user, capabilities, config
  file modes, VPP socket access, and FRR `/etc/frr` write access checked on a
  host when available, or recorded as accepted warning for missing host evidence
  ```bash
  make security-audit
  ```

- [ ] **NETCONF client interoperability**: `NETCONF Client Interoperability`
  workflow passed and the `netconf-client-ncclient-evidence` and
  `netconf-client-libnetconf2-evidence` artifacts are linked from sign-off, or
  `make netconf-client-evidence` and `make netconf-evidence-verify` were run
  locally and the artifacts are linked. The artifacts must show default
  standard NETCONF `:xpath` advertisement, passing XPath RPCs, and startup
  datastore rejection. Also link
  `netconf-client-ncclient-standard-xpath-evidence` and
  `netconf-client-libnetconf2-standard-xpath-evidence`, or run
  `make netconf-standard-xpath-evidence` and
  `make netconf-standard-xpath-evidence-verify` locally.
  Each dedicated XPath artifact must include the `suppressed/` records
  from the second server session. Both CI and `make release-evidence-check`
  verify that only the standard advertisement disappears.

- [ ] **FRR apply on a live host**: commits apply through `frr.conf` and
  `frr-reload.py` on Debian 12 (FRR 8.4) and Debian 13 (FRR 10.3) with the
  standard daemon set enabled

- [ ] **Manual testing**: Key scenarios verified
  - Fresh installation (DEB/RPM), when package artifacts are produced
  - Upgrade from previous version
  - VPP/FRR integration
  - FRR apply through `frr-reload.py` with the standard daemon set enabled
  - Restart recovery of VPP, FRR, and arca-routerd
  - Prometheus, health, and SNMP endpoints
  - Grafana dashboard import

- [ ] **Package testing**: Verify on all supported distros
  - Debian 12 (Bookworm)
  - Debian 13 (Trixie)
  - Ubuntu 24.04 LTS (package install)
  - Rocky Linux 9 container (el9/el10 RPM checks)
  - RHEL 10 family (AlmaLinux 10 / Rocky Linux 10 / RHEL 10) per
    [setup-rhel10.md](setup-rhel10.md)

### 3. Documentation

- [ ] **README.md / README.ja.md** updated
  - Version references
  - Feature list
  - Quick start guide

- [ ] **SPEC.md / SPEC.ja.md** updated
  - Configuration changes
  - New fields/options
  - Deprecated features marked

- [ ] **CHANGELOG.md** updated
  - All changes since last release
  - Grouped by type (Added, Changed, Fixed, Removed)
  - Notes when migration tooling is intentionally not provided

- [ ] **docs/** updated
  - New feature guides
  - Updated architecture diagrams
  - API documentation

### 4. Version Bump

Update version in relevant files:

- [ ] **Makefile**: Default version (if needed)
- [ ] **build/package/nfpm.yaml**: Package metadata
- [ ] **CHANGELOG.md**: Add release section

**Example CHANGELOG.md update:**
```markdown
## [0.10.0] - 2026-05-12

### Added
- Generated gRPC router API bindings wired into daemon and CLI
- Prometheus, health, SNMP, and Grafana observability assets

### Changed
- FRR configuration is applied through `frr.conf` and `frr-reload.py`

### Fixed
- daemon and CLI test coverage gaps

### Removed
- Automatic legacy migration tooling is intentionally not planned

## [0.4.1] - YYYY-MM-DD

...
```

### 5. Security Review

- [ ] **Dependency scan**:
  ```bash
  go list -m all | nancy sleuth
  ```

- [ ] **Static analysis**:
  ```bash
  golangci-lint run --enable-all
  ```

- [ ] **Security checklist**:
  - No hardcoded credentials
  - Secrets properly managed (env vars, files)
  - File permissions validated (0600 for keys)
  - Audit logging enabled
  - RBAC properly enforced

---

## Creating a Release

### Step-by-Step Process

#### 1. Final Commit

```bash
# Ensure on main branch
git checkout main
git pull origin main

# Commit final changes
git add CHANGELOG.md README.md README.ja.md
git commit -m "chore: prepare for v0.10.0 release

- Update CHANGELOG.md
- Update version references in README files"

git push origin main
```

#### 2. Create and Push Tag

```bash
# Create annotated tag
git tag -a v0.10.0 -m "Release v0.10.0

Stabilization and compatibility

Key features:
- v0.10 compatibility and upgrade policy
- gRPC TLS/mTLS and Web API token authentication
- v0.10 operational runbooks and release readiness checklist
- v0.11 deferred gate tracking for lab validation and NETCONF compatibility

See CHANGELOG.md for full details."

# Inspect tag
git show --stat v0.10.0

# Push tag to GitHub
git push origin v0.10.0
```

**Important**: Use annotated tags (`-a`), not lightweight tags.

#### 3. Monitor Release Workflow

The `release.yml` GitHub Action will automatically:
1. Build binaries
2. Create DEB/RPM packages
3. Generate SHA256 checksums
4. Verify package contents on supported distros
5. Create or update the GitHub Release
6. Upload artifacts

**Monitor progress:**
- Go to: https://github.com/akam1o/arca-router/actions
- Click on "Release" workflow
- Watch for job completion (typically 5-10 minutes)

#### 4. Verify Release

Once workflow completes:

```bash
# Check GitHub Release page
# https://github.com/akam1o/arca-router/releases/tag/v0.10.0

# Verify artifacts uploaded:
# - arca-router_0.10.0-1~debian12_amd64.deb
# - arca-router_0.10.0-1~debian13_amd64.deb
# - arca-router_0.10.0-1~ubuntu24.04_amd64.deb
# - arca-router-0.10.0-1.el9.x86_64.rpm
# - arca-router-0.10.0-1.el10.x86_64.rpm
# - SHA256SUMS
```

**Verification checklist:**
- [ ] Release notes are clear and complete
- [ ] All artifacts present
- [ ] Checksums valid
- [ ] Download links work

#### 5. Test Release Artifacts

Download and test packages:

**Debian:**
```bash
# Download DEB package
wget https://github.com/akam1o/arca-router/releases/download/v0.10.0/arca-router_0.10.0-1~debian12_amd64.deb

# Verify checksum
sha256sum arca-router_0.10.0-1~debian12_amd64.deb
curl -sL https://github.com/akam1o/arca-router/releases/download/v0.10.0/SHA256SUMS | grep deb

# Test installation (in Docker)
docker run --rm -it debian:12 bash
# ... install and verify
```

**RHEL family:**
```bash
# Download RPM package (use the el10 RPM on EL10 hosts)
wget https://github.com/akam1o/arca-router/releases/download/v0.10.0/arca-router-0.10.0-1.el9.x86_64.rpm

# Verify checksum
sha256sum arca-router-0.10.0-1.el9.x86_64.rpm
curl -sL https://github.com/akam1o/arca-router/releases/download/v0.10.0/SHA256SUMS | grep rpm

# Test installation (VPP 26.10 must be built from source and installed first)
sudo dnf install -y ./arca-router-0.10.0-1.el9.x86_64.rpm
```

---

## Post-Release Tasks

### 1. Announcement

- [ ] **GitHub Release**: Ensure release notes are clear and complete
- [ ] **Documentation**: Update main branch docs
- [ ] **Community**: Announce in discussions/mailing list

**Release announcement template:**
```markdown
# arca-router v0.10.0 Released

arca-router v0.10.0 is the stabilization and compatibility release for upgrade readiness.

## Highlights

- **Compatibility Policy**: `arca show compatibility` and `arca check upgrade` expose the v0.10 support matrix and upgrade guardrails
- **Management Security**: gRPC TLS/mTLS and Web/NMS API token authentication are available for remote automation
- **Release Readiness**: operational runbooks, sign-off records, and deferred v0.11 gates are documented
- **Packaging Guardrails**: package metadata lint and release readiness checks are available through `make release-check`

## Installation

**Debian:**
```bash
wget https://github.com/akam1o/arca-router/releases/download/v0.10.0/arca-router_0.10.0-1~debian12_amd64.deb
sudo apt-get install -y ./arca-router_0.10.0-1~debian12_amd64.deb
```

**RHEL family:**
```bash
# Use arca-router-0.10.0-1.el10.x86_64.rpm on EL10 hosts
wget https://github.com/akam1o/arca-router/releases/download/v0.10.0/arca-router-0.10.0-1.el9.x86_64.rpm
sudo dnf install -y ./arca-router-0.10.0-1.el9.x86_64.rpm
```

See [CHANGELOG](https://github.com/akam1o/arca-router/blob/main/CHANGELOG.md) for full details.
```

### 2. Update Development Branch

```bash
# Start work on next version
git checkout main
git pull origin main

# Update CHANGELOG.md for next version
cat >> CHANGELOG.md << 'EOF'
## [Unreleased]

### Added

### Changed

### Fixed

EOF

git add CHANGELOG.md
git commit -m "chore: start v0.10.1 development"
git push origin main
```

### 3. Monitor Issues

After release:
- Monitor GitHub Issues for bug reports
- Triage critical issues for hotfix
- Update documentation FAQ if common issues arise

---

## Hotfix Releases

For critical bugs in production:

### 1. Create Hotfix Branch

```bash
# Create hotfix branch from release tag
git checkout -b hotfix/v0.10.1 v0.10.0

# Fix the issue
# ... make changes ...

# Commit fix
git commit -am "fix: resolve critical VPP crash on startup

Fixes #234"
```

### 2. Test Hotfix

```bash
# Run tests
make check

# Build and test packages
make deb-test rpm-test

# Manual testing
```

### 3. Release Hotfix

```bash
# Update CHANGELOG.md
cat > /tmp/changelog-entry << 'EOF'
## [0.10.1] - YYYY-MM-DD

### Fixed
- Critical VPP crash on startup (#234)
- Memory leak in NETCONF session handling (#235)
EOF

# Merge to main
git checkout main
git merge --no-ff hotfix/v0.10.1
git push origin main

# Create tag
git tag -a v0.10.1 -m "Hotfix v0.10.1

Critical fixes:
- VPP crash on startup
- NETCONF memory leak"

git push origin v0.10.1

# Delete hotfix branch
git branch -d hotfix/v0.10.1
```

**Timeline for hotfixes:**
- Security issues: 24-48 hours
- Critical bugs: 2-7 days
- Important bugs: Next patch release

---

## Release Artifacts

Each release includes:

### Binary Artifacts

**DEB Package** (Debian/Ubuntu):
- **Filename**: `arca-router_<version>-<release>_amd64.deb`
- **Architecture**: amd64 (x86_64)
- **Size**: ~15-20 MB
- **Contents**:
  - `/usr/sbin/arca-routerd`
  - `/usr/bin/arca`
  - `/usr/lib/systemd/system/arca-routerd.service`
  - `/etc/arca-router/*.yaml.example`
  - `/usr/share/arca-router/grafana/arca-routerd-dashboard.json`

**RPM Package** (RHEL family):
- **Filename**: `arca-router-<version>-1.el9.x86_64.rpm` and `arca-router-<version>-1.el10.x86_64.rpm`
- **Architecture**: x86_64
- **Size**: ~15-20 MB
- **Contents**: Same as DEB

**Checksums**:
- **Filename**: `SHA256SUMS`
- Contains SHA256 hashes for all artifacts

### Source Code

GitHub automatically creates source archives:
- `Source code (zip)`
- `Source code (tar.gz)`

These contain the full repository at the tagged commit.

---

## Troubleshooting

### Release Workflow Failed

**Issue: Build job failed**

Check logs:
1. Go to Actions → Release workflow
2. Click failed job
3. Review error logs

Common causes:
- Test failures → Fix tests and re-tag
- Dependency issues → Update go.mod
- NFPM errors → Check nfpm.yaml syntax

**Solution:**
```bash
# Delete failed tag
git tag -d v0.10.0
git push origin :refs/tags/v0.10.0

# Fix issue, commit, re-tag
git commit -am "fix: resolve build issue"
git tag -a v0.10.0 -m "..."
git push origin main v0.10.0
```

### Package Verification Failed

**Issue: verify-packages job failed**

Check which distro failed:
- Debian 12 / Debian 13
- Ubuntu 24.04
- Rocky Linux 9

Common causes:
- Missing dependencies in package
- Incorrect file paths
- Systemd unit issues

**Solution:**
Test locally in Docker before re-releasing.

### Wrong Version in Artifacts

**Issue: Artifacts have wrong version number**

Caused by incorrect tag format.

**Requirements:**
- Tag must start with `v`
- Tag must be annotated (`-a`)
- Tag must match pattern `v*.*.*`

**Solution:**
```bash
# Delete tag
git tag -d v0.10.0
git push origin :refs/tags/v0.10.0

# Create proper tag
git tag -a v0.10.0 -m "Release v0.10.0"
git push origin v0.10.0
```

---

## Release Checklist Summary

**Pre-Release:**
- [ ] All features merged
- [ ] Tests passing (80%+ coverage)
- [ ] Documentation updated
- [ ] CHANGELOG.md complete
- [ ] Security review done
- [ ] `make package-lint` passing
- [ ] `make release-check` passing
- [ ] `make release-evidence-check` passing when using local sign-off evidence
- [ ] Installed-host `make security-audit` output linked, or missing host evidence recorded as accepted warning
- [ ] NETCONF client interop artifacts linked from release sign-off
- [ ] Standard NETCONF `:xpath` evidence linked
- [ ] Live FRR apply checked on Debian 12 and Debian 13 lab hosts
- [ ] v0.10 release sign-off recorded with `docs/v0.10-release-signoff.md`
- [ ] Package artifacts tested when produced; RC packages are not required for v0.10 PR release

**Release:**
- [ ] Create annotated tag (`git tag -a v0.10.0`)
- [ ] Push tag (`git push origin v0.10.0`)
- [ ] Monitor workflow completion
- [ ] Verify artifacts on GitHub Release
- [ ] Test installation from artifacts

**Post-Release:**
- [ ] Announce release
- [ ] Update CHANGELOG for next version
- [ ] Monitor issues
- [ ] Update documentation site

---

## Additional Resources

- [Development Guide](development.md) - Build and test procedures
- [Semantic Versioning](https://semver.org/) - Version number conventions
- [GitHub Releases Guide](https://docs.github.com/en/repositories/releasing-projects-on-github) - GitHub Release features
- [CHANGELOG Format](https://keepachangelog.com/) - Best practices for changelogs

---

**Quick Reference:**

```bash
# Create release
git tag -a v0.10.0 -m "Release v0.10.0"
git push origin v0.10.0

# Hotfix
git checkout -b hotfix/v0.10.1 v0.10.0
# ... fix ...
git checkout main
git merge --no-ff hotfix/v0.10.1
git tag -a v0.10.1 -m "Hotfix v0.10.1"
git push origin main v0.10.1

# Verify release
curl -sL https://api.github.com/repos/akam1o/arca-router/releases/latest | jq -r '.tag_name'
```
