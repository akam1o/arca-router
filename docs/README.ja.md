# arca-router マニュアル

[English](README.md) | 日本語

目的に合わせて手順を選んでください。導入時は、管理用 NIC を VPP に割り当てる転送用ポートとは別に用意します。

## 導入

1. [機能対応表とラボ検証実績](reference/feature-matrix.ja.md)
2. [Debian へのインストール](getting-started/install.ja.md)
3. [クイックスタート：ホスト 2 台の疎通確認](getting-started/quick-start.ja.md)

### Debian のサービス設定

- [Debian：VPP のセットアップ](getting-started/vpp-setup-debian.md)
- [Debian：FRR のセットアップ](getting-started/frr-setup-debian.md)

## 設定

- [静的経路・OSPF・BFD・VRRP](configuration/routing.ja.md)
- [BGP ピア・RPKI・FlowSpec・ポリシー](configuration/bgp.ja.md)
- [VRF・MPLS・SR・EVPN/VXLAN・NAT・QoS・IPFIX・Ethernet](configuration/advanced.ja.md)
- [ポリシーの設定詳細](configuration/policy-options-guide.md)
- [設定の優先順位](configuration/config-precedence.md)
- [設定仕様](../SPEC.ja.md)

## 運用

- [設定変更・復元・アップグレード](operations/maintenance.ja.md)
- [設定バックアップ・確認付きコミット・証明書管理](operations/backup-certificates.ja.md)
- [症状別トラブルシューティング](operations/troubleshooting.ja.md)
- [互換性とアップグレード要件](operations/compatibility.md)
- [メトリクス・SNMP・テレメトリ](operations/observability.md)
- [検証結果（v1.0～v1.3）](operations/readiness.ja.md)

## 自動化とセキュリティ

- [管理アクセスと監視（NETCONF・gRPC・Web API・Prometheus）](automation/access.ja.md)
- [NETCONF の XPath 相互運用性](automation/netconf-xpath-interop.ja.md)
- [Ansible 連携](automation/ansible-integration.md)
- [セキュリティモデル](automation/security-model.ja.md)
- [ロールベースのアクセス制御（RBAC）](automation/rbac-guide.md)
- [SSH ホスト鍵管理](automation/key-management.md)
- [NMS の例](../examples/nms/README.md)

## 設計

- [アーキテクチャ概要](../README.ja.md#アーキテクチャ)
- [データストア設計](architecture/datastore-design.md)
- [Linux Control Plane（LCP）](architecture/lcp-design.md)
- [FRR・VPP 間の経路同期](architecture/frr-vpp-route-sync.md)

## 開発と検証

- [開発ガイド](development/development.md)
- [スケール・復旧・アップグレード検証記録](development/scale-and-recovery-labs.ja.md)
- [v1.4 監視・診断機能の記録](development/v1.4-monitoring.ja.md)
- [v1.5 セキュリティ機能の棚卸し](development/v1.5-security.ja.md)
- [2〜3 台の VM で VXLAN と EVPN を検証する](development/vxlan-lab.ja.md)
- [物理 NIC が必要な検証リスト](development/physical-nic-lab.ja.md)
- [govpp と VPP の互換性](development/govpp-compatibility.md)
- [JSON Schema の規約](development/json-schema-convention.md)
- [リリース手順](development/release-process.md)
- [変更履歴](../CHANGELOG.md)
- [ロードマップ](../ROADMAP.ja.md)

## 旧版の記録

以下は過去のリリース時の記録です。v1.x には上記の導入・更新手順を使用してください。

- [v0.11 未完了の検証項目](archive/v0.11-deferred-gates.ja.md)
- [v0.10 運用手順](archive/v0.10-operational-runbook.ja.md)
- [v0.10 リリース準備](archive/v0.10-release-readiness.ja.md)
- [v0.10 リリース判定](archive/v0.10-release-signoff.ja.md)
