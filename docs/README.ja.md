# arca-router マニュアル

[English](README.md) | 日本語

目的に合わせて手順を選んでください。初めて導入する場合、管理用 NIC は VPP に割り当てる転送用ポートとは別に用意します。

## 初めての導入

1. [動作要件とラボ検証範囲を確認する](reference/feature-matrix.ja.md)
2. [Debian または EL10 に導入する](getting-started/install.ja.md)
3. [ホスト 2 台をつないで転送を確認する](getting-started/quick-start.ja.md)

### OS 別の詳細手順

- [Debian：VPP のセットアップ](vpp-setup-debian.md)
- [Debian：FRR のセットアップ](frr-setup-debian.md)
- [EL10：VPP のビルドとルータの導入](setup-rhel10.md)

## 設定

- [静的経路・OSPF・BFD・VRRP](configuration/routing.ja.md)
- [BGP ピアと受信ポリシー](configuration/bgp.ja.md)
- [ポリシーの設定詳細](policy-options-guide.md)
- [VRF / MPLS / EVPN / VXLAN / QoS](configuration/advanced.ja.md)
- [設定仕様](../SPEC.ja.md)
- [設定の優先順位](config-precedence.md)

## 運用

- [v1.0 の検証結果](operations/readiness.ja.md)
- [CLI・バックアップ・復元・更新](operations/maintenance.ja.md)
- [互換性とアップグレード要件](compatibility.md)
- [症状から障害を調べる](operations/troubleshooting.ja.md)

## 自動化と監視

- [NETCONF・gRPC・Web API・Prometheus](automation/access.ja.md)
- [NETCONF の XPath 相互運用性](netconf-xpath-interop.ja.md)
- [メトリクス・SNMP・テレメトリ](observability.md)
- [Ansible 連携](ansible-integration.md)
- [NMS の例](../examples/nms/README.md)

## セキュリティ

- [セキュリティモデル](security-model.md)
- [ロールベースのアクセス制御（RBAC）](rbac-guide.md)
- [鍵管理](key-management.md)

## 設計

- [アーキテクチャ](../README.ja.md)
- [データストア](datastore-design.md)
- [Linux Control Plane（LCP）](lcp-design.md)
- [FRR・VPP 間の経路同期](frr-vpp-route-sync.md)

## 開発とリリース

- [ビルドとテスト](development.md)
- [2〜3 台の VM で VXLAN と EVPN を検証する](vxlan-lab.ja.md)
- [govpp と VPP の互換性](govpp-compatibility.md)
- [JSON Schema の規約](json-schema-convention.md)
- [リリース手順](release-process.md)
- [変更履歴](../CHANGELOG.md)
- [ロードマップ](../ROADMAP.md)

## 旧版のリリース記録

以下は当時の記録です。v0.20.x には上記の導入・更新手順を使用してください。

- [v0.11 未完了の検証項目](v0.11-deferred-gates.ja.md)
- [v0.10 運用手順](v0.10-operational-runbook.ja.md)
- [v0.10 リリース準備](v0.10-release-readiness.ja.md)
- [v0.10 リリース判定](v0.10-release-signoff.ja.md)
