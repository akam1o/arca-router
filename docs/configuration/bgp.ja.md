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
