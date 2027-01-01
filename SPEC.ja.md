# arca-router 設定仕様（v1.x）

このドキュメントは arca-router の設定構文とセマンティクスを定義します。

[English](SPEC.md)

## 概要

arca-router は Junos 風の `set` コマンド構文を採用しています。設定は以下の方法で管理します。

1. **統合デーモン (`arca-routerd`)**: 別サービスで動作する VPP と FRR を管理し、NETCONF、gRPC、Prometheus、Web UI、SNMP を提供
2. **対話型 CLI (`arca`)**: gRPC シンクライアントによる運用コマンドと candidate/running 設定ワークフロー
3. **NETCONF/SSH**: NETCONF（RFC 6241）によるリモート設定。デーモンに内蔵され、同じ datastore/engine を利用
4. **ファイルブートストラップ**: 設定済み datastore に running 設定がない場合のみ、起動時に `/etc/arca-router/arca-router.conf` を読み込み

### 設定例

- [ルーティング設定ラボ](docs/configuration/routing.ja.md)
- [BGP ラボ](docs/configuration/bgp.ja.md)

### アーキテクチャ

- **構造体ファースト設定モデル**: 設定は Go 構造体（`internal/model.RouterConfig`）で表現。テキストはシリアライズの一形式。
- **SQLite または etcd candidate/running datastore**: single-node では SQLite が標準。clustered deployment では etcd を選択できます。
- **差分ベースエンジン**: 設定エンジン（`internal/engine`）が running/candidate の最小差分を計算し、変更箇所のみ適用。
- **プラグインベース サウスバウンド**: VPP / FRR は `engine.Plugin` 実装として、それぞれ関連する差分のみを受け取る。
- **FRR apply**: arca-routerd は `/etc/frr/frr.conf` を書き出し、`vtysh --dryrun --inputfile` で検証して `frr-reload.py` で適用。[FRR apply backend](#frr-apply-backend) を参照。
- **起動時の再適用**: 起動時に保存済み running configuration を VPP と FRR へ再適用し、VPP 再起動やホスト再起動後もインターフェース、アドレス、LCP pair、経路を復旧。
- **gRPC 内部 API**: `arca` は Unix ソケット gRPC（`api/v1/router.proto`、デフォルト `/run/arca-router/routerd.sock`）経由でデーモンと通信。
- **2 フェーズコミット**: 全プラグイン検証 → 全プラグイン適用 → 障害時ロールバック。
- **Advanced and parity configuration model**: clustering、MPLS、VRRP、routing instances、class of service、Web UI service settings、IPv6 parity、BFD を構造体ファースト model と diff engine で扱います。
- **Cluster datastore selection**: `arca-routerd` と embedded NETCONF は同じ SQLite または etcd datastore backend を共有します。
- **Observability**: 任意で Prometheus `/metrics`、`/healthz`、認証付き config validate/commit API を備えた Web UI dashboard、read-only SNMPv2c、パッケージ同梱 Grafana dashboard を提供。

この仕様で扱うコマンド名は `arca-routerd` と `arca` のみです。廃止済みの command entrypoint はメンテナンス対象外です。

> v1.x は VPP 26.10 系が必須です。更新前に以下を実施してください。
>
> 1. [互換性を確認する](docs/operations/compatibility.md)
> 2. [設定をバックアップする](docs/operations/maintenance.ja.md)

---

## 目次

1. [設定構文](#configuration-syntax)
2. [システム設定](#system-configuration)
3. [インターフェース設定](#interface-configuration)
4. [ルーティングオプション](#routing-options)
5. [プロトコル](#protocols)
   - [BGP](#bgp-configuration)
   - [OSPF](#ospf-configuration)
   - [BFD](#bfd-configuration)
   - [スタティックルート](#static-routes)
6. [Policy Options](#policy-options)
   - [Prefix Lists](#prefix-lists)
   - [Policy Statements](#policy-statements)
7. [Advanced v0.6 Configuration](#advanced-v06-configuration)
8. [Overlay v0.8 Configuration](#overlay-v08-configuration)
9. [セキュリティ](#security)
   - [NETCONF サーバ](#netconf-server)
   - [ユーザ管理](#user-management)
   - [レート制限](#rate-limiting)
10. [設定ワークフロー](#configuration-workflow)
11. [例](#examples)
12. [実行時オプションと Observability](#runtime-options-and-observability)
13. [運用コマンド](#operational-commands)
14. [設定の妥当性確認](#設定の妥当性確認)
15. [トラブルシューティング](#トラブルシューティング)
16. [参照](#参照)
17. [バージョン履歴](#バージョン履歴)

---

<a id="configuration-syntax"></a>
## 設定構文

### 基本形式

すべての設定コマンドは Junos 風の `set` 構文です。

```
set <hierarchy-path> <value>
```

**階層（Hierarchy）の例**:
- System-level: `set system ...`
- Interface-level: `set interfaces ...`
- Routing-level: `set routing-options ...`
- Protocol-level: `set protocols ...`
- Policy-level: `set policy-options ...`
- SNMP-level: `set snmp ...`
- Security-level: `set security ...`

**コメント**:
```
# This is a comment (line starting with #)
```

**空白**: 複数のスペース/タブは 1 つのスペースとして扱います。

**大文字・小文字**: 設定キーは大文字小文字を区別します。

<a id="syntax-compatibility"></a>
### 構文の互換性（1.8 より前の書き方）

v1.8.0 から、下表のステートメントは Junos MX の階層に合わせています。以前の書き方も `set`、`delete`、`load`、起動時の設定ファイルで引き続き受け付け、入力時に現在の書き方へ書き換えます。`show configuration`、`show | compare`、エクスポート、candidate は常に現在の書き方です。以前の書き方は Tab 補完と `?` の候補には出ず、`edit` で移動することもできません。

| 以前の書き方（引き続き受け付ける） | 現在の書き方 |
|---|---|
| `set security users user <name> role <admin\|operator\|read-only>` | `set system login user <name> class <super-user\|operator\|read-only>` |
| `set security users user <name> password <password>` | `set system login user <name> authentication plain-text-password-value <password>`（`encrypted-password` として保存） |
| `set security users user <name> ssh-key "<key>"` | `set system login user <name> authentication <ssh-ed25519\|ssh-ecdsa\|ssh-rsa> "<key>"` |
| `set security netconf ssh enabled true` | `set system services netconf ssh` |
| `set security netconf ssh enabled false` | `set system services netconf ssh disable` |
| `set security netconf ssh <listen-address\|port> <value>` | `set system services netconf ssh <listen-address\|port> <value>` |
| `set system services snmp enabled true` | `set snmp` |
| `set system services snmp enabled false` | `set snmp disable` |
| `set system services snmp community <community>` | `set snmp community <community> authorization read-only` |
| `set system services snmp <listen-address\|port> <value>` | `set snmp <listen-address\|port> <value>` |
| `set interfaces <name> ether-options 802.3ad <aeN>` | `set interfaces <name> gigether-options 802.3ad <aeN>` |
| `... static route <prefix> next-hop <addr> distance <n>` | `... static route <prefix> preference <n>` |
| `... static route <prefix> next-hop <addr> bfd [profile <p>] [source <addr>] [multi-hop]` | `... static route <prefix> bfd-liveness-detection [profile <p>] [local-address <addr>] [multihop]` |
| `... neighbor <addr> bfd [profile <p>]`、`... area <id> interface <name> bfd [profile <p>]` | `... bfd-liveness-detection [profile <p>]` |
| `set class-of-service forwarding-class <name> queue <n>` | `set class-of-service forwarding-classes class <name> queue-num <n>` |
| `set class-of-service traffic-control-profile <name> ...` | `set class-of-service traffic-control-profiles <name> ...` |

意味が異なる点:

- 以前の 1 行形式のスタティックルート（`route <prefix> next-hop <addr> distance <n> bfd ...`）は、従来どおりルート全体を置き換えます。現在の書き方では `next-hop`、`preference`、`bfd-liveness-detection` は独立したステートメントなので、1 つを設定しても他は残ります。
- 以前の `system services snmp` ステートメントは、従来どおり `enabled true` 以外では SNMP を有効化しません。現在の書き方では、`snmp disable` がない限り `snmp` 配下のステートメントがあればエージェントが動作します。
- `encrypted-password` は Argon2id ハッシュだけを受け付けます。平文のパスワードは `plain-text-password`（プロンプト入力）または `plain-text-password-value` で入力します。入力時にハッシュ化するため、candidate に平文は残りません。

NETCONF の XML と YANG のデータモデル（`models/arca-router.yang`）は変更していません。

<a id="junos-statement-forms"></a>
### arca-router 独自ステートメントの Junos 形式

Junos では複数のステートメントに分かれる設定を 1 つにまとめているものは、arca-router の書き方を残しています。v1.8.0 からは、これらも Junos の書き方で入力できます。扱いは上の「以前の書き方」と同じで、入力時に書き換え、補完候補には右側の書き方だけが出ます。

| Junos の書き方（入力できる） | 保存・表示される書き方 |
|---|---|
| `set system max-configuration-rollbacks <0-49>` | `set system configuration-database max-configurations <N+1>` |
| `set routing-options validation group <name> session <address> port <port>` | `set protocols bgp rpki-cache <address>:<port>` |
| `set routing-options rib inet.0 static route <IPv4 プレフィックス> ...` | `set routing-options static route <IPv4 プレフィックス> ...` |
| `set routing-options rib inet6.0 static route <IPv6 プレフィックス> ...` | `set routing-options static route <IPv6 プレフィックス> ...` |
| `set interfaces <name> unit <n> family iso address <NET>` | `set protocols isis net <NET>` |
| `set firewall filter <name> ...` | `set firewall family inet filter <name> ...` |

制限:

- `max-configuration-rollbacks` はロールバック用の世代数、`max-configurations` は現在の設定も含めた数なので、N+1 になります。
- RPKI キャッシュと IS-IS の NET は 1 つだけ保持します。validation のグループ名は保存しません。`port` は必須で、ほかのセッションオプションはエラーになります。
- `rib` に指定できるのは `inet.0` と `inet6.0` で、プレフィックスはそのファミリーのものに限ります。プレフィックスを付けない `delete routing-options rib <table> static` は書き換えません。
- `family iso` で指定したインターフェース名は保存しません。

次のステートメントには Junos の書き方がありません。Junos の同名ステートメントと意味が異なるか、対応するものがないためです。

| ステートメント | 理由 |
|---|---|
| `protocols vrrp group <id> ...` | Junos の VRRP は `interfaces ... address <a> vrrp-group <id>` の下に設定し、グループ番号はインターフェースごとです。arca-router のグループ番号はルーター全体で一意で、グループの側でインターフェースを指定します。 |
| `policy-options ... from as-path <regex>`、`then community <value>` | Junos ではこの位置に `as-path` や `community` オブジェクトの名前を書きます。正規表現や値を直接書く形と区別できません。 |
| `protocols ospf router-id`、`protocols ospf3 router-id` | arca-router の拡張です。Junos と同じ `routing-options router-id` も使えます。 |
| `system services web-ui`、`system services prometheus`、`chassis cluster`、`protocols bfd`、`protocols evpn vni`、`protocols segment-routing`、`protocols bgp flowspec`、`forwarding-options nat44`、`nat64`、`ipfix`、`security rate-limit` | 同じ意味を持つ Junos MX のステートメントがありません。 |

---

<a id="system-configuration"></a>
## システム設定

### ホスト名

**構文**:
```
set system host-name <hostname>
```

**パラメータ**:
- `<hostname>`: 文字列（英数字 + ハイフン、1-63 文字）

**例**:
```
set system host-name arca-router-01
```

**デフォルト**: `localhost`

---

<a id="interface-configuration"></a>
## インターフェース設定

### リンク集約、タグ付きユニット、フィルター

物理メンバーに `gigether-options 802.3ad ae0`、集約側に `aggregated-ether-options lacp active` または `passive` を指定します。少なくとも片側は active にします。メンバーにユニットは設定できません。物理ポートまたは集約側で `unit 7 vlan-id 20` のようにユニット番号と VLAN ID を独立して指定します。`set routing-instances BLUE interface ae0.7` でタグ付きユニットを VRF に割り当てます。省略時はデフォルトルーティングテーブルを使用します。

`firewall family <inet|inet6> filter NAME term TERM` の `from` で送受信 CIDR、プロトコル、TCP・UDP ポートを指定します。宣言順で最初に一致した term の `then accept` または `then discard` を適用します。ユニットの `family <inet|inet6> filter <input|output> NAME` で適用した family は、不一致のパケットを破棄します。接続状態は追跡しません。

[設定例と変更時の制約](docs/configuration/advanced.ja.md)

### インターフェース命名規則

- `ge-X/Y/Z`: Gigabit Ethernet（1 GbE）
- `xe-X/Y/Z`: 10 Gigabit Ethernet（10 GbE）
- `et-X/Y/Z`: 100 Gigabit Ethernet（100 GbE）

各フィールドの意味:
- `X`: FPC（Flexible PIC Concentrator）スロット
- `Y`: PIC（Physical Interface Card）スロット
- `Z`: ポート番号

### 説明（Description）

**構文**:
```
set interfaces <name> description <text>
```

**パラメータ**:
- `<name>`: インターフェース名（例: `ge-0/0/0`）
- `<text>`: 説明文（任意の文字列）

**例**:
```
set interfaces ge-0/0/0 description "WAN Uplink to ISP"
set interfaces ge-0/0/1 description "LAN Interface"
```

### IP アドレス（IPv4）

**構文**:
```
set interfaces <name> unit <unit-number> family inet address <cidr>
```

**パラメータ**:
- `<name>`: インターフェース名
- `<unit-number>`: 論理ユニット番号（0-4095）
- `<cidr>`: CIDR 表記の IPv4 アドレス（例: `192.168.1.1/24`）

**例**:
```
set interfaces ge-0/0/0 unit 0 family inet address 10.0.1.1/24
set interfaces ge-0/0/0 unit 100 family inet address 172.16.1.1/28
```

### IP アドレス（IPv6）

**構文**:
```
set interfaces <name> unit <unit-number> family inet6 address <cidr>
```

**パラメータ**:
- `<name>`: インターフェース名
- `<unit-number>`: 論理ユニット番号（0-4095）
- `<cidr>`: CIDR 表記の IPv6 アドレス（例: `2001:db8::1/64`）

**例**:
```
set interfaces ge-0/0/0 unit 0 family inet6 address 2001:db8:1::1/64
set interfaces ge-0/0/1 unit 0 family inet6 address 2001:db8:2::1/64
```

### ハードウェアマッピング

インターフェースは `/etc/arca-router/hardware.yaml` により物理 NIC にマッピングされます。

```yaml
interfaces:
  - name: "ge-0/0/0"
    pci: "0000:03:00.0"
    driver: "avf"          # Intel AVF driver
    description: "WAN Uplink"
  - name: "ge-0/0/1"
    pci: "0000:03:00.1"
    driver: "avf"
    description: "LAN Interface"
  - name: "ge-0/0/2"
    pci: "0000:00:07.0"
    driver: "af_packet"    # Kernel netdev (e.g. virtio NIC in a VM)
    description: "Lab link"
```

**対応ドライバ**:
- `avf`: Intel Adaptive Virtual Function（Intel NIC で推奨）。VF は `vfio-pci` に bind しておく必要があります。arca-routerd は VPP のデバイス基盤と `iavf` ドライバ（`dev_attach` + `dev_create_port_if`）で VF を接続します。`iavf` は Debian では `vpp-drivers` パッケージ に含まれます。従来の `avf` plugin は VPP 26.10 で削除されました。
- `rdma`: Mellanox の RDMA 対応 NIC
- `af_packet`: 指定した PCI アドレスの NIC の kernel netdev に VPP を接続します（VM の virtio NIC など）。arca-routerd は VPP の L3 MTU を host netdev の MTU に合わせ、VPP interface と LCP tap に安定した MAC `02:fe:<host MAC の下位 4 byte>` を使い、host netdev の ARP と IPv6 アドレス自動生成を無効化します。host netdev は VPP 専用とし、管理用 NIC は使わないでください。

**PCI アドレスの確認**:
```
lspci | grep Ethernet
```

---

<a id="routing-options"></a>
## ルーティングオプション

### AS 番号（Autonomous System）

**構文**:
```
set routing-options autonomous-system <asn>
```

**パラメータ**:
- `<asn>`: AS 番号（1-4294967295）

**例**:
```
set routing-options autonomous-system 65000
```

**利用**: BGP

### Router ID

**構文**:
```
set routing-options router-id <ip-address>
```

**パラメータ**:
- `<ip-address>`: IPv4 アドレス（ルータ識別子として使用）

**例**:
```
set routing-options router-id 10.0.1.1
```

**利用**: BGP, OSPF

**推奨**: ループバック、または安定したインターフェースの IP を使用してください。

<a id="static-routes"></a>
### スタティックルート

**構文**:
```
set routing-options static route <prefix> next-hop <ip-address>
set routing-options static route <prefix> preference <value>
set routing-options static route <prefix> bfd-liveness-detection
set routing-options static route <prefix> bfd-liveness-detection local-address <ip-address>
set routing-options static route <prefix> bfd-liveness-detection profile <profile-name>
set routing-options static route <prefix> bfd-liveness-detection multihop
```

**パラメータ**:
- `<prefix>`: 宛先プレフィックス（CIDR）
- `<ip-address>`: 次ホップ IP アドレス
- `<value>`: 任意の preference（1-255、デフォルト: 1）。FRR の administrative distance として適用します。
- `<profile-name>`: `protocols bfd profile` 配下に定義済みの profile 名

各ステートメントはルートの属性を 1 つずつ設定するため、ネクストホップを変更しても preference と BFD の設定は残ります。1 つのルートに指定できるネクストホップは 1 つです。

**注**: FRR の static route BFD command は administrative distance 付きの形式を持たないため、`preference` と `bfd-liveness-detection` は同時に指定できません。

**例**:
```
# Default route
set routing-options static route 0.0.0.0/0 next-hop 10.0.1.254

# Specific route with a custom preference
set routing-options static route 192.168.100.0/24 next-hop 192.168.1.254
set routing-options static route 192.168.100.0/24 preference 10

# BFD monitored static route
set routing-options static route 203.0.113.0/24 next-hop 192.0.2.2
set routing-options static route 203.0.113.0/24 bfd-liveness-detection local-address 192.0.2.1
set routing-options static route 203.0.113.0/24 bfd-liveness-detection profile fast
```

---

<a id="protocols"></a>
## プロトコル

<a id="bgp-configuration"></a>
### BGP 設定

#### BGP Group

**構文**:
```
set protocols bgp group <group-name> type <type>
```

**パラメータ**:
- `<group-name>`: グループ識別子（英数字）
- `<type>`: `internal`（IBGP）または `external`（EBGP）

**例**:
```
set protocols bgp group IBGP type internal
set protocols bgp group EBGP type external
```

#### BGP Neighbor

**構文**:
```
set protocols bgp group <group-name> neighbor <ip-address> peer-as <asn>
set protocols bgp group <group-name> neighbor <ip-address> description <text>
set protocols bgp group <group-name> neighbor <ip-address> local-address <ip-address>
```

**パラメータ**:
- `<group-name>`: BGP グループ名
- `<ip-address>`: ネイバー IP アドレス
- `<asn>`: ネイバー AS 番号
- `<text>`: 説明文
- `<local-address>`: BGP セッションの送信元 IP

**例**:
```
set protocols bgp group IBGP neighbor 10.0.1.2 peer-as 65001
set protocols bgp group IBGP neighbor 10.0.1.2 description "Internal BGP Peer"
set protocols bgp group IBGP neighbor 10.0.1.2 local-address 10.0.1.1

set protocols bgp group EBGP neighbor 10.0.2.2 peer-as 65002
set protocols bgp group EBGP neighbor 10.0.2.2 description "External BGP Peer - ISP"
```

#### BGP へのポリシー適用

**構文**:
```
set protocols bgp group <group-name> import <policy-name>
set protocols bgp group <group-name> export <policy-name>
```

**パラメータ**:
- `<policy-name>`: 適用する policy-statement 名

**例**:
```
set protocols bgp group EBGP import DENY-PRIVATE
set protocols bgp group EBGP export ANNOUNCE-CUSTOMER
```

ポリシーの定義は [Policy Options](#policy-options) を参照してください。

生成される FRR configuration には `no bgp ebgp-requires-policy` が含まれ、Junos と同様に import/export policy がなくても経路を受信・広告します。`from protocol static`、`direct`、`ospf`、`ospf3` を含む export policy は、BGP address family に対応する `redistribute` を生成します。BGP や policy の変更を適用した後、arca-routerd は BGP peer を soft refresh します。

<a id="ospf-configuration"></a>
### OSPF 設定

#### OSPF Router ID

**構文**:
```
set protocols ospf router-id <ip-address>
```

**パラメータ**:
- `<ip-address>`: IPv4 アドレス（OSPF の router identifier）

**例**:
```
set protocols ospf router-id 10.0.1.1
```

#### OSPF Area Interface

**構文**:
```
set protocols ospf area <area-id> interface <interface-name>
set protocols ospf area <area-id> interface <interface-name> passive
set protocols ospf area <area-id> interface <interface-name> metric <metric>
set protocols ospf area <area-id> interface <interface-name> priority <priority>
```

**パラメータ**:
- `<area-id>`: OSPF エリア ID（ドット表記: `0.0.0.0`、または整数: `0`）
- `<interface-name>`: インターフェース名（例: `ge-0/0/0`）
- `passive`: OSPF Hello を送信しない（任意）
- `<metric>`: リンクメトリック（1-65535、任意）
- `<priority>`: DR 選出優先度（0-255、任意）

**例**:
```
set protocols ospf area 0.0.0.0 interface ge-0/0/0
set protocols ospf area 0.0.0.0 interface ge-0/0/1 passive
set protocols ospf area 0.0.0.0 interface ge-0/0/1 metric 100
set protocols ospf area 0.0.0.0 interface ge-0/0/1 priority 1
```

<a id="bfd-configuration"></a>
### BFD 設定

#### BFD Profile

**構文**:
```
set protocols bfd profile <profile-name> receive-interval <milliseconds>
set protocols bfd profile <profile-name> transmit-interval <milliseconds>
set protocols bfd profile <profile-name> detect-multiplier <multiplier>
set protocols bfd profile <profile-name> echo-mode
set protocols bfd profile <profile-name> passive-mode
```

#### BFD Peer

**構文**:
```
set protocols bfd peer <ip-address> local-address <ip-address>
set protocols bfd peer <ip-address> interface <interface-name>
set protocols bfd peer <ip-address> vrf <routing-instance-name>
set protocols bfd peer <ip-address> multihop
set protocols bfd peer <ip-address> profile <profile-name>
set protocols bfd peer <ip-address> receive-interval <milliseconds>
set protocols bfd peer <ip-address> transmit-interval <milliseconds>
set protocols bfd peer <ip-address> detect-multiplier <multiplier>
set protocols bfd peer <ip-address> echo-mode
set protocols bfd peer <ip-address> passive-mode
set protocols bfd peer <ip-address> shutdown
```

#### BFD Protocol Binding

**構文**:
```
set protocols bgp group <group-name> neighbor <ip-address> bfd-liveness-detection
set protocols bgp group <group-name> neighbor <ip-address> bfd-liveness-detection profile <profile-name>
set protocols ospf area <area-id> interface <interface-name> bfd-liveness-detection
set protocols ospf area <area-id> interface <interface-name> bfd-liveness-detection profile <profile-name>
set protocols ospf3 area <area-id> interface <interface-name> bfd-liveness-detection
set protocols ospf3 area <area-id> interface <interface-name> bfd-liveness-detection profile <profile-name>
set routing-options static route <prefix> next-hop <ip-address>
set routing-options static route <prefix> bfd-liveness-detection
set routing-options static route <prefix> next-hop <ip-address>
set routing-options static route <prefix> bfd-liveness-detection local-address <ip-address>
set routing-options static route <prefix> next-hop <ip-address>
set routing-options static route <prefix> bfd-liveness-detection profile <profile-name>
set routing-options static route <prefix> next-hop <ip-address>
set routing-options static route <prefix> bfd-liveness-detection multihop
```

**パラメータ**:
- `<milliseconds>`: BFD timer。`10` から `60000` の範囲
- `<multiplier>`: detection multiplier。`2` から `255` の範囲
- `<interface-name>`: `interfaces` 配下に定義済みのインターフェース名
- `<routing-instance-name>`: `routing-instances` 配下に定義済みの VRF 名、または `default`
- `<profile-name>`: `protocols bfd profile` 配下に定義済みの profile 名

**例**:
```
set protocols bfd profile fast receive-interval 150
set protocols bfd profile fast transmit-interval 150
set protocols bfd profile fast detect-multiplier 3
set protocols bfd peer 192.0.2.2 interface ge-0/0/0
set protocols bfd peer 192.0.2.2 local-address 192.0.2.1
set protocols bfd peer 192.0.2.2 profile fast
set protocols bgp group EBGP neighbor 192.0.2.2 bfd-liveness-detection profile fast
set protocols ospf area 0.0.0.0 interface ge-0/0/0 bfd-liveness-detection profile fast
set protocols ospf3 area 0.0.0.0 interface ge-0/0/0 bfd-liveness-detection profile fast
set routing-options static route 203.0.113.0/24 next-hop 192.0.2.2
set routing-options static route 203.0.113.0/24 bfd-liveness-detection local-address 192.0.2.1
set routing-options static route 203.0.113.0/24 bfd-liveness-detection profile fast
```

BFD peer/profile、BGP/OSPF/OSPFv3 binding、static route BFD monitoring は parser、serializer、validation、internal model、diff、NETCONF XML/YANG、FRR apply backend に対応します。これらは生成した `/etc/frr/frr.conf` を通じて適用されます。

### スタティックルート

[Routing Options - Static Routes](#static-routes) を参照してください。

---

<a id="policy-options"></a>
## Policy Options

Policy Options は、ルートフィルタ、ルートの操作、トラフィックフォワーディングを細かく制御するための仕組みです。

<a id="prefix-lists"></a>
### Prefix Lists

policy-statement のマッチ条件で利用する IP プレフィックス集合を定義します。

**構文**:
```
set policy-options prefix-list <name> <prefix>
```

**パラメータ**:
- `<name>`: prefix-list 名
- `<prefix>`: CIDR 表記の IP プレフィックス（IPv4/IPv6）

**例**:
```
# IPv4 prefix-list
set policy-options prefix-list PRIVATE 10.0.0.0/8
set policy-options prefix-list PRIVATE 172.16.0.0/12
set policy-options prefix-list PRIVATE 192.168.0.0/16

# IPv6 prefix-list
set policy-options prefix-list PUBLIC-V6 2001:db8::/32
```

**注**: prefix-list に IPv4/IPv6 が混在している場合、FRR 設定生成時に `<name>`（IPv4）と `<name>-v6`（IPv6）へ分割されます。

<a id="policy-statements"></a>
### Policy Statements

マッチ条件とアクションで構成されるルーティングポリシーを定義します。

#### マッチ条件（from）

**構文**:
```
set policy-options policy-statement <policy-name> term <term-name> from <condition> <value>
```

**対応条件**:
- `prefix-list <name>`: prefix-list に含まれるプレフィックスにマッチ
- `protocol <protocol>`: ルートの出自プロトコルにマッチ（`bgp`, `ospf`, `ospf3`, `static`, `connected`, `direct`, `kernel`, `rip`）
- `neighbor <ip>`: 特定 BGP ネイバーからのルートにマッチ
- `as-path "<regex>"`: AS-path を正規表現でマッチ

**例**:
```
set policy-options policy-statement DENY-PRIVATE term DENY from prefix-list PRIVATE
set policy-options policy-statement FILTER-BGP term MATCH from protocol bgp
set policy-options policy-statement FILTER-AS term MATCH from as-path ".*65001.*"
```

#### アクション（then）

**構文**:
```
set policy-options policy-statement <policy-name> term <term-name> then <action> [value]
```

**対応アクション**:
- `accept`: 受理（permit）
- `reject`: 拒否（deny）
- `local-preference <value>`: BGP local-preference を設定（0-4294967295）
- `community <community>`: BGP community を設定（AS:value 形式）

**例**:
```
set policy-options policy-statement DENY-PRIVATE term DENY then reject
set policy-options policy-statement DENY-PRIVATE term ALLOW then accept

set policy-options policy-statement PREFER-CUSTOMER term CUSTOMER then local-preference 200
set policy-options policy-statement PREFER-CUSTOMER term CUSTOMER then accept

set policy-options policy-statement TAG-TRANSIT term TRANSIT then community 65000:100
set policy-options policy-statement TAG-TRANSIT term TRANSIT then accept
```

#### 完全なポリシー例

```
# Define prefix-list
set policy-options prefix-list CUSTOMER 10.100.0.0/16

# Create policy with match and action
set policy-options policy-statement PREFER-CUSTOMER term CUSTOMER from prefix-list CUSTOMER
set policy-options policy-statement PREFER-CUSTOMER term CUSTOMER then local-preference 200
set policy-options policy-statement PREFER-CUSTOMER term CUSTOMER then accept

# Default term (always include)
set policy-options policy-statement PREFER-CUSTOMER term DEFAULT then accept

# Apply to BGP
set protocols bgp group external import PREFER-CUSTOMER
```

**推奨**: 常にデフォルト term を 1 つ用意し、`accept` もしくは `reject` のアクションを明示してください。

---

<a id="advanced-v06-configuration"></a>
## Advanced v0.6 Configuration

以下の hierarchy は v0.6 の management-plane model です。parser、serializer、validation、clone、conversion、diff、candidate command replacement は実装済みです。FRR VRRP 適用、VPP MPLS interface forwarding、VPP routing-instance table plumbing、FRR L3VPN import/export 制御、VPP class-of-service profile binding と operational visibility、NETCONF live interface state、VPP queue placement telemetry は実装済みです。

Class-of-service は VPP インターフェースに出力プロファイル名を記録します。`policing-rate` と `burst-size` を指定するとポリシングを適用し、`mark-dscp` で許容範囲内の IP パケットに DSCP を設定できます。VRRP と L3VPN control-plane configuration は生成した FRR configuration を通じて適用されます。

MPLS、VRRP、OSPF、BFD、routing-instance、class-of-service の interface 参照は `interfaces` 配下に定義された interface を指す必要があります。未知の interface 参照は southbound apply 前の validation で失敗します。Routing-instance の VPN import/export 設定は、必要な import/export target、route distinguisher、または `routing-options autonomous-system` が不足している場合も apply 前の validation で失敗します。

### Prometheus service

```
set system services prometheus enabled true
set system services prometheus listen-address 127.0.0.1
set system services prometheus port 9090
```

`listen-address` は IP address または `localhost` を指定します。port を明示せずに有効化した場合、daemon は `9090` を使用します。

### Web UI service

```
set system services web-ui enabled true
set system services web-ui listen-address 127.0.0.1
set system services web-ui port 8080
```

`listen-address` は loopback address である必要があり、それ以外は commit で拒否されます。Web UI は平文 HTTP を提供するため、リモートから利用する場合は TLS reverse proxy を前段に置いてください。port を明示せずに有効化した場合、daemon は `8080` を使用します。

NETCONF、Prometheus metrics、Web UI、SNMP は commit ごとに `system services` と `snmp` に追従し、daemon の再起動は不要です。

### SNMP service

```
set snmp community <read-only-community> authorization read-only
set snmp listen-address 127.0.0.1
set snmp port 1161
```

`snmp` 配下にステートメントがあればエージェントが動作します。`set snmp disable` は設定を残したままエージェントを停止し、`delete snmp disable` で再開します。エージェントは読み取り要求だけに応答するため、authorization は `read-only` のみです。`listen-address`、`port`、`disable` は Junos の `snmp` 階層に対する arca-router の拡張です。

`listen-address` は IP address または `localhost` を指定します。port を明示せずに有効化した場合、daemon は標準 UDP port `161` を使用します。SNMPv2c を有効化する場合は community の明示が必要で、既知のデフォルト community である `public` と `private` は拒否されます。

### Multi-chassis and VRRP

```
set chassis cluster enabled true
set chassis cluster node node0 address 192.0.2.10
set chassis cluster node node0 priority 120
set chassis cluster sync etcd endpoint http://127.0.0.1:2379

set protocols vrrp group 10 interface ge-0/0/0
set protocols vrrp group 10 virtual-address 192.0.2.1
set protocols vrrp group 10 priority 110
set protocols vrrp group 10 preempt
```

`chassis cluster` を有効化し、`sync etcd endpoint` を設定する場合、daemon は `--datastore-backend=etcd` で動作している必要があります。また、設定内の sync endpoints は `--etcd-endpoints` と一致している必要があります。不一致の cluster sync 設定を active に残す commit は validation で失敗します。

VRRP group ID は数値で `1` から `255` の範囲です。VRRP priority は設定する場合 `1` から `254` の範囲です。default 動作にする場合は省略します。設定する VRRP interface は `interfaces` 配下に存在する必要があります。

FRR VRRP 設定を適用する前に、arca-routerd は FRR `vrrpd` が前提にする Linux state を準備します。LCP interface 上に arca 管理の macvlan interface（`arv4-<id>-<hash>` または `arv6-<id>-<hash>`）を作成し、RFC VRRP virtual MAC を設定し、virtual address を `/32` または `/128` として付与して up にします。準備した interface 名は `/var/lib/arca-router/vrrp-interfaces.json` に保存されるため、daemon 再起動後も stale な arca 管理 macvlan interface を削除できます。この処理には `CAP_NET_ADMIN` が必要で、packaged systemd unit には含まれています。

### MPLS and Routing Instances

IPv4 のコア網には `protocols isis` と `protocols ldp` を使います。
テナント経路は `inet-vpn`、`inet6-vpn` 専用の iBGP グループで交換します。
[コアと PE の設定手順](docs/configuration/advanced.ja.md#mpls)を参照してください。

`protocols segment-routing` では IPv6 ロケータ、ローカル SID、MPLS ラベル操作、
名前付きポリシー、宛先別の経路制御を設定します。ポリシーごとに MPLS ラベル
2～16 個または SID 1～4 個を転送順に指定します。
[Segment Routing の設定例](docs/configuration/advanced.ja.md#segment-routing)を参照してください。

```
set protocols mpls interface ge-0/0/0

set routing-options autonomous-system 65000
set routing-instances BLUE instance-type vrf
set routing-instances BLUE route-distinguisher 65000:100
set routing-instances BLUE vrf-target target:65000:100
set routing-instances BLUE vrf-target import target:65000:101
set routing-instances BLUE vrf-target export target:65000:102
set routing-instances BLUE vrf-import BLUE-IN
set routing-instances BLUE vrf-export BLUE-OUT
set routing-instances BLUE interface ge-0/0/1
```

v0.6 では `instance-type vrf` のみ受け付けます。route distinguisher は `<asn>:<number>` 形式です。共通および方向別 VRF target は `target:<asn>:<number>` 形式です。bare `vrf-target` は import/export の両方向に適用され、`vrf-target import` と `vrf-target export` は方向別の extended-community target を追加します。`vrf-import` と `vrf-export` は設定済みの `policy-options policy-statement` 名を参照し、複数回指定して順序付き policy chain を構成できます。

`protocols mpls interface` は対応する managed VPP interface で MPLS forwarding を有効化します。VPP の MPLS table 0 は自動的に作成されます。stanza を削除すると、interface を VPP から削除する前に MPLS forwarding を無効化します。MPLS と routing-instance の interface 参照は設定済み interface に解決できる必要があります。

VPP dataplane plumbing では、routing instance ごとに IPv4 / IPv6 FIB table を作成します。`route-distinguisher <asn>:<number>` が設定されている場合は `<number>` を deterministic な VPP table ID として使い、未設定の場合は routing-instance 名から stable な non-zero table ID を導出します。routing instance 配下の interface はその table に bind され、既存 address は table 変更の前後で外して戻すため、address は binding と一緒に移動します。

Linux と FRR 向けには、arca-routerd が routing instance ごとに instance 名の Linux VRF device を VPP table ID で作成し、instance の LCP tap を enslave します。routing instance を削除すると VRF device も削除します。FRR は kernel から VRF を学習します。

FRR control-plane plumbing では、routing instance から FRR VRF entry と per-VRF BGP VPN import/export configuration を生成します。bare `vrf-target` は `rt vpn import` と `rt vpn export` の両方に適用され、directional target は指定方向だけに適用されます。export には `route-distinguisher` が必要で、`label vpn export auto` を自動的に有効化します。`vrf-import` と `vrf-export` は `route-map vpn import` / `route-map vpn export` として適用されます。複数 policy が設定されている場合、FRR の単一 route-map slot に合わせて順序付き synthetic route-map を生成します。

### Class of Service

```
set class-of-service forwarding-classes class expedited-forwarding queue-num 5
set class-of-service traffic-control-profiles WAN shaping-rate 1000000000
set class-of-service traffic-control-profiles WAN scheduler-map WAN-SCHED
set class-of-service interfaces ge-0/0/0 output-traffic-control-profile WAN
```

Forwarding class queue は `0` から `7` の範囲です。Interface binding は既存の traffic-control profile と設定済み interface を参照する必要があります。

`arca show class-of-service` は転送クラス、プロファイル、割り当て、起動時に検出した VPP の対応機能を表示します。VPP 26.10 のポリサーを専有し、タグなしの物理 L3 ポートごとに独立して適用できます。`qdisc: true` の `af_packet` では、ポリシングの代わりに EF 固定の `linux-htb-ef` または `priority-dscp`、`priority-rate`、`default-rate` を指定する `linux-htb` を使えます。Linux が VPP の出力を整形し、指定した DSCP の IPv4・IPv6 パケットに余剰帯域を優先配分します。他のマップは `intent-only` です。`output-policing` と `linux-htb` はコミット済みの割り当てを示し、実際の接続状態は照会しません。実測値は `vppctl show policer` または `tc -s qdisc show dev <netdev>` で確認します。

`forwarding-options ipfix` は既定の VPP エクスポーターから IPv4 で送信し、タグなしの受信ポートごとに `inet`、`inet6`、`dual` を選択できます。収集側の `arca show top-talkers` は固定長 IPFIX の差分レコードを観測ドメイン、受信番号、VRF、送信元ごとに集計します。[設定例](docs/configuration/advanced.ja.md)を参照してください。

---

<a id="overlay-v08-configuration"></a>
## Overlay v0.8 Configuration

v0.8 の management-plane model には EVPN/VXLAN VNI intent を追加しています。L2 / L3 VNI の parser、serializer、validation、clone、conversion、diff、NETCONF XML/YANG、`/overlays/evpn` structured telemetry path は実装済みです。FRR EVPN control-plane 生成は生成 FRR configuration で実装済みで、global BGP `l2vpn evpn` の `advertise-all-vni`、明示的な L2 VNI route-target、L3 VNI の VRF binding、per-VRF EVPN route-target を生成します。VPP VXLAN dataplane apply は multicast VXLAN または unicast remote VTEP の L2 / L3 VNI に対応しました。L2 VNI では、VPP southbound が VNI を bridge ID とする bridge domain を作成し、VXLAN tunnel を作成して tunnel interface を up にし、bridge domain に L2 member として接続します。L3 VNI では、L3 VXLAN tunnel を作成し、tunnel interface を routing-instance の IPv4 / IPv6 table に bind し、依存する tunnel を削除した後に stale な routing-instance table を削除します。

```
set protocols evpn vni 10010 type l2
set protocols evpn vni 10010 bridge-domain BD-10
set protocols evpn vni 10010 vlan-id 10
set protocols evpn vni 10010 route-distinguisher 65000:10010
set protocols evpn vni 10010 vrf-target target:65000:10010
set protocols evpn vni 10010 vrf-target import target:65000:10011
set protocols evpn vni 10010 vrf-target export target:65000:10012
set protocols evpn vni 10010 source-interface ge-0/0/0
set protocols evpn vni 10010 source-address 192.0.2.1
set protocols evpn vni 10010 multicast-group 239.0.0.10

set protocols evpn vni 20010 type l3
set protocols evpn vni 20010 routing-instance BLUE
set protocols evpn vni 20010 source-interface ge-0/0/0
set protocols evpn vni 20010 remote-vtep 198.51.100.20
```

VNI は `1` から `16777215` の範囲です。`type l2` は `bridge-domain` が必須で、必要に応じて `vlan-id` を設定できます。`type l3` は `routing-instance` が必須で、設定済み routing instance を参照する必要があります。Route distinguisher は `<asn>:<number>`、route target は `target:<asn>:<number>` 形式です。`source-interface` は設定済み interface を参照し、`multicast-group` は multicast IPv4 / IPv6 address、`remote-vtep` は unicast IPv4 / IPv6 address である必要があります。`multicast-group` と `remote-vtep` は同時に指定できません。すべての VNI に `source-interface` が必要です。静的 VNI では `multicast-group` または `remote-vtep` のどちらかを指定します。`source-address` は省略可能で、省略時は VXLAN destination と同じ address family の設定済み source-interface address から導出します。静的 L3 VNI は参照先 routing-instance table を VXLAN encapsulation と tunnel interface table binding に使用します。FRR EVPN 生成では route-target intent を反映し、EVPN route distinguisher は FRR が local EVPN state から導出します。

**動的 VNI**：静的な宛先を両方省略して IPv4 の `source-address` を指定すると、その VNI を自動的に同期します。動的 L2 VNI では zebra から VTEP と MAC を取り込みます。`access-interface` に論理ユニットのないポートを指定すると、Linux VNI の作成、VPP ポートの接続、学習したローカル MAC の広告、重複時の一時抑制を自動化します。省略時は Linux VNI を別途用意します。

**タグ付きアクセス（v0.14）**：`vlan-id` を省略するとポート全体が 1 つのタグなし VNI 専用になります。トランクでは `vlan-id` で 802.1Q、さらに `inner-vlan-id` を指定すると QinQ（外側 802.1ad、内側 802.1Q）になります。各 ID は 1～4094 で、ポートごとにタグの組み合わせを一意にします。アクセス側のタグは VXLAN 内には持ち込みません。

同じ `routing-instance` と IPv4 VTEP を持つ動的 L3 VNI と L2 VNI を設定し、L2 側に `gateway-address` を指定すると、Linux VNI、VPP の BVI、Type 5 用のネットワーク広告を自動構成します。`gateway-address-v6` でデュアルスタックにできます。同期処理は対向ルーター MAC と等コスト経路をテナント単位で管理します。ゲートウェイを指定しない L3 VNI は外部管理の Linux VNI から IPv4 経路を取り込みます。[EVPN の検証手順](docs/development/vxlan-lab.ja.md)を参照してください。

---

<a id="security"></a>
## セキュリティ

<a id="netconf-server"></a>
### NETCONF サーバ

#### NETCONF ポート

**構文**:
```
set system services netconf ssh
set system services netconf ssh listen-address <address>
set system services netconf ssh port <port>
set system services netconf ssh disable
```

**パラメータ**:
- `<address>`: bind する IP アドレスまたは `localhost`（デフォルト: `127.0.0.1`）
- `<port>`: TCP ポート番号（1-65535、デフォルト: 830）
- `disable`: 設定を残したままサーバを停止

`system services netconf ssh` 配下にステートメントがあれば、組み込み NETCONF/SSH サーバが動作します。`listen-address` と `disable` は Junos の階層に対する arca-router の拡張です。

**例**:
```
set system services netconf ssh port 830
```

**注**: NETCONF サーバは `arca-routerd` に統合されています。`--netconf-listen` を省略した場合、`system services netconf ssh` が設定されるまで NETCONF は無効のままです。有効化された NETCONF は、`listen-address` または `port` を設定しない限り `127.0.0.1:830` で待ち受けます。`--netconf-listen` は明示的な runtime override として残り、その daemon process で NETCONF を有効化します。

NETCONF XML の get-config/edit-config は、v0.6 management-plane model の `system services`、`chassis cluster`、`protocols mpls`、`protocols vrrp`、`routing-instances`、`class-of-service`、v0.8 の `protocols evpn` VNI intent model、および非機密の `security netconf` / `security rate-limit` 設定に対応します。Security user の secret は NETCONF XML 応答には意図的に出力しません。

NETCONF `<get>` は config 由来の system/routing state に加えて、arca-routerd が VPP state を取得できる場合は managed interface の admin/oper status、physical address、bound `qos-profile`、counter（`rx-packets`、`tx-packets`、`rx-bytes`、`tx-bytes`、`rx-errors`、`tx-errors`、`drops`）、VPP RX/TX queue placement を返します。live collection に失敗した場合、interface output は設定済み address と unknown operational status にフォールバックします。

internal gRPC の interface state API と `arca show interfaces` も、同じ bound QoS profile、packet counter、queue placement summary を local operator 向けに表示します。internal gRPC の class-of-service API、`arca show class-of-service`、`/class-of-service` telemetry path は、Web/NMS status API と同じ VPP QoS capability diagnostics を公開します。

server hello は arca-router YANG module capability として `urn:arca:router:config:1.0?module=arca-router&revision=2025-12-27` を広告します。

<a id="user-management"></a>
### ユーザ管理

#### ユーザ作成

**構文**:
```
set system login user <username> class <class>
set system login user <username> authentication plain-text-password
set system login user <username> authentication plain-text-password-value <password>
set system login user <username> authentication encrypted-password "<hash>"
```

**パラメータ**:
- `<username>`: ユーザ名（英数字、3-32 文字）
- `<class>`: ログインクラス（`super-user`, `operator`, `read-only`）
- `<password>`: 任意のパスワード（推奨: 8 文字以上）。省略した場合は SSH 公開鍵のみで認証する “鍵のみユーザ” になります。
- `<hash>`: argon2id のパスワードハッシュ（`show configuration` に表示される値）

対話 CLI では、`plain-text-password` がパスワードを 2 回、エコーなしで尋ねます。`plain-text-password-value` はスクリプト向けに、コマンドライン上でパスワードを受け取ります。どちらの場合も candidate と running configuration には argon2id ハッシュだけが `encrypted-password` として保存されます。`encrypted-password` はこのハッシュ以外を受け付けません。

**ログインクラス**:
- `super-user`: フルアクセス（`kill-session` を含む NETCONF 操作全般）。RBAC ガイドと API 応答での `admin` ロールです。
- `operator`: 設定管理（edit/commit/lock/unlock）
- `read-only`: 参照のみ（get-config/get/close-session）

`system login` で設定したユーザーは commit 時に NETCONF user database に同期されます。`tools/netconf-userdb` で作成したユーザーは保持されます。NETCONF `<commit>` は session の candidate lock を保持するため、`<commit>` 後の `<unlock>` は成功します。

**例**:
```
# Create admin user
set system login user alice authentication plain-text-password-value SuperSecret123
set system login user alice class super-user

# Create operator user
set system login user bob authentication plain-text-password-value Operator456
set system login user bob class operator

# Create read-only user
set system login user monitor authentication plain-text-password-value ReadOnly789
set system login user monitor class read-only
```

**推奨**: 強固なパスワードを使用し、最小権限の原則に従ってください。

#### SSH 公開鍵認証

**構文**:
```
set system login user <username> authentication <ssh-ed25519|ssh-ecdsa|ssh-rsa> "<public-key>"
```

**パラメータ**:
- `<public-key>`: OpenSSH 形式の SSH 公開鍵。ステートメントのキーワードは鍵の種類と一致させます。公開鍵は 1 ユーザにつき 1 つです。

**例**:
```
set system login user alice authentication ssh-rsa "ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAABAQ... alice@workstation"
```

**注**: 自動化用途では、パスワード認証よりも公開鍵認証を推奨します。

<a id="rate-limiting"></a>
### レート制限

**構文**:
```
set security rate-limit per-ip <limit>
set security rate-limit per-user <limit>
```

**パラメータ**:
- `<limit>`: 1 秒あたりの最大リクエスト数（1-1000）

**例**:
```
set security rate-limit per-ip 10
set security rate-limit per-user 20
```

**デフォルト**:
- Per-IP: 10 requests/second
- Per-user: 20 requests/second

---

<a id="configuration-workflow"></a>
## 設定ワークフロー

### ファイルベース設定

`/etc/arca-router/arca-router.conf` はブートストラップ用の設定ソースです。`arca-routerd` は起動時にまず設定済み datastore から current running configuration を読み込みます。running 設定が存在しない場合のみ、設定ファイルを parse して engine 経由で適用し、datastore に保存します。

1. 初回起動前、または datastore を意図的に初期化した後に `/etc/arca-router/arca-router.conf` を編集
2. デーモン起動/再起動: `sudo systemctl restart arca-routerd`
3. 確認: `sudo journalctl -u arca-routerd -n 50`

datastore 初期化後の通常の設定変更は `arca` または NETCONF を使用します。

clustered deployment では etcd datastore backend を使用します。

```bash
arca-routerd \
  --datastore-backend=etcd \
  --etcd-endpoints=https://etcd1:2379,https://etcd2:2379,https://etcd3:2379 \
  --etcd-prefix=/arca-router/
```

`chassis cluster sync etcd endpoint` を設定している場合、その endpoints は daemon の `--etcd-endpoints` と一致している必要があります。一致しない場合は、startup または commit validation で失敗し、設定は受け入れられません。

### NETCONF 設定

NETCONF の編集は `arca` と同じ candidate/running datastore と engine を使用します。

1. NETCONF クライアントで接続:
   ```bash
   netconf-console --host 192.168.1.1 --port 830 --user alice --password xxx
   ```

2. candidate 設定を編集:
   ```xml
   <rpc message-id="101" xmlns="urn:ietf:params:xml:ns:netconf:base:1.0">
     <edit-config>
       <target><candidate/></target>
       <config>
         <system xmlns="urn:arca:router:config:1.0">
           <host-name>new-hostname</host-name>
         </system>
       </config>
     </edit-config>
   </rpc>
   ```

3. validate と commit:
   ```xml
   <rpc message-id="102"><validate><source><candidate/></source></validate></rpc>
   <rpc message-id="103"><commit/></rpc>
   ```

### 対話型 CLI 設定

`arca` は Unix ソケット gRPC API 経由で `arca-routerd` と通信します。デフォルトソケットは `/run/arca-router/routerd.sock` です。デーモン側で `--grpc-socket` を変更した場合は `arca -socket <path>` を使用します。

1. 設定モードに入る:
   ```text
   $ arca
   admin@router> configure
   Entering configuration mode

   [edit]
   admin@router#
   ```

   プロンプトは運用モードで `user@host>`、設定モードで `user@host#` です。設定モードでは、現在の階層をプロンプトの 1 行上に表示します。

2. 変更を投入:
   ```text
   [edit]
   admin@router# set system host-name router-new

   [edit]
   admin@router# edit interfaces ge-0/0/0 unit 0

   [edit interfaces ge-0/0/0 unit 0]
   admin@router# set family inet address 10.0.2.1/24

   [edit interfaces ge-0/0/0 unit 0]
   admin@router# show
   set interfaces ge-0/0/0 unit 0 family inet address 10.0.2.1/24

   [edit interfaces ge-0/0/0 unit 0]
   admin@router# top
   ```

   `set`、`delete`、`show` は現在の階層を起点にします。`up` は 1 階層分（`unit 0`、次に `ge-0/0/0`）をまとめて抜け、`up <levels>` は複数階層を抜けます。`exit` は `edit` を実行した階層に戻ります。

3. 変更を確認:
   ```text
   admin@router# show | compare
   ```

4. validate と commit:
   ```text
   admin@router# commit check
   admin@router# commit
   admin@router# exit
   Exiting configuration mode
   ```

   最上位の `exit` は設定モードを終了します。`exit configuration-mode` はどの階層からでも終了します。終了すると設定ロックを解放し、未コミットの候補を破棄するため、未コミットの変更があるときは確認を求めます。

キーワードは一意に決まる範囲で省略できます（`sh conf`、`comm ch`）。Tab は入力中の語を補完し、`?` は Enter を待たずに続けて入力できる候補を表示します。どちらも現在のモードと階層に従います。値に `?` そのものを含める場合は二重引用符で囲みます。

設定モードで利用できる主なコマンド:

```
set <config>              現在の階層に設定を追加または変更
delete <config>           現在の階層で prefix に一致する設定を削除
show [<path>]             現在の階層の candidate 設定を表示
show | compare            candidate と running の差分を表示
commit                    candidate 設定を commit
commit check              commit せずに検証
commit and-quit           commit 後に設定モードを終了
commit comment <msg>      commit message を指定
rollback <N>              N 個前の commit の設定を candidate に読み込む
discard-changes           candidate 変更を破棄
show history [N]          commit history を表示
edit <path>               hierarchy の階層に移動
up [<levels>]             hierarchy を 1 階層以上、上に移動
top                       hierarchy の top に戻る
exit                      現在の階層を抜ける。top では設定モードを終了
exit configuration-mode   どの階層からでも設定モードを終了
run <command>             運用モードのコマンドを実行
```

運用モードの `show configuration [<path>]` は、`show configuration protocols bgp` のように running 設定の 1 階層だけを表示します。

### ロールバック

**NETCONF**:
```xml
<rpc message-id="104"><discard-changes/></rpc>
```

**対話型 CLI**:
```
[edit]
admin@router# rollback 1
admin@router# commit
```

Junos と同じく、`rollback <N>` は N 個前の commit の設定で candidate を置き換えます。running configuration は変わりません。`show | compare` と `commit check` で確認し、`commit` で適用します。`rollback` と `rollback 0` は `discard-changes` と同じです。

v1.7 までは、N > 0 の `rollback <N>` はその設定を即時に適用していました。この動作に依存するスクリプトには `commit` の追加が必要です。v1.7 で candidate への読み込みに使っていた `rollback load <N>` も引き続き受け付け、`rollback <N>` と同じ動作をします。

**ファイルベース**:
```
# Restore from backup
sudo cp /etc/arca-router/arca-router.conf.backup /etc/arca-router/arca-router.conf
sudo systemctl restart arca-routerd
```

---

<a id="examples"></a>
## 例

### 例 1: BGP を使った基本ルータ

```
# System configuration
set system host-name edge-router-01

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

# Static default route
set routing-options static route 0.0.0.0/0 next-hop 198.51.100.2
```

### 例 2: OSPF とポリシーを使うルータ

```
# System configuration
set system host-name core-router-01

# Interface configuration
set interfaces ge-0/0/0 description "Core Link"
set interfaces ge-0/0/0 unit 0 family inet address 10.0.1.1/24
set interfaces ge-0/0/1 description "LAN Interface"
set interfaces ge-0/0/1 unit 0 family inet address 192.168.1.1/24

# Routing options
set routing-options router-id 10.0.1.1

# OSPF configuration
set protocols ospf router-id 10.0.1.1
set protocols ospf area 0.0.0.0 interface ge-0/0/0
set protocols ospf area 0.0.0.0 interface ge-0/0/1 passive

# Policy: Deny private prefixes
set policy-options prefix-list PRIVATE 10.0.0.0/8
set policy-options prefix-list PRIVATE 172.16.0.0/12
set policy-options prefix-list PRIVATE 192.168.0.0/16

set policy-options policy-statement DENY-PRIVATE term DENY from prefix-list PRIVATE
set policy-options policy-statement DENY-PRIVATE term DENY then reject

set policy-options policy-statement DENY-PRIVATE term ALLOW then accept
```

### 例 3: 複数プロトコル + セキュリティ設定

```
# System configuration
set system host-name mpls-pe-router-01

# Interface configuration
set interfaces ge-0/0/0 description "WAN Uplink"
set interfaces ge-0/0/0 unit 0 family inet address 198.51.100.1/30
set interfaces ge-0/0/0 unit 0 family inet6 address 2001:db8:1::1/64

set interfaces ge-0/0/1 description "LAN Interface"
set interfaces ge-0/0/1 unit 0 family inet address 192.168.1.1/24
set interfaces ge-0/0/1 unit 0 family inet6 address 2001:db8:2::1/64

# Routing options
set routing-options autonomous-system 65000
set routing-options router-id 198.51.100.1

# BGP configuration (IPv4 and IPv6)
set protocols bgp group external type external
set protocols bgp group external neighbor 198.51.100.2 peer-as 65001
set protocols bgp group external neighbor 198.51.100.2 description "ISP Router - IPv4"
set protocols bgp group external neighbor 2001:db8:1::2 peer-as 65001
set protocols bgp group external neighbor 2001:db8:1::2 description "ISP Router - IPv6"

# OSPF configuration
set protocols ospf router-id 198.51.100.1
set protocols ospf area 0.0.0.0 interface ge-0/0/1 passive

# Security configuration
set system services netconf ssh port 830

set system login user admin authentication plain-text-password-value AdminPass123
set system login user admin class super-user

set system login user operator authentication plain-text-password-value OpPass456
set system login user operator class operator

set security rate-limit per-ip 10
set security rate-limit per-user 20
```

---

<a id="runtime-options-and-observability"></a>
## 実行時オプションと Observability

### arca-routerd 実行時オプション

パッケージ版のサービスは `/usr/sbin/arca-routerd` を実行します。ソースビルドでは `build/bin/arca-routerd` が生成されます。

主なオプション:

```
--config <path>            bootstrap 設定ファイル（デフォルト: /etc/arca-router/arca-router.conf）
--hardware <path>          hardware mapping file（デフォルト: /etc/arca-router/hardware.yaml）
--datastore <path>         SQLite datastore（デフォルト: /var/lib/arca-router/config.db）
--datastore-backend <mode> configuration datastore backend: sqlite または etcd（デフォルト: sqlite）
--etcd-endpoints <list>    --datastore-backend=etcd 用の comma-separated etcd endpoints
--etcd-prefix <prefix>     etcd key prefix（デフォルト: /arca-router/）
--etcd-timeout <duration>  etcd connection / operation timeout（デフォルト: 5s）
--etcd-username <value>    etcd username
--etcd-password <value>    etcd password
--etcd-cert <path>         etcd TLS client certificate
--etcd-key <path>          etcd TLS client key
--etcd-ca <path>           etcd TLS CA certificate
--grpc-socket <path>       内部 gRPC Unix socket（デフォルト: /run/arca-router/routerd.sock）
--netconf-listen <addr>    NETCONF/SSH listen address。system services netconf ssh listen-address/port より優先し、NETCONF を有効化
--host-key <path>          NETCONF SSH host key path
--user-db <path>           NETCONF user database path
--frr-apply-mode <mode>    非推奨。`file` は互換性のため受け付け、`transactional` はエラー
--metrics-listen <addr>    Prometheus listen address。system services prometheus config より優先
--web-listen <addr>        Web UI listen address。system services web-ui config より優先
--snmp-listen <addr>       SNMPv2c UDP listen address。空の場合は無効
--snmp-community <value>   SNMPv2c read-only community。snmp community より優先。SNMP 有効時は必須
--mock-vpp                 test 用の mock VPP client を使用
```

### FRR apply backend

arca-routerd は生成した FRR 設定を `/etc/frr/frr.conf` に書き出し、`vtysh --dryrun --inputfile` で検証して `frr-reload.py --stdout --rundir <tmp> --reload` で適用します。`frr-reload.py` がない場合のみ `vtysh -f /etc/frr/frr.conf` を使います。FRR 8.4 以降が必要です。`frr-reload.py` は Debian では `frr-pythontools` に含まれます。

パッケージの systemd unit は `SupplementaryGroups=vpp frrvty frr` と、`ReadWritePaths` に `/etc/frr` を含めて service を起動します。post-install script は `arca-router` をこれらのグループに追加し、`dpkg-statoverride` で `/etc/frr` を `0770 frr:frr` に、`/etc/frr/frr.conf` を group `frr`、mode `0660` に設定します。

arca-router 標準の FRR daemon set は `bgpd`、`ospfd`、`ospf6d`、`zebra`、`staticd`、`vrrpd`、`bfdd` です。`mgmtd` は使用せず、有効化も不要です。

`--frr-apply-mode` は非推奨です。FRR mgmtd の candidate datastore 経由で適用していた旧 `transactional` backend は v0.11 で削除しました。FRR 10.3 までのすべての release で mgmtd が管理するのは staticd、zebra、RIP のみであり、BGP、OSPF、BFD、VRRP を適用できないためです。

### Prometheus と health

metrics endpoint は次のように起動します。

```bash
arca-routerd --metrics-listen=:9090
```

running configuration からも有効化できます。

```
set system services prometheus enabled true
set system services prometheus listen-address 127.0.0.1
set system services prometheus port 9090
```

Endpoints:

- `GET /metrics`
- `GET /healthz`

metrics endpoint は daemon uptime、running config version、NETCONF counters、etcd health と running revision の config sync gauge、cluster enabled state、node count、etcd sync configuration、datastore alignment の cluster sync gauge、EVPN/VXLAN overlay intent の configured state と VNI count gauge、FRR VRRP operational gauge、HA convergence gauge、class-of-service intent と VPP QoS capability gauge、VPP LCP reconciliation gauge（pair count、inconsistency count、check failure、latest check timestamp）を出力します。

パッケージ版では Grafana dashboard を次の場所へインストールします。

```
/usr/share/arca-router/grafana/arca-routerd-dashboard.json
```

dashboard には daemon、NETCONF、config sync、HA、FRR VRRP、EVPN/VXLAN overlay intent、class-of-service intent と VPP QoS capability、VPP LCP の panel が含まれ、Prometheus metrics endpoint を参照します。

### gRPC telemetry stream

内部 Unix socket gRPC API には stream discovery 用の `TelemetryService.GetTelemetryCatalog` と、structured streaming telemetry 用の `TelemetryService.SubscribeTelemetry` を含みます。Catalog は event schema version、payload encoding、default path、millisecond 単位の default/min/max sample interval hint、supported path、description、cardinality hint、path ごとの payload schema ID、accepted path alias、default membership を返します。`GetTelemetryCatalog` は repeated path、cardinality、payload schema、payload encoding filter と default-only filter を受け取り、collector が subscribe 予定の path または path class だけを discover できます。Path filter は canonical path と `/evpn` など advertise された alias に一致します。Event は `arca.telemetry.v1` envelope を使い、`sequence`、`timestamp`、`path`、`cardinality`、`payload_schema`、`event_type`、`encoding`、`json_payload`、`payload_bytes` を持ちます。Payload は JSON です。Subscription は path の選択、sample interval、one-shot snapshot を指定できます。Path を空にすると `/system` と `/config/running` を default として配信します。

対応 path は `/system`、`/config/running`、`/interfaces`、`/routes`、`/routing/bgp/neighbors`、`/routing/ospf/neighbors`、`/routing/ospf3/neighbors`、`/routing-instances`、`/overlays/evpn`、`/class-of-service`、`/bfd`、`/lcp`、`/ha` です。Server は gRPC stream に同期的に event を書き込むため、gRPC flow control が backpressure 境界となり、daemon は subscriber ごとの unbounded event buffer を保持しません。

Local operator は `arca show telemetry path /system path /interfaces` で同じ stream を確認できます。CLI は 1 event につき 1 行の JSON envelope を出力します。`interval <duration>` と `count <events>` を指定すると、例えば `arca show telemetry path /routes interval 5s count 3` のように、sampled stream を指定 event 数で取得できます。`arca show telemetry paths` は daemon connection なしで、高 cardinality path を subscribe する前に、default/min/max sample interval hint、cardinality hint、payload schema ID、default membership、description を含む local telemetry path catalog を表示します。`default`、`path <path-or-alias>`、`cardinality <hint>`、`payload-schema <id>`、`encoding <encoding>` の catalog filter を受け取り、例えば `arca show telemetry paths default` や `arca show telemetry paths encoding json` のように指定できます。`arca show telemetry paths live` は `TelemetryService.GetTelemetryCatalog` を呼び出し、同じ filter を RPC に渡して、接続先 daemon が advertise している catalog を表示します。例: `arca show telemetry paths live cardinality per-route`。

外部 NMS の polling 用に、Web API は `GET /api/nms/v1/status` を公開します。Response は `schema_version` に `arca.nms.operational.v1`、`generated_at`、`resource`、`data` を持つ stable JSON envelope です。`data` には `/api/status` と同じ read-only operational status が入り、build metadata、config version、datastore state、config sync、HA、CoS、FRR、VPP LCP、NETCONF counters を含みます。

Collector discovery 用に、Web API は `GET /api/nms/v1/telemetry/paths` も公開します。Response は `schema_version` に `arca.nms.telemetry-catalog.v1`、`generated_at`、`event_schema_version`、`encoding`、`default_paths`、millisecond 単位の default/min/max sample interval hint、filtered `path_count`、description、cardinality hint、payload schema ID、accepted alias、default membership を含む順序付き telemetry `paths` catalog を持つ stable JSON envelope です。Repeated `path`、`cardinality`、`payload_schema`、`encoding` query parameter で返却 catalog を絞り込めます。`default=true` は default subscription path だけを返します。`path` 値は canonical path または advertise された alias に一致します。例えば `?path=/evpn` は EVPN path を返し、`?cardinality=per-route&payload_schema=arca.telemetry.routes.v1&encoding=json` は JSON route snapshot を返します。

Stable payload field metadata が必要な collector 向けに、Web API は `GET /api/nms/v1/telemetry/schemas` も公開します。Response は `schema_version` に `arca.nms.telemetry-schemas.v1`、`generated_at`、`event_schema_version`、`encoding`、`default_paths`、millisecond 単位の default/min/max sample interval hint、filtered `schema_count`、telemetry path ごとの順序付き `schemas` を持つ stable JSON envelope です。各 schema entry は path description、cardinality hint、payload schema ID、accepted alias、default membership、top-level JSON `fields` の field name、type hint、description を含みます。この endpoint は `/api/nms/v1/telemetry/paths` と同じ repeated `path`、`cardinality`、`payload_schema`、`encoding`、`default=true` filter を受け付けます。

HTTP-only collector は `GET /api/nms/v1/telemetry/snapshot` で one-shot telemetry を取得できます。Endpoint は `?path=/system&path=/interfaces` のように repeated `path` query parameter を受け取り、metadata filter がない場合に `path` を省略すると gRPC telemetry stream と同じ default path set を使用します。`default=true`、repeated `cardinality`、repeated `payload_schema`、repeated `encoding` query parameter で catalog metadata filter を snapshot path set に直接適用でき、例えば `?cardinality=per-route&payload_schema=arca.telemetry.routes.v1` を指定できます。`timeout` は Go duration string として受け取り、default は `5s`、最大は `30s` です。`max_payload_bytes` は default `8388608`、最大 `67108864`、`max_events` は default `64`、最大 `1024` で、`/routes` のような大きい path や予期しない event fan-out の応答を bounded にします。Response は `schema_version` に `arca.nms.telemetry-snapshot.v1`、`generated_at`、`event_schema_version`、`encoding`、default path、millisecond 単位の default/min/max sample interval hint、配信された `paths`、`event_count`、total `payload_bytes`、`max_payload_bytes`、`max_events`、`timeout_ms`、gRPC stream と同じ structured telemetry event field、event ごとの `cardinality`、`payload_schema`、`payload_bytes`、JSON payload を持つ `events` を含む stable JSON envelope です。

`examples/nms` には status、telemetry catalog、telemetry payload schema registry、bounded telemetry snapshot endpoint 用の標準ライブラリ HTTP collector example を含めています。この example は catalog、schema、snapshot の default path と sample interval hint を decode し、NMS status envelope metadata、status `data` object、必須の status data field、section、入れ子の section field、optional status array、non-empty status text、optional RFC3339 status section timestamp and generated_at timing bounds、optional status diagnostic metadata、status datastore consistency、status state and boolean consistency、status sync consistency、status counter relationship、status aggregate count、telemetry discovery、snapshot の envelope metadata、RFC3339 `generated_at` timestamp、catalog path metadata、schema registry entry、payload field declaration、snapshot event ごとの sequence、timestamp、path、cardinality、payload schema、encoding、payload byte metadata を検証し、telemetry result count、default path list、sample interval hint、配信 path、payload byte total、advertise された guardrail が decode した data と整合することも確認し、telemetry catalog と schema registry に default-only、指定 path または alias、cardinality、payload schema ID、payload encoding の include filter を渡せます。また catalog exclusion や discovery が不要な場合は同じ include filter を snapshot endpoint へ直接渡します。さらに snapshot 要求前に指定 path または alias、`per-route` など指定した cardinality、`arca.telemetry.routes.v1` など指定した payload schema ID、payload encoding を除外することもできます。Exclude filter は catalog alias も使うため、`evpn` として選択された snapshot path でも `/overlays/evpn` の metadata で filter できます。Snapshot mode で `-otlp-endpoint` を指定すると、collector は snapshot event を OTLP/HTTP JSON log record として `/v1/logs` などの OpenTelemetry logs endpoint へ送信し、`service.name` には `-otlp-service-name` の値、log attribute には event ごとの `arca.telemetry.cardinality` と `arca.telemetry.payload_schema` を使用します。

### Web UI

Web UI は次のように起動します。

```bash
arca-routerd --web-listen=127.0.0.1:8080
```

設定からも有効化できます。

```
set system services web-ui enabled true
set system services web-ui listen-address 127.0.0.1
set system services web-ui port 8080
```

Endpoints:

- `GET /`
- `GET /api/config`
- `GET /api/config/history`
- `GET /api/audit`
- `GET /api/status`
- `GET /api/nms/v1/status`
- `GET /api/nms/v1/telemetry/paths`
- `GET /api/nms/v1/telemetry/schemas`
- `GET /api/nms/v1/telemetry/snapshot`
- `POST /api/config/validate`
- `POST /api/config/commit`

`/api/status` は build metadata、uptime、running config version、datastore backend、cluster sync state、EVPN/VXLAN overlay intent count、VPP QoS capability diagnostics を含む class-of-service intent state、per-group detail を含む FRR VRRP operational state、HA convergence state、VPP LCP reconciliation state、NETCONF counters を返します。
`/api/nms/v1/status` は同じ read-only status を external NMS collector 用の `arca.nms.operational.v1` schema envelope で包んで返します。
`/api/nms/v1/telemetry/paths` は structured telemetry path catalog を collector discovery 用の `arca.nms.telemetry-catalog.v1` schema envelope で包んで返します。
`/api/nms/v1/telemetry/schemas` は structured telemetry payload schema registry を collector validation と routing 用の `arca.nms.telemetry-schemas.v1` schema envelope で包んで返します。
`/api/nms/v1/telemetry/snapshot` は one-shot structured telemetry event を HTTP-only collector 用の `arca.nms.telemetry-snapshot.v1` schema envelope で包み、configurable な timeout、payload byte、event count guardrail を強制します。
`/api/config` は running configuration を set-command text と running config version として返します。dashboard でも同じ running configuration を browser editor に表示します。
`/api/config/history` は recent configuration commits を返し、dashboard の commit history panel で使用します。
`/api/audit` は newest-first audit events を `arca.audit.v1` schema envelope で返します。`limit`、`offset`、`user`、`action`、`result`、`since`、`until` で filter できます。Audit export には password-backed `admin` authentication が必要です。

running configuration に password 付きの `system login` ユーザーが存在する場合、Web UI は HTTP Basic authentication を要求します。built-in の `read-only`、`operator`、`admin` role は read-only dashboard と API endpoints へのアクセスを許可されます。
configuration write には `operator` または `admin` が必要です。dashboard editor は `/api/config/validate` と `/api/config/commit` を呼び出します。`/api/config/validate` は `{ "config_text": "set ..." }` を受け取り、validation status と diff text を返します。`/api/config/commit` は `{ "config_text": "set ...", "message": "..." }` を受け取り、CLI と同じ internal gRPC candidate workflow で commit します。

### SNMP

read-only SNMPv2c endpoint は次のように起動します。

```bash
arca-routerd --snmp-listen=:1161 --snmp-community=<read-only-community>
```

running configuration からも有効化できます。

```
set snmp listen-address 127.0.0.1
set snmp port 1161
set snmp community <read-only-community> authorization read-only
```

パッケージ版の systemd unit は `CAP_NET_BIND_SERVICE` を付与しているため、設定すれば標準 UDP port 161 も利用できます。既知のデフォルト community である `public` と `private` は拒否されます。

```bash
arca-routerd --snmp-listen=:161 --snmp-community=<read-only-community>
```

SNMP は監視用途のみを想定しています。信頼できないネットワークには公開しないでください。custom arca-router OID subtree は daemon、config、NETCONF、EVPN/VXLAN overlay intent、class-of-service intent と VPP QoS capability、FRR VRRP operational、HA convergence、VPP LCP reconciliation counters を公開します。

---

<a id="operational-commands"></a>
## 運用コマンド

### show コマンド（arca）

```
# Interface status
arca show interfaces
arca show interfaces ge-0/0/0

# Routing table
arca show route
arca show route protocol bgp

# BGP summary
arca show bgp summary

# BGP neighbors
arca show bgp neighbor <ip>

# OSPF neighbors
arca show ospf neighbor

# VRRP operational state
arca show vrrp

# EVPN/VXLAN overlay intent
arca show evpn

# VPP LCP reconciliation state
arca show lcp

# HA convergence status
arca show ha

# Class-of-service intent
arca show class-of-service

# Configuration
arca show configuration
```

`show interfaces` は live VPP admin/oper status、bound QoS profile、packet counter、RX/TX queue placement を取得できる場合に表示します。名前フィルターには `ge-0/0/0` のような設定上の interface 名を使用します。`show vrrp` は arca-routerd 経由で FRR `show vrrp` output を表示します。`show evpn` は `/overlays/evpn` telemetry snapshot を VNI summary として表示し、local overlay inspection に利用できます。`show lcp` は HA convergence check で使う cached VPP LCP reconciliation state を表示します。`show ha` は Web UI、Prometheus、SNMP と同じ HA convergence summary を表示します。`show class-of-service` は出力ポリシングの設定状態と VPP の対応機能を表示します。

`show history [N]` はコミット履歴を表示します。対話シェルのどちらのモードでも、`arca show history` としても実行できます。

キーワードは、一意に決まる範囲で省略できます。対話シェルでも、コマンドラインからの実行でも同じです。たとえば `arca sh int` は `arca show interfaces` を実行します。名前や値は展開しません。

`show version` はホスト名と、`arca-routerd` および CLI のバージョンを表示します。`show system uptime` はデーモンの稼働時間を表示します。設定モードでは `run show <command>` で運用モードの show コマンドをすべて実行できます。

<a id="junos-command-names"></a>
#### Junos のコマンド名

次の Junos MX のコマンド名も受け付け、右側のコマンドを実行します。出力は arca-router の形式のままです。

| Junos のコマンド名 | 実行されるコマンド |
|---|---|
| `show bgp neighbor` | `show bgp neighbors` |
| `show bfd session [brief]` | `show bfd brief` |
| `show bfd session detail` または `extensive` | `show bfd` |
| `show bfd session address <ip>` | `show bfd peer <ip>` |
| `show interfaces [<name>] terse` | `show interfaces [<name>]` |
| `show route table inet.0` または `inet6.0` | `show route inet` または `inet6` |
| `show route instance [<name>]` | `show routing-instances [<name>]` |
| `show route receive-protocol bgp <ip>` | `show bgp neighbor <ip> received-routes` |
| `show route advertising-protocol bgp <ip>` | `show bgp neighbor <ip> advertised-routes` |
| `show system rollback <N>` | `show configuration rollback <N>` |

`show route` では、アドレスファミリーと `protocol <proto>` をどちらの順でも指定できます。指定できるテーブルは `inet.0` と `inet6.0` だけです。表示形式は 1 種類のため、`show interfaces detail` と `extensive` はエラーになります。`advertised-routes` には v1.8.0 のデーモンが必要です。`show route <宛先>` には対応していません。完全一致で調べる場合は `show routes prefix <cidr>` を使います。

### VPP 直接操作

```
# Interface status
sudo vppctl show interface

# Linux Control Plane (LCP) status
sudo vppctl show lcp

# IP forwarding table
sudo vppctl show ip fib

# IPv6 forwarding table
sudo vppctl show ip6 fib
```

### FRR 直接操作

```
# Enter FRR CLI
sudo vtysh

# Show running config
show running-config

# Show IP routes
show ip route

# Show BGP summary
show ip bgp summary

# Show BGP neighbors
show ip bgp neighbors

# Show OSPF neighbors
show ip ospf neighbor
```

---

## 設定の妥当性確認

### 構文検証

```
# Interactive candidate validation
arca
admin@router> configure
Entering configuration mode

[edit]
admin@router# commit check
```

### デプロイ前チェック

```
# package metadata と service expectation を検証
make package-lint

# FRR configuration is generated/applied by arca-routerd; verify on the host using vtysh

# Check BGP session status
sudo vtysh -c "show ip bgp summary"

# Check OSPF neighbors
sudo vtysh -c "show ip ospf neighbor"
```

---

## トラブルシューティング

### デーモン状態確認

```
sudo systemctl status arca-routerd
sudo journalctl -u arca-routerd -n 50
```

### Datastore と socket の確認

```
# running/candidate datastore
sudo ls -l /var/lib/arca-router/config.db

# arca が利用する内部 gRPC socket
sudo ls -l /run/arca-router/routerd.sock
```

### VPP 状態確認

```
sudo systemctl status vpp
sudo vppctl show interface
```

### FRR 状態確認

```
sudo systemctl status frr
grep -E '^(bgpd|ospfd|ospf6d|vrrpd|bfdd)=yes' /etc/frr/daemons
sudo vtysh -c "show running-config"
```

### Observability endpoint の確認

```
# --metrics-listen または system services prometheus 有効時の Prometheus / health
curl http://127.0.0.1:9090/healthz
curl http://127.0.0.1:9090/metrics

# --web-listen または system services web-ui 有効時の Web UI
curl http://127.0.0.1:8080/api/status
curl http://127.0.0.1:8080/api/config

# --snmp-listen または snmp 設定時の SNMP
snmpget -v 2c -c <read-only-community> 127.0.0.1:1161 1.3.6.1.3.9950.1.3.0
```

### インターフェースマッピング確認

```
# Check hardware.yaml mappings
cat /etc/arca-router/hardware.yaml

# Verify PCI addresses
lspci | grep Ethernet

# Check VPP interface binding
sudo vppctl show interface addr
```

---

## 参照

- [Roadmap](ROADMAP.md)
- [Changelog](CHANGELOG.md)
- [Observability](docs/operations/observability.md)
- [Datastore Design](docs/architecture/datastore-design.md)
- [Configuration Precedence Rules](docs/configuration/config-precedence.md)
- [Policy Options Guide](docs/configuration/policy-options-guide.md)
- [RBAC Guide](docs/automation/rbac-guide.md)
- [Security Model](docs/automation/security-model.ja.md)
- [VPP Setup Guide](docs/getting-started/vpp-setup-debian.md)
- [FRR Setup Guide](docs/getting-started/frr-setup-debian.md)

---

## バージョン履歴

- **v0.20.x**: TWAMP Light 測定と転送経路診断（追加設定不要）
- **v0.19.x**: タイプ 3 ESI・LACP・DF 優先度・一括撤回による EVPN マルチホーミング
- **v0.18.x**: SR-MPLS・SRv6 の明示経路と宛先別の経路制御
- **v0.17.x**: IS-IS、LDP、デュアルスタック MPLS L3VPN
- **v0.16.x**: RPKI、IPv4 FlowSpec、NAT44、NAT64
- **v0.15.x**: IPFIX、送信元別の通信量集計、出力ポリシング、DSCP マーキング、AF_PACKET シェーピング
- **v0.14.x**: EVPN タグ付き収容、VRF ごとの L3 VLAN、LACP active/passive、IPv4・IPv6 ステートレスフィルター
- **v0.13.x**: VPP の自動復旧、デュアルスタック Symmetric IRB に対応した動的 EVPN/VXLAN

- **v0.12.x**: VPP 26.10
  - v0.12.0: VPP 26.10 release series が必須。arca-routerd は接続時に VPP のバージョンを確認し、他の release series を拒否（24.10 はサポート対象外）
  - パッケージは `vpp` と `vpp-plugin-core`（DEB）または `vpp-plugins`（RPM）の `>= 26.10, < 27.0` に依存。DEB は `vpp-drivers` も Recommends
  - `pkg/vpp/binapi` の Go binapi をすべて VPP 26.10 の API ファイルから生成。govpp 同梱の binapi は使用しない
  - VPP 26.10 で `avf` plugin が削除されたため、`avf` interface driver はデバイス基盤経由で VPP の `iavf` ドライバ（`vpp-drivers`）を使用
  - RHEL 10 系セットアップガイドで VPP 26.10 RPM をソースからビルド
  - 直接アップグレードは v0.10.x と v0.11.x から。v0.9.x 以前は先に v0.11.x へアップグレード

- **v0.11.x**: Debian lab validation
  - Debian 12（FRR 8.4.4）と Debian 13（FRR 10.3）、VPP 24.10 で検証
  - `frr.conf` と `frr-reload.py` による FRR apply。mgmtd transactional backend は削除
  - `af_packet` interface driver、保存済み設定の起動時再適用、routing instance 向け Linux VRF device
  - 管理サービスが commit 時に `system services` / `security netconf` に追従
  - Debian 12/13 でラボ検証。RHEL 系向け el9/el10 RPM は引き続きビルド
  - v0.11.1: RHEL 10 系（AlmaLinux 10 / Rocky Linux 10 / RHEL 10）をサポート。VPP 24.10 RPM のビルド手順を含むセットアップガイド、RPM への SELinux モジュールと NetworkManager 連携の追加

- **v0.6.x**: Advanced feature foundations
  - clustering、MPLS、VRRP、routing instances、class of service、Web UI の management-plane config model
  - clustered candidate/running configuration 向け etcd datastore backend selection
  - Web UI dashboard、JSON status/config endpoint、認証付き validate/commit API、commit history panel
  - v0.6 config diff と candidate replacement coverage

- **v0.5.x**: Production hardening
  - 現行コマンド名は `arca-routerd` と `arca`
  - daemon/CLI 間の generated gRPC API
  - SQLite-backed candidate/running datastore と commit history
  - FRR mgmtd candidate datastore を使う transactional apply（v0.11 で削除）
  - Prometheus、health、SNMP、Grafana observability
  - 廃止済み command entrypoint を削除

- **v0.4.x**: 統合アーキテクチャ
  - VPP、FRR、NETCONF、gRPC を単一 daemon に統合
  - 構造体ファースト設定モデル
  - 差分ベース apply engine と plugin southbound
  - gRPC シンクライアント CLI

- **v0.3.1** (2025-12-28): 仕様策定（完了）
  - NETCONF/SSH サブシステム
  - 対話型 CLI
  - Policy Options（prefix-list, policy-statement）
  - セキュリティ機能（RBAC、レート制限、監査ログ）
  - 設定ワークフロー（commit/rollback）

- **v0.2.x**: VPP と FRR の統合
  - 実 VPP 統合
  - FRR によるルーティング（BGP, OSPF）
  - LCP（Linux Control Plane）

- **v0.1.x**: mock VPP の MVP
  - 設定パーサ
  - systemd 統合
  - RPM/DEB パッケージング
