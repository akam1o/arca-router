# BGP：ピアの確立と経路の確認

[English](bgp.md) | 日本語

`ge-0/0/0` を割り当て、FRR の `bgpd` を有効にしたルータを 2 台用意します。

1. [疎通確認](../getting-started/quick-start.ja.md)のホスト A を R2 に置き換えます。
2. [候補設定の操作手順](../operations/maintenance.ja.md)に従って、以下の設定を各ルータに反映します。

```mermaid
flowchart LR
  R1["R1 · AS 65001"] <-->|192.0.2.0/30| R2["R2 · AS 65002"]
```

## R1

```text
set interfaces ge-0/0/0 unit 0 family inet address 192.0.2.1/30
set routing-options autonomous-system 65001
set routing-options router-id 192.0.2.1
set protocols bgp group WAN type external
set protocols bgp group WAN neighbor 192.0.2.2 peer-as 65002
```

## R2

```text
set interfaces ge-0/0/0 unit 0 family inet address 192.0.2.2/30
set routing-options autonomous-system 65002
set routing-options router-id 192.0.2.2
set protocols bgp group WAN type external
set protocols bgp group WAN neighbor 192.0.2.1 peer-as 65001
```

## セッションと経路を順に確認

```bash
arca show bgp summary
arca show bgp neighbors
arca show routes protocol bgp
```

隣接詳細で `Established` を確認します。`Active` のままなら対向への疎通、TCP 179、対向 AS を確認します。この例では両側ともプレフィックスを生成していないため、確立しても受信経路は 0 件です。

## R1 で受信経路を制限する

R2 が `203.0.113.0/24` を広告している場合に、R1 でその経路だけ受け入れる例です。グループの受信ポリシーが変わるので検証用グループで実施します。

```text
set policy-options prefix-list LAB 203.0.113.0/24
set policy-options policy-statement LAB-IN term A from prefix-list LAB
set policy-options policy-statement LAB-IN term A then accept
set policy-options policy-statement LAB-IN term Z then reject
set protocols bgp group WAN import LAB-IN
```

受信プレフィックスと実際に選択された経路を比較します。FRR に `(Policy)` が出る場合は両側の入出力ポリシーを確認します。iBGP では両側を同一 AS にし `type internal` を指定します。条件の詳細は[ポリシー設定](../policy-options-guide.md)を参照してください。

## RPKI による経路起点の検証

IPv4・IPv6 のユニキャスト経路を検証するため、既定経路表から IPv4 TCP で接続できる信頼済みの RTR キャッシュを 1 台用意します。Debian 12・13 では `frr-rpki-rtrlib` を導入し、`/etc/frr/daemons` の既存の `bgpd_options` に `-M rpki` を追加します。メンテナンス時に FRR を再起動し、コミット前に `vtysh -c 'show rpki cache-server json'` が成功することを確認してください。

arca の設定は両 OS で共通です。FRR 8.4 ではデーモンが `tcp` キーワードを省略し、再読み込み後に `rpki start` を実行します。FRR 10.3 では `rpki cache tcp` を使います。

```text
set protocols bgp rpki-cache 127.0.0.1:3323
set policy-options policy-statement ROV term BAD from validation-state invalid
set policy-options policy-statement ROV term BAD then reject
set policy-options policy-statement ROV term REST then accept
set protocols bgp group WAN import ROV
```

この例はグループの受信ポリシーを置き換えます。既存の制限を維持する場合は、現在の許可条件より前に拒否条件を追加してください。上の例では `invalid` だけを拒否し、`valid` と `unknown`（FRR の `notfound`）を許可します。`validation-state` は BGP の受信ポリシー専用です。再検証のため対象ピアから受信した適用前の経路を保持するのでメモリー使用量が増えます。

```sh
vtysh -c 'show rpki cache-connection'
arca show bgp neighbor 192.0.2.2 received-routes
arca show bgp neighbor 192.0.2.2 filtered-routes
arca show bgp neighbor 192.0.2.2 routes
arca show bgp validation 203.0.113.0/24 65002
```

`routes` は受理した経路、`filtered-routes` は拒否した経路です。拒否理由は RPKI とは限りません。最後のコマンドは、経路のプレフィックスと起点 AS を現在のキャッシュ全体と照合します。拒否時点の履歴ではありません。同期していないキャッシュは `unknown` と区別し、エラーを返します。

FRR 10.3 では、あるプレフィックスへの全経路が拒否されていると、キャッシュの差分更新だけでは再評価されない場合があります。デーモンは 5 分ごとに検証条件を持つピアだけに `soft in` を実行し、セッションを維持したまま保存済みの受信経路を再評価します。経路数が多い場合は CPU 負荷を考慮してください。
