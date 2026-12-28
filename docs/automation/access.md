# Management access and monitoring

English | [日本語](access.ja.md)

Apply the examples through the [CLI](../operations/maintenance.md). NETCONF, Web UI, SNMP and Prometheus follow committed service settings without a daemon restart. Check daemon flag overrides if a listener differs.

## NETCONF / SSH

Provision a dedicated user with the required [role](rbac-guide.md) under `security users user` before enabling access. Keep local CLI access while testing.

```text
set security netconf ssh enabled true
set security netconf ssh port 830
```

By default this listens on loopback. Use `ssh -s -p 830 USER@127.0.0.1 netconf` with the configured username to check for a NETCONF hello. Use candidate → validate → commit; `startup` is not advertised. See [XPath interoperability](netconf-xpath-interop.md).

## gRPC / Web API

The local CLI uses `/run/arca-router/routerd.sock`. For remote gRPC, configure TLS and client identity mapping using the [transport policy](../operations/compatibility.md). For Web API access, bind HTTP to loopback and terminate remote TLS at a reverse proxy.

With Web UI enabled on port 8080 and a read-only user named `monitor`, let curl prompt for the password:

```bash
curl -u monitor http://127.0.0.1:8080/api/nms/v1/status
curl -u monitor http://127.0.0.1:8080/api/nms/v1/telemetry/paths
```

For unattended collection use `--web-api-token-file` with mode `0600`, hashed tokens and a read-only role. See [observability](../operations/observability.md) for token rotation and SNMP.

## Prometheus

```text
set system services prometheus enabled true
set system services prometheus listen-address 127.0.0.1
set system services prometheus port 9090
```

```bash
curl -fsS http://127.0.0.1:9090/healthz
curl -fsS http://127.0.0.1:9090/metrics | grep '^arca_routerd_up'
arca show telemetry paths live
```

Check the health response and `arca_routerd_up` separately from packet forwarding.
