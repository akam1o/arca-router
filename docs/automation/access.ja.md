# 管理アクセスと監視

[English](access.md) | 日本語

[CLI](../operations/maintenance.ja.md) から設定します。NETCONF、Web UI、SNMP、Prometheus はコミットに追従し、再起動は不要です。待ち受け先が想定と違う場合は起動オプションも確認してください。

## NETCONF / SSH

`security users user` に必要な[ロール](rbac-guide.md)を持つ専用ユーザーを準備します。確認中はローカル CLI への接続を維持してください。

```text
set security netconf ssh enabled true
set security netconf ssh port 830
```

既定の待ち受けはループバックです。`ssh -s -p 830 USER@127.0.0.1 netconf` の USER を設定済みユーザー名に置き換え、NETCONF の hello を確認します。candidate → validate → commit の順に操作します。`startup` は広告されません。[XPath 相互運用性](netconf-xpath-interop.ja.md)も参照してください。

## gRPC / Web API

ローカル CLI は `/run/arca-router/routerd.sock` を使います。リモート gRPC では[通信設定](../operations/compatibility.md)に従い TLS とクライアント識別情報の対応付けを設定します。Web API の HTTP はループバックに限定し、外部接続の TLS はリバースプロキシで終端します。

Web UI を 8080 番で有効にし、読み取り専用ユーザー `monitor` を用意した例です。パスワードは curl のプロンプトで入力します。

```bash
curl -u monitor http://127.0.0.1:8080/api/nms/v1/status
curl -u monitor http://127.0.0.1:8080/api/nms/v1/telemetry/paths
```

自動収集には `--web-api-token-file` を使い、権限 `0600`、ハッシュ化したトークン、読み取り専用ロールを設定します。トークン更新と SNMP は[監視ガイド](../operations/observability.md)を参照してください。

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

ヘルスチェックの応答と `arca_routerd_up` を確認し、パケット転送は別途検証します。
