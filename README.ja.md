# arca-router

[English](README.md) | 日本語

[![Build and Test](https://github.com/akam1o/arca-router/actions/workflows/build.yml/badge.svg?branch=main)](https://github.com/akam1o/arca-router/actions/workflows/build.yml)

[![Release](https://github.com/akam1o/arca-router/actions/workflows/release.yml/badge.svg)](https://github.com/akam1o/arca-router/actions/workflows/release.yml)

## Junos ライクな設定構文を備えた高性能ソフトウェアルータ

arca-router は、高速パケット転送を担う VPP（Vector Packet Processing）と動的ルーティングプロトコルを担う FRR（Free Range Routing）を基盤とする Linux ソフトウェアルータです。

`arca` CLI では、VPP と FRR を Junos ライクな共通の `set` 構文で設定できるため、高性能な Linux ルータの導入と運用が容易になります。両方の変更をまとめて確認・コミットでき、NETCONF や gRPC による自動化にも対応しています。

- [パッケージをダウンロードする](https://github.com/akam1o/arca-router/releases)
- [初めての疎通確認](docs/getting-started/quick-start.ja.md)
- [既存のルータをアップグレードする](docs/operations/maintenance.ja.md)
- [マニュアル一覧](docs/README.ja.md)

> **[v1.7.0](CHANGELOG.md)** — Debian 12・13（amd64）、VPP **26.10 系** が対象です。SQLite スキーマ 3 で既定 **100 世代** を保持します。更新前に[移行・復旧手順](docs/operations/maintenance.ja.md#sqlite-startup)、[バックアップ手順](docs/operations/backup-certificates.ja.md)、[転送性能の制約](docs/operations/readiness.ja.md)を確認してください。

経路起点の検証と受信制御には [RPKI と IPv4 FlowSpec](docs/configuration/bgp.ja.md) を使用できます。
アドレス変換は [NAT44 と NAT64](docs/configuration/advanced.ja.md) を参照してください。

IPFIX と `arca show top-talkers` で通信量の多い送信元を確認できます。[帯域制御](docs/configuration/advanced.ja.md#qos)は VPP の出力ポリシングと、AF_PACKET ポートでの Linux による 2 クラスのシェーピングに対応しています。

EVPN のアクセス側では 802.1Q と QinQ を使用できます。VRF ごとの L3 VLAN、LACP active/passive、IPv4・IPv6 のステートレスフィルターは [Ethernet の設定例](docs/configuration/advanced.ja.md)を参照してください。

## 主な機能

- 設定変更の差分を確認し、検証してからコミット。過去の設定にも復元できます。
- IPv4/IPv6 ルーティング、BGP ポリシー、OSPF、BFD、VRRP、ルーティングインスタンスを設定できます。
- CLI でインターフェースと経路を確認し、Prometheus、SNMP、Web UI で監視できます。

## 設定例：eBGP 接続の片側

専用ポートを `ge-0/0/0` に割り当て、AS 65001 から AS 65002 に接続する例です。

```text
set interfaces ge-0/0/0 unit 0 family inet address 192.0.2.1/30
set routing-options autonomous-system 65001
set routing-options router-id 192.0.2.1
set protocols bgp group WAN type external
set protocols bgp group WAN neighbor 192.0.2.2 peer-as 65002
```

対向設定、経路ポリシー、確認方法は [BGP ラボ](docs/configuration/bgp.ja.md)を参照してください。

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

`arca-routerd` は別サービスとして動作する VPP と FRR を管理します。起動時には保存済みの running 設定を再適用します。設定ファイルは running 設定がない場合に読み込みます。

## 対応環境

| 項目 | 要件 |
| --- | --- |
| Linux (x86_64) | Debian 12 / 13 |
| [FD.io VPP](https://fd.io/) | 26.10（Debian は `fdio/2610` を使用） |
| [FRRouting（FRR）](https://frrouting.org/) | 8.4 以上（Debian は `frr-pythontools` が必要） |
| NIC | `af_packet` (Linux / virtio), `avf` (Intel VF), `rdma` (Mellanox) |

ラボ検証の範囲は[機能対応表](docs/reference/feature-matrix.ja.md)で確認できます。

## クイックスタート

1. 管理用 NIC とは別に、転送専用 NIC を 2 本備えた VM を用意します。管理用 NIC は VPP に割り当てません。
2. [VPP、FRR、arca-router をインストール](docs/getting-started/install.ja.md)。
3. [ポートを割り当て、2 台のホスト間で ping を確認](docs/getting-started/quick-start.ja.md)。

## ドキュメント

- [設定ガイド](docs/configuration/routing.ja.md)
- [設定仕様](SPEC.ja.md)
- [設定例](examples/)
- [バックアップと復元](docs/operations/maintenance.ja.md)
- [障害調査](docs/operations/troubleshooting.ja.md)
- [自動化と監視](docs/automation/access.ja.md)
- [全マニュアル](docs/README.ja.md)

## 開発

Linux で [go.mod](go.mod) 指定の Go を用意し、`make build` と `make test` を実行します。

- [開発ガイド](docs/development.md)
- [コントリビュート](CONTRIBUTING.md)
- [変更履歴](CHANGELOG.md)
- [ロードマップ](ROADMAP.ja.md)

## サポートとライセンス

- [サポート](SUPPORT.md)
- [脆弱性の報告](SECURITY.md)
- [Apache License 2.0](LICENSE)
