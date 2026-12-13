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

5 分ごとの再評価と RTR の有効期限は別です。キャッシュとの接続が切れても、同期済みのレコードは期限まで受信判定に使われます。期限切れで対象経路をカバーするレコードがなくなると、再評価時に `unknown` となり、上の例では経路が許可されます。障害時はキャッシュの接続状態と、各ピアで実際に受理・拒否された経路をそれぞれ確認してください。

Debian 13・FRR 10.3・VPP 26.10 の検証では、最終同期から 585 秒後も IPv4・IPv6 ともに拒否が続き、約 601 秒後に RTRlib が期限切れのレコードを削除しました。3 回目の定期再評価後には、キャッシュが停止したままでも両経路が `unknown` として受理され、VPP で転送できました。キャッシュ復旧後は全件を再同期し、両経路が `valid` に戻りました。

## IPv4 FlowSpec による破棄とレート制限

信頼できる IPv4 BGP ピア 1 台と、タグなしの unit 0 に `inet` 入力フィルターを設定したインターフェースを指定します。このピアではユニキャストも有効です。ユニキャスト用の import ポリシーは FlowSpec には適用されません。

```text
set routing-options autonomous-system 65001
set protocols bgp group FEED type external
set protocols bgp group FEED neighbor 192.0.2.2 peer-as 65002
set interfaces ge-0/0/0 unit 0 family inet address 198.51.100.1/24
set firewall family inet filter EDGE term rest then accept
set interfaces ge-0/0/0 unit 0 family inet filter input EDGE
set protocols bgp flowspec neighbor 192.0.2.2 input-interface ge-0/0/0
```

Linux のポリシールーティングと VPP 入力 ACL を分離するため、FRR の `local-install` には存在しないデバイス `arca-fs-null` を指定します。この名前は使用しないでください。デーモンは 3 秒ごとに FRR を照会し、静的フィルターの先頭に破棄ルールを追加します。広告撤回時は該当ルールを削除します。読み取り失敗時や経路表が 1,024 件を超えた場合は、最後に反映したルールを維持します。

対象は指定ピアからの有効なベストパスで、アクションが `FS:rate` だけのものです。FRR は小数点以下 6 桁に丸め、`0.000000` は破棄になります。宛先プレフィックス（`/0` を除く）は必須です。送信元プレフィックス、ICMP・TCP・UDP の完全一致、TCP・UDP 宛先ポートの完全一致を追加できます。その他の条件は対象外です。

VPP の `policer_plugin.so` を有効にすると、8,000～12,500,000,000 バイト/秒の広告に対してルールごとに入力ポリサーを設定します。125 で割って小数点以下を切り捨てた値が kbit/s です。例として `32000` は 256 kbit/s になります。バーストは 10 ミリ秒分と 2,048 バイトの大きい方で、超過パケットを破棄します。範囲外の正のレートは無視し、対象が 32 件を超える場合は前回の反映状態を維持します。

宛先の最長一致、送信元の最長一致、プロトコルとポートの完全一致の順に優先し、最初に一致したポリサーを適用します。ポート指定は IPv4 オプションがなく、フラグメントオフセットが 0 のパケットが対象です。レート変更時は入力ポリサーを再構築し、カウンターをリセットします。対象インターフェースの IPv4 ポリサー用分類テーブルは arca 専用とし、出力ポリサーは独立して設定できます。

```bash
vtysh -c 'show bgp ipv4 flowspec json detail'
arca show interfaces ge-0/0/0
vppctl show policer
```

静的ルールと併せて `input/inet/@flowspec/` の破棄数を確認できます。VPP の `arca:fs:` は入力、`arca:out:` は出力ポリサーです。`conform` は通過数、`violate` は超過による破棄数です。
