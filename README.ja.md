# arca-router

[English](README.md) | 日本語

[![Build and Test](https://github.com/akam1o/arca-router/actions/workflows/build.yml/badge.svg?branch=main)](https://github.com/akam1o/arca-router/actions/workflows/build.yml)
[![Release](https://github.com/akam1o/arca-router/actions/workflows/release.yml/badge.svg)](https://github.com/akam1o/arca-router/actions/workflows/release.yml)

## Junos ライクな設定構文を備えた高性能ソフトウェアルータ

arca-router は、高速パケット転送を担う VPP（Vector Packet Processing）と動的ルーティングを担う FRR（Free Range Routing）を基盤とする Linux ソフトウェアルータです。

`arca` CLI から VPP と FRR を共通の Junos ライクな `set` 構文で設定できます。変更差分を確認・検証してからまとめてコミットできるほか、NETCONF、gRPC、Web API による自動化にも対応しています。

- [パッケージをダウンロードする](https://github.com/akam1o/arca-router/releases)
- [クイックスタート：初めての疎通確認](docs/getting-started/quick-start.ja.md)
- [既存のルータをアップグレードする](docs/operations/maintenance.ja.md)
- [マニュアル一覧](docs/README.ja.md)

> **[v1.8.1](CHANGELOG.md)** — Debian 12・13（amd64）、VPP **26.10 系** が対象です。SQLite スキーマ 3 は既定で **100 世代** を保持します。設定ステートメントを Junos MX の階層に合わせ、`rollback N` は `commit` で反映するようになりました。v1.7 は v1.8.0 以降でコミットした設定を読み込めません。更新前に[移行・復旧手順](docs/operations/maintenance.ja.md#sqlite-startup)、[バックアップと証明書管理](docs/operations/backup-certificates.ja.md)、[検証結果と制約](docs/operations/readiness.ja.md)を確認してください。

## 主な機能

- **安全な設定管理**：候補設定の差分確認、`commit check` による検証、`commit confirmed` による自動切り戻し、世代履歴やバックアップからの復元に対応します。
- **ルーティングとオーバーレイ**：IPv4/IPv6 静的経路、BGP（経路ポリシー・[RPKI・IPv4 FlowSpec](docs/configuration/bgp.ja.md)）、OSPF、IS-IS、BFD、VRRP、VRF、MPLS/SR、EVPN/VXLAN（802.1Q・QinQ・マルチホーミング含む）を設定できます。
- **転送・アドレス変換・帯域制御**：[NAT44・NAT64](docs/configuration/advanced.ja.md)、IPv4/IPv6 ステートレスフィルター、LACP、VRF ごとの L3 VLAN、[VPP 出力ポリシングおよび AF_PACKET での Linux シェーピング](docs/configuration/advanced.ja.md#qos)、IPFIX と `arca show top-talkers` に対応します。
- **自動化と監視**：NETCONF（RFC 6241・`:xpath` 対応）、gRPC（mTLS・RBAC）、Ansible、Web API で自動化できます。CLI、Prometheus、Grafana、SNMP、経路監視（`--route-watch`）で状態を把握できます。

## 設定例

### eBGP ピア接続

専用ポートを `ge-0/0/0` に割り当て、AS 65001 から AS 65002 に接続する例です。

```text
set interfaces ge-0/0/0 unit 0 family inet address 192.0.2.1/30
set routing-options autonomous-system 65001
set routing-options router-id 192.0.2.1
set protocols bgp group WAN type external
set protocols bgp group WAN neighbor 192.0.2.2 peer-as 65002
```

対向設定、経路ポリシー、確認手順は [BGP 設定ガイド](docs/configuration/bgp.ja.md)を参照してください。

### EVPN-VXLAN オーバーレイ

FRR が学習した VTEP と MAC を VPP に同期する動的 L2 VNI の例です（`ge-0/0/0` にアンダーレイアドレス、`ge-0/0/1` にテナント側ポートを割り当てた構成）。

```text
set protocols evpn vni 10020 type l2
set protocols evpn vni 10020 bridge-domain br20
set protocols evpn vni 10020 source-interface ge-0/0/0
set protocols evpn vni 10020 source-address 192.0.2.1
set protocols evpn vni 10020 access-interface ge-0/0/1
```

動的 EVPN、Symmetric IRB、802.1Q/QinQ アクセス、マルチホーミングの詳細は [EVPN / VXLAN 設定](docs/configuration/advanced.ja.md#evpn--vxlan)と [VXLAN・EVPN ラボ](docs/development/vxlan-lab.ja.md)を参照してください。

## アーキテクチャ

```mermaid
flowchart TD
    CLI["arca CLI"] -->|gRPC| D
    N["NETCONF / gRPC / Web API"] --> D
    D["arca-routerd"] <--> S["SQLite / etcd"]
    D -->|frr-reload.py| F["FRRouting"]
    D -->|Binary API| V["VPP"]
    F <--> K["Linux kernel"]
    K <-->|LCP / Netlink| V
    V <--> P["Dataplane NICs"]
```

`arca-routerd` は別サービスとして動作する VPP と FRR を管理します。起動時には保存済みの running 設定を再適用し、`/etc/arca-router/arca-router.conf` はデータストアが空の場合にのみ読み込みます。

## 対応環境

| 項目 | 要件 |
| --- | --- |
| Linux (x86_64) | Debian 12 / 13 |
| [FD.io VPP](https://fd.io/) | 26.10（Debian は `fdio/2610` を使用） |
| [FRRouting（FRR）](https://frrouting.org/) | 8.4 以上（Debian は `frr-pythontools` が必要） |
| NIC | `af_packet` (Linux / virtio), `avf` (Intel VF), `rdma` (Mellanox) |

実装範囲とラボ検証の実績は[機能対応表](docs/reference/feature-matrix.ja.md)で確認できます。

## クイックスタート

1. 管理用 NIC とは別に、転送専用 NIC を 2 本備えた VM を用意します。管理用 NIC は VPP に割り当てません。
2. [VPP、FRR、arca-router をインストール](docs/getting-started/install.ja.md)します。
3. [ポートを割り当て、2 台のホスト間で ping を確認](docs/getting-started/quick-start.ja.md)します。

## ドキュメント

- [導入手順と機能対応表](docs/getting-started/install.ja.md)
- [設定ガイド（静的経路・OSPF・BFD・VRRP）](docs/configuration/routing.ja.md) · [BGP](docs/configuration/bgp.ja.md) · [応用設定（VRF・MPLS・EVPN・NAT・QoS）](docs/configuration/advanced.ja.md)
- [設定仕様](SPEC.ja.md) · [設定例](examples/)
- [運用（変更・復元・アップグレード）](docs/operations/maintenance.ja.md) · [バックアップと証明書](docs/operations/backup-certificates.ja.md) · [障害調査](docs/operations/troubleshooting.ja.md)
- [自動化・監視・セキュリティ](docs/automation/access.ja.md)
- [全マニュアル一覧](docs/README.ja.md)

## 開発

Linux で [go.mod](go.mod) 指定の Go を用意し、`make build` と `make test` を実行します。

- [開発ガイド](docs/development/development.md)
- [スケール・復旧・アップグレード検証記録](docs/development/scale-and-recovery-labs.ja.md)
- [コントリビュート](CONTRIBUTING.md)
- [変更履歴](CHANGELOG.md)
- [ロードマップ](ROADMAP.ja.md)

## サポートとライセンス

- [サポート](SUPPORT.md)
- [脆弱性の報告](SECURITY.md)
- [Apache License 2.0](LICENSE)
