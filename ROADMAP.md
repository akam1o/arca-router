# Roadmap

This roadmap covers upcoming work. See [CHANGELOG.md](CHANGELOG.md) for
released features and fixes.

## Pending validation

- [Physical NIC backlog](docs/physical-nic-lab.md): batch the IPFIX congestion
  test and native VPP traffic management evaluation when hardware is available.
- Recheck IPv6 output ACLs on EL10 with the original reduced VPP plugin
  set (without `policer_plugin.so`) after
  the `ip6-punt-acl` crash is resolved. See the [lab results](docs/compatibility.md#ethernet-lab-v0140-candidate).

## Planned releases

### v1.0.0 - Production Readiness

- **Release criteria:** Review the [validation results](docs/operations/readiness.md)
  against the final candidate and record any remaining limitations.

## Outstanding validation

- Complete a continuous 24-hour resource leak check
  with CLI, NETCONF, Web/NMS and telemetry traffic on a candidate build.
  Review post-warm-up growth and attach the evidence.
- Recheck NETCONF XPath interoperability when client libraries or query
  safety limits change.
